// herald 服务入口：配置 → 存储 → 插件加载 → worker 池 → HTTP API。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/hi-mr-wind/herald/internal/alerts"
	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/auth"
	"github.com/hi-mr-wind/herald/internal/config"
	"github.com/hi-mr-wind/herald/internal/digest"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/flow"
	"github.com/hi-mr-wind/herald/internal/hosted"
	"github.com/hi-mr-wind/herald/internal/logging"
	"github.com/hi-mr-wind/herald/internal/market"
	"github.com/hi-mr-wind/herald/internal/mqtt"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/plugin/scriptjs"
	"github.com/hi-mr-wind/herald/internal/retention"
	"github.com/hi-mr-wind/herald/internal/state"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/sqlstore"
	"github.com/hi-mr-wind/herald/internal/version"
)

// loadSettings 读取存储中的全局设置（失败告警并按默认值走）。
func loadSettings(ctx context.Context, st store.Store, log *slog.Logger) []store.Setting {
	list, err := st.ListSettings(ctx)
	if err != nil {
		log.Warn("读取全局设置失败，使用默认值", "err", err)
		return nil
	}
	return list
}

// rehydrateSeries 启动早期把近 7 天投递记录回填进指标时序（重启归零的逆操作，
// 近似口径见 store.DeliveryTimeline）。store→obs 转换为逐字段拷贝；失败仅告警
// 不阻断启动。须在 worker 启动前、无并发落账时调用（Series.Rehydrate 语义）。
func rehydrateSeries(ctx context.Context, st store.Store, series *obs.Series, log *slog.Logger) {
	buckets, chans, err := st.DeliveryTimeline(ctx, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		log.Warn("指标时序回填失败", "err", err)
		return
	}
	rb := make([]obs.RehydrateBucket, 0, len(buckets))
	for _, b := range buckets {
		rb = append(rb, obs.RehydrateBucket{T: b.T, Sent: b.Sent, Retried: b.Retried,
			Dead: b.Dead, Suppressed: b.Suppressed, LatSumMs: b.LatSumMs})
	}
	rc := make([]obs.RehydrateChannel, 0, len(chans))
	for _, c := range chans {
		rc = append(rc, obs.RehydrateChannel{ChannelID: c.ChannelID, ProviderID: c.ProviderID,
			Sent: c.Sent, Retried: c.Retried, Dead: c.Dead, Suppressed: c.Suppressed, LatSumMs: c.LatSumMs})
	}
	series.Rehydrate(rb, rc)
	log.Info("指标时序已从投递记录回填", "buckets", len(rb), "channels", len(rc))
}

