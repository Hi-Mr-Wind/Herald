// Package alerts 实现告警联动：死信堆积 / 失败率超阈值时自动走指定路由发告警 ——
// 通知平台要会给自己报警。
//
// 评估入口为 Checker.Evaluate（单轮评估，测试直打）；生产由 Checker.Run
// 阻塞循环每 60s 跑一轮，ctx 取消后返回。设置每轮重读（改阈值即时生效）；
// 告警消息本身经 engine.Enqueuer 走可靠链路（重试/死信），不怕告警自己丢。
package alerts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/store"
)

// evalInterval 是 Run 的评估周期。
const evalInterval = 60 * time.Second

// 触发原因（冷却键，同时进告警消息的 variables.alert_kind）。
const (
	kindDead = "dead" // 死信堆积
	kindRate = "rate" // 失败率超阈值
)

// Checker 是告警联动检查器。
//
// 冷却状态为内存态（map[string]time.Time，进程重启即丢失——重启后可能多发一条，
// 可接受，不为此引入持久化）：同一触发原因在 alert_cooldown_minutes 内只发一次。
type Checker struct {
	st  store.Store
	enq *engine.Enqueuer
	log *slog.Logger

	mu       sync.Mutex
	cooldown map[string]time.Time // 触发原因 -> 上次成功发送时刻
}

// New 构造告警检查器。st 为存储，enq 为告警消息入队器（告警走可靠链路），
// log 可为 nil（缺省 slog.Default()）。
func New(st store.Store, enq *engine.Enqueuer, log *slog.Logger) *Checker {
	if log == nil {
		log = slog.Default()
	}
	return &Checker{st: st, enq: enq, log: log, cooldown: map[string]time.Time{}}
}

// Run 阻塞循环：启动即评估一次，之后每 60s 一轮；ctx 取消后返回（关停无额外动作）。
func (c *Checker) Run(ctx context.Context) {
	c.evaluateOnce(ctx)
	t := time.NewTicker(evalInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			c.log.Info("alert checker stopped", "err", ctx.Err())
			return
		case <-t.C:
			c.evaluateOnce(ctx)
		}
	}
}

// evaluateOnce 包一层错误日志：单轮失败不中断循环，下一轮继续。
func (c *Checker) evaluateOnce(ctx context.Context) {
	if err := c.Evaluate(ctx); err != nil {
		c.log.Error("alert evaluate failed", "err", err)
	}
}

// Evaluate 单次评估：读设置 → 统计窗口 → 触发判定（含冷却）→ 发告警。
//
// 每轮都重读设置，改阈值即时生效。panic 在此隔离（记 error 日志并转为返回值）。
// 触发原因相互独立：同一轮里 dead 与 rate 各自判定、各自冷却、各发一条
// （variables.alert_kind 标记原因）；发送失败只记日志且不计冷却，下一轮重试。
func (c *Checker) Evaluate(ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			c.log.Error("alert evaluate panic", "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			err = fmt.Errorf("alerts: Evaluate panic: %v", r)
		}
	}()

	cfg, err := c.loadConfig(ctx)
	if err != nil {
		return err
	}
	if !cfg.enabled {
		return nil // 未启用：静默跳过
	}
	if cfg.routeID == "" {
		c.log.Warn("alert skipped", "reason", "alert_route_id 为空，不发告警")
		return nil
	}

	now := time.Now()
	since := now.Add(-time.Duration(cfg.windowMin) * time.Minute)
	total, dead, _, err := c.st.DeliveryStatsSince(ctx, since)
	if err != nil {
		return fmt.Errorf("alerts: 统计窗口内投递结果: %w", err)
	}
	rate := 0 // 失败率百分比（整数除法，与触发判定同口径）
	if total > 0 {
		rate = dead * 100 / total
	}

	// 触发条件（任一）：① dead 阈值；② 失败率阈值。
	triggers := []struct {
		kind string
		hit  bool
	}{
		{kindDead, cfg.deadThreshold > 0 && dead >= cfg.deadThreshold},
		{kindRate, cfg.rateThreshold > 0 && total > 0 && rate >= cfg.rateThreshold},
	}

	var errs []error
	for _, t := range triggers {
		if !t.hit {
			continue
		}
		c.log.Info("alert triggered", "kind", t.kind, "window_min", cfg.windowMin,
			"total", total, "dead", dead, "rate_pct", rate)
		// 冷却：同一触发原因在 cooldown 内只发一次。
		if until, ok := c.cooling(t.kind, cfg.cooldownMin, now); ok {
			c.log.Info("alert suppressed by cooldown", "kind", t.kind, "until", until.Format(time.RFC3339))
			continue
		}
		res, serr := c.send(ctx, cfg, t.kind, total, dead, rate)
		if serr != nil {
			c.log.Error("alert send failed", "kind", t.kind, "route", cfg.routeID, "err", serr)
			errs = append(errs, serr)
			continue // 不计冷却：下一轮重试
		}
		c.markSent(t.kind, now)
		c.log.Info("alert sent", "kind", t.kind, "message", res.MessageID, "route", cfg.routeID)
	}
	return errors.Join(errs...)
}

// send 经可靠链路入队一条告警消息。
func (c *Checker) send(ctx context.Context, cfg alertConfig, kind string, total, dead, rate int) (store.EnqueueResult, error) {
	payload, variables := buildAlert(kind, cfg, total, dead, rate)
	return c.enq.Enqueue(ctx, engine.EnqueueRequest{
		RouteID:   cfg.routeID,
		Payload:   payload,
		Variables: variables,
	})
}

// buildAlert 构造告警消息形状：
//
//	payload   = {title: "【herald 告警】"+原因, content: 人话摘要}
//	variables = {alert_kind: dead|rate}
func buildAlert(kind string, cfg alertConfig, total, dead, rate int) (map[string]any, map[string]string) {
	title := "【herald 告警】" + reasonTitle(kind)
	content := fmt.Sprintf("窗口 %d 分钟：投递 %d 条、死信 %d 条、失败率 %d%%。",
		cfg.windowMin, total, dead, rate)
	switch kind {
	case kindDead:
		content += fmt.Sprintf("窗口内死信数已达阈值（%d 条），请排查死信与渠道配置。", cfg.deadThreshold)
	case kindRate:
		content += fmt.Sprintf("窗口内失败率已达阈值（%d%%），请排查投递链路。", cfg.rateThreshold)
	}
	return map[string]any{"title": title, "content": content},
		map[string]string{"alert_kind": kind}
}

// reasonTitle 是触发原因的人话标题。
func reasonTitle(kind string) string {
	switch kind {
	case kindDead:
		return "死信堆积"
	case kindRate:
		return "失败率超阈值"
	}
	return kind
}

// cooling 判断某触发原因是否在冷却期内，返回冷却截止时刻。
func (c *Checker) cooling(kind string, cooldownMin int, now time.Time) (time.Time, bool) {
	if cooldownMin <= 0 {
		return time.Time{}, false // 冷却关：每轮都可发
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	last, ok := c.cooldown[kind]
	if !ok {
		return time.Time{}, false
	}
	until := last.Add(time.Duration(cooldownMin) * time.Minute)
	return until, now.Before(until)
}

// markSent 记录发送时刻。只有发送成功才计冷却——失败留给下一轮重试。
func (c *Checker) markSent(kind string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cooldown[kind] = now
}

// alertConfig 是一轮评估的设置快照。
type alertConfig struct {
	enabled       bool
	routeID       string
	deadThreshold int // 窗口内死信数阈值（0=关）
	rateThreshold int // 失败率百分比阈值 0-100（0=关）
	windowMin     int // 统计窗口（分钟）
	cooldownMin   int // 同一触发原因的告警冷却（分钟）
}

// loadConfig 每轮从存储读设置（改阈值即时生效）。缺失/空值取 api.DefaultSettings
// 的缺省值（与设置面板一致：dead=5、rate=30、window=10、cooldown=30）；
// 非法值兜底缺省，负数按 0（脏数据兜底）。
func (c *Checker) loadConfig(ctx context.Context) (alertConfig, error) {
	defs := map[string]string{}
	for _, s := range api.DefaultSettings() {
		defs[s.Key] = s.Value
	}
	get := func(key string) (string, error) {
		s, err := c.st.GetSetting(ctx, key)
		if err != nil {
			return "", fmt.Errorf("alerts: 读取设置 %s: %w", key, err)
		}
		if s == nil || strings.TrimSpace(s.Value) == "" {
			return defs[key], nil
		}
		return strings.TrimSpace(s.Value), nil
	}

	var cfg alertConfig
	enabled, err := get(api.SettingAlertEnabled)
	if err != nil {
		return cfg, err
	}
	routeID, err := get(api.SettingAlertRouteID)
	if err != nil {
		return cfg, err
	}
	deadTh, err := get(api.SettingAlertDeadThreshold)
	if err != nil {
		return cfg, err
	}
	rateTh, err := get(api.SettingAlertFailureRate)
	if err != nil {
		return cfg, err
	}
	windowMin, err := get(api.SettingAlertWindowMinutes)
	if err != nil {
		return cfg, err
	}
	cooldownMin, err := get(api.SettingAlertCooldownMinutes)
	if err != nil {
		return cfg, err
	}

	if b, berr := strconv.ParseBool(enabled); berr == nil {
		cfg.enabled = b
	}
	cfg.routeID = routeID
	cfg.deadThreshold = intSetting(deadTh, 0)
	cfg.rateThreshold = min(intSetting(rateTh, 0), 100)
	cfg.windowMin = max(intSetting(windowMin, 10), 1) // 窗口至少 1 分钟
	cfg.cooldownMin = intSetting(cooldownMin, 0)
	return cfg, nil
}

// intSetting 解析整数设置；非法回退 def，负数按 0。
func intSetting(v string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	if n < 0 {
		return 0
	}
	return n
}