func main() {
	configFile := flag.String("config", "", "配置文件路径（toml/yaml/yml/json）；缺省取 HERALD_CONFIG 或自动发现 ./config.*")
	showVersion := flag.Bool("version", false, "打印版本信息后退出")
	flag.Parse()
	if *showVersion {
		fmt.Println("herald " + version.String())
		return
	}

	// 控制台先行日志：配置加载失败也要能看到。
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	// 配置：--config > HERALD_CONFIG > 自动发现；文件 > env > 缺省。
	cfg, err := config.Load(*configFile)
	if err != nil {
		log.Error("配置错误", "err", err)
		os.Exit(1)
	}

	// 日志落盘：控制台 + 按日期滚动文件（log.file 空 = 只打控制台）。
	logWriter, err := logging.New(logging.Options{File: cfg.LogFile, MaxDays: cfg.LogMaxDays})
	if err != nil {
		log.Error("初始化日志失败", "err", err)
		os.Exit(1)
	}
	defer logWriter.Close()
	log = slog.New(slog.NewTextHandler(logWriter, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	st, err := sqlstore.Open(cfg.DBDriver, cfg.DBDSN)
	if err != nil {
		log.Error("连接数据库失败", "driver", cfg.DBDriver, "err", err)
		os.Exit(1)
	}
	if c, ok := st.(io.Closer); ok {
		defer c.Close()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := st.Migrate(ctx); err != nil {
		log.Error("执行迁移失败", "err", err)
		os.Exit(1)
	}

	// 种子用户：空库创建 admin/123456（首次登录强制改密）。
	if err := auth.EnsureSeedUser(ctx, st); err != nil {
		log.Error("初始化种子用户失败", "err", err)
	}

	// 预置插件市场源：源表为空时写入（发布包开箱即带官方源；可用 market.sources 换成
	// Gitee 镜像或自建 Git）。用户删改过列表后重启不会再次写入。
	marketSources := cfg.MarketSources
	if marketSources == nil {
		marketSources = market.DefaultSources
	}
	if n, err := market.EnsureDefaultSources(ctx, st, marketSources); err != nil {
		log.Warn("写入默认插件市场源失败", "err", err)
	} else if n > 0 {
		log.Info("已预置插件市场源", "count", n)
	}

	registry := plugin.NewRegistry()
	// hosted 渠道运行时（SSE/WS 服务端 + 会话表）：插件 Send 广播、api 挂连接端点。
	hostedSrv := hosted.NewServer(log)
	plugin.SetHostedServer(hostedSrv)
	// 多实例 SSE/WS 会话广播：配置 [redis] 时跨实例互通（未配置 = 单实例原行为）。
	if err := hostedSrv.EnableRedisBroadcast(ctx, cfg.RedisAddr, cfg.RedisPassword, cfg.RedisDB); err != nil {
		log.Warn("hosted Redis 广播初始化失败，单实例模式", "err", err)
	}
	runtimes := map[string]plugin.Runtime{"script-js": scriptjs.New()}
	mgr, err := plugin.NewManager(cfg.PluginsDir, registry, runtimes,
		plugin.WithMarketUnsignedAllowed(!cfg.MarketRequireSignature))
	if err != nil {
		log.Error("初始化插件管理器失败", "dir", cfg.PluginsDir, "err", err)
		os.Exit(1)
	}
	loaded := 0
	for _, info := range mgr.List() {
		if info.Enabled {
			loaded++
		}
		log.Info("已发现插件", "id", info.ID, "version", info.Version,
			"runtime", info.Runtime, "enabled", info.Enabled)
	}
	if loaded == 0 {
		log.Warn("没有已启用的插件，任何通知都无法投递", "dir", cfg.PluginsDir)
	}

	policy := engine.RetryPolicy{
		MaxAttempts: cfg.MaxAttempts,
		BaseBackoff: cfg.BaseBackoff,
		MaxBackoff:  cfg.MaxBackoff,
		Jitter:      0.2,
	}

	// 可观测性：Prometheus 指标 + 时序汇总（Series 装饰器）+ 可选 OTel 链路导出
	// + 系统日志环形缓冲。日志输出走 MultiWriter：按日期滚动的落盘文件 + 控制台
	// + LogRing。日志级别走 LevelVar：log_level 热生效时已捕获的 logger 同步生效
	//（等同重建 handler 且无需换 logger），文件与控制台级别跟随。
	prom := obs.NewProm(prometheus.NewRegistry())
	series := obs.NewSeries(prom)
	// 指标时序重启回填：从投递记录还原近 7 天计数（失败仅告警，不阻断启动）。
	rehydrateSeries(ctx, st, series, log)
	sysSampler := obs.NewSysSampler()
	logRing := obs.NewLogRing(2000)
	levelVar := &slog.LevelVar{}
	startLevel, err := config.ParseLogLevel(cfg.LogLevel) // Load 已校验
	if err != nil {
		log.Error("日志级别配置错误", "err", err)
		os.Exit(1)
	}
	levelVar.Set(startLevel)
	log = slog.New(slog.NewTextHandler(io.MultiWriter(logWriter, logRing), &slog.HandlerOptions{Level: levelVar}))
	slog.SetDefault(log)
	if shutdown, err := obs.InitTracing(ctx, os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")); err != nil {
		log.Warn("OTel 初始化失败，链路仅本地", "err", err)
	} else if shutdown != nil {
		defer func() {
			if err := shutdown(context.Background()); err != nil {
				log.Warn("OTel 关闭异常", "err", err)
			}
		}()
	}

	// 全局设置（熔断/限流/日志级别）：启动装载，PUT /v1/admin/settings 热生效。
	stored := loadSettings(ctx, st, log)
	sv := api.ResolveSettings(api.MergeSettings(stored))
	// 仅当存储里显式保存过 log_level 才覆盖启动级别：配置文件/env 的 log.level
	// 是基线，设置页热调节继续可用（PUT 时全量覆盖）。
	for _, s := range stored {
		if s.Key == api.SettingLogLevel && s.Value != "" {
			levelVar.Set(sv.LogLevel)
			break
		}
	}

	// 渠道准入闸：限流（令牌桶）+ 熔断（参数来自全局设置）。
	// 配置 [redis] 时为多实例共享态（RedisGate），否则内存单实例——业务语义一致；
	// Redis 不可用自动降级内存副本（可用性优先，见 docs/configuration.md）。
	gate := state.NewGateFromConfig(cfg.RedisAddr, cfg.RedisPassword, cfg.RedisDB, state.Options{
		FailureThreshold: sv.BreakerFailures,
		OpenCooldown:     sv.BreakerCooldown,
	}, series, log)
	gate.SetRateBurstDefault(sv.RateBurstDefault)
	if gc, ok := gate.(io.Closer); ok {
		defer gc.Close()
	}
	dedup := state.NewMemDedup()

	worker := &engine.Worker{
		Store:   st,
		Plugins: registry,
		Policy:  policy,
		Workers: cfg.Workers,
		Poll:    cfg.PollInterval,
		Lease:   cfg.Lease,
		Timeout: cfg.AttemptTimeout,
		Gate:    gate,
		Metrics: series,
		Log:     log,
	}
	go func() {
		if err := worker.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("worker 退出", "err", err)
			stop()
		}
	}()

	// 工作流执行器（Pipeline DSL，M4a）。
	runner := flow.NewRunner(st, registry, series, log)
	runner.MaxAttempts = cfg.MaxAttempts
	go func() {
		if err := runner.Run(ctx, cfg.PollInterval); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("工作流执行器退出", "err", err)
			stop()
		}
	}()

	// MQTT 工作流触发器（DSL §2）：启动时对齐订阅，此后每 60s 周期 Reconcile
	// （管理面改路由后自动生效）；退出时取消全部订阅。
	mqttClient := mqtt.New(log)
	triggers := flow.NewTriggerManager(st, mqttClient, log)
	go func() {
		if err := triggers.Reconcile(ctx); err != nil {
			log.Error("MQTT 触发器对齐失败", "err", err)
		}
		ticker := time.NewTicker(flow.DefaultTriggerReconcilePeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := triggers.Reconcile(ctx); err != nil {
					log.Error("MQTT 触发器对齐失败", "err", err)
				}
			}
		}
	}()

	// 告警联动：死信堆积/失败率超阈值 → 走告警路由发通知（60s 一轮，ctx 取消退出）。
	enq := &engine.Enqueuer{Store: st, Plugins: registry, MaxAttempts: cfg.MaxAttempts, Dedup: dedup, Metrics: series, Gate: gate, Log: log}
	// 聚合摘要（digest）：窗口内同组合并降噪——首条即时投递、尾条合并摘要；
	// 挂起消息由 Manager 定时冲刷 + 重启兜底扫描。
	dm := digest.NewManager(digest.Options{Store: st, Sender: enq, Log: log})
	enq.Digest = dm
	go dm.Run(ctx)
	alertChecker := alerts.New(st, enq, log)
	go alertChecker.Run(ctx)

	// 数据保留策略：按时间/条数清理 / 冷备 / 上传（周期见设置，ctx 取消退出）。
	retentionJob := retention.New(st, log)
	go retentionJob.Run(ctx)

	srv := &api.Server{
		Store:    st,
		Plugins:  registry,
		Manager:  mgr,
		Enqueuer: enq,
		Gate:     gate,
		Series:   series,
		Sys:      sysSampler,
		// 设置热生效：熔断阈值/冷却、限流缺省突发、日志级别。
		ApplySettings: func(list []store.Setting) {
			v := api.ResolveSettings(list)
			gate.SetBreakerOptions(v.BreakerFailures, v.BreakerCooldown)
			gate.SetRateBurstDefault(v.RateBurstDefault)
			levelVar.Set(v.LogLevel)
			log.Info("全局设置已热生效", "log_level", v.LogLevel.String(),
				"breaker_failure_threshold", v.BreakerFailures,
				"breaker_cooldown", v.BreakerCooldown,
				"rate_burst_default", v.RateBurstDefault)
		},
		MetricsHandler: prom.Handler(),
		LogRing:        logRing,
		Hosted:         hostedSrv,
		APIKey:         cfg.APIKey,
		Log:            log,
	}
	httpSrv := &http.Server{Addr: cfg.Addr, Handler: srv.Handler()}
	go func() {
		log.Info("HTTP 服务启动", "addr", cfg.Addr, "workers", cfg.Workers, "driver", cfg.DBDriver)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("HTTP 服务异常", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	log.Info("正在退出…")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutCtx); err != nil {
		log.Error("HTTP 退出异常", "err", err)
	}
	if err := triggers.Shutdown(shutCtx); err != nil {
		log.Error("MQTT 触发器退出异常", "err", err)
	}
	hostedSrv.Close() // 关停 hosted 全部在线会话（SSE/WS 长连接不受 Shutdown 收编）
}
