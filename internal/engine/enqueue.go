// Package engine 实现通知投递引擎：入队展开、worker 池、重试与死信。
// 策略语义（重试/退避/死信）由引擎统一执行，插件与策略解耦（ADR-0001）。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"time"

	"github.com/expr-lang/expr"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/digest"
	"github.com/hi-mr-wind/herald/internal/flow"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/state"
	"github.com/hi-mr-wind/herald/internal/store"
)

// EnqueueRequest 是一次通知请求（POST /v1/notify 的领域形态）。
type EnqueueRequest struct {
	AppID          string // 幂等键作用域（缺省 "_"）
	RouteID        string
	IdempotencyKey string
	Format         string // text|markdown|card|custom
	Targets        []core.Target
	Payload        map[string]any
	Variables      map[string]string
	Metadata       map[string]string
	Attachments    []core.Attachment
	CallbackURL    string         // 投递终态回调地址（http/https，空=不回调）
	CallbackEvents []string       // 事件过滤：delivery.succeeded / delivery.dead / all
	Params         map[string]any // 工作流显式控制参数
	Priority       core.Priority
	TTL            time.Duration
	ScheduleAt     *time.Time
	// Digest 是消息级聚合摘要配置（可选，向前兼容）：窗口内同 key 消息合并为
	// 一条摘要发送（trailing digest，docs/specs/policy-spec.md「聚合摘要」节）。
	Digest *digest.Request
	// skipDedup：摘要消息为系统合成消息，跳过策略去重窗口（原始请求的去重
	// 照旧；否则缺省去重键=route_id 的路由会把摘要自己去重掉）。仅 engine 内部
	// 经 SendDigest 构造时置位。
	skipDedup bool
}

// Enqueuer 把一次请求展开为「一条消息 + 每渠道一个 outbox 任务」。
// 展开时固化渠道配置快照（ConfigSnapshot）与策略快照（MessageRecord.Policy），
// 改配置/改策略不影响在途投递（docs/specs/policy-spec.md §0）。
type Enqueuer struct {
	Store       store.Store
	Plugins     *plugin.Registry
	MaxAttempts int
	// Dedup 是窗口去重存储（nil 表示不启用去重）。
	Dedup state.DedupStore
	// Metrics 是指标出口，nil 时用 obs.Nop()。
	Metrics obs.Metrics
	// Rand 返回 [0,100) 的随机数（weighted/canary 选择用）。
	// nil 时用 math/rand；测试注入固定值做边界断言。
	Rand func() int
	// Gate 是渠道准入闸（限流/熔断）：入队时注册渠道限流参数；可 nil。
	Gate ChannelGate
	// Log 是入队日志出口，nil 时用 slog.Default()。
	Log *slog.Logger
	// Digest 是聚合摘要管理器（消息级 opt-in，trailing digest）。
	// nil = 未装配：带 digest 配置的请求降级为普通投递（告警日志）。
	Digest *digest.Manager
}

// Enqueue 校验路由与渠道后原子入队。幂等键命中已有消息时返回已有 ID 且 Created=false；
// 去重窗口命中时返回首条消息 ID、Deduped=true 且不产生新投递。
func (e *Enqueuer) Enqueue(ctx context.Context, req EnqueueRequest) (store.EnqueueResult, error) {
	// notify.enqueue 子 span：入队全过程（路由校验/去重/展开 outbox）。
	// API 调用时父 span 是入口 http span；系统合成消息（digest 摘要）自成根。
	ctx, end := obs.StartSpan(ctx, "notify.enqueue", obs.String("route_id", req.RouteID))
	defer end()
	if req.RouteID == "" {
		return store.EnqueueResult{}, errors.New("engine: route_id 必填")
	}
	if req.Payload == nil {
		req.Payload = map[string]any{}
	}
	if req.Variables == nil {
		req.Variables = map[string]string{}
	}
	if req.Priority == "" {
		req.Priority = core.PriorityNormal
	}

	rt, err := e.Store.GetRoute(ctx, req.RouteID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.EnqueueResult{}, fmt.Errorf("engine: 路由 %q 不存在", req.RouteID)
		}
		return store.EnqueueResult{}, fmt.Errorf("engine: 读取路由 %q: %w", req.RouteID, err)
	}
	if !rt.Enabled {
		return store.EnqueueResult{}, fmt.Errorf("engine: 路由 %q 已禁用", req.RouteID)
	}
	if len(rt.ChannelIDs) == 0 && len(rt.Workflow) == 0 {
		return store.EnqueueResult{}, fmt.Errorf("engine: 路由 %q 未绑定渠道", req.RouteID)
	}

	// 1. 解析策略（旧字符串形式由 core.ParseStrategy 兼容）；入队时固化为快照。
	strat, err := core.ParseStrategy(rt.StrategyJSON)
	if err != nil {
		return store.EnqueueResult{}, fmt.Errorf("engine: 路由 %q 策略非法: %w", rt.ID, err)
	}

	// —— digest 聚合摘要入口：校验先行（window 非法/超限、key 表达式编译失败
	//    → 请求错误）——
	var dg *digest.Config
	if req.Digest != nil {
		if len(rt.Workflow) > 0 {
			return store.EnqueueResult{}, errors.New("engine: digest 聚合摘要暂不支持工作流路由")
		}
		cfg, cerr := digest.ParseConfig(*req.Digest, digest.EffectiveMaxWindow(ctx, e.Store))
		if cerr != nil {
			return store.EnqueueResult{}, fmt.Errorf("engine: digest: %w", cerr)
		}
		dg = cfg
	}

	// 请求已被接收（含随后被去重抑制的请求）。
	e.metrics().NotifyReceived(rt.ID)

	now := time.Now()
	msg := store.MessageRecord{
		ID:             core.NewID("msg"),
		AppID:          appIDOr(req.AppID),
		RouteID:        rt.ID,
		IdempotencyKey: req.IdempotencyKey,
		Format:         formatOr(req.Format),
		Targets:        req.Targets,
		Payload:        req.Payload,
		Variables:      req.Variables,
		Metadata:       req.Metadata,
		Attachments:    req.Attachments,
		CallbackURL:    req.CallbackURL,
		CallbackEvents: req.CallbackEvents,
		Priority:       req.Priority,
		TTL:            req.TTL,
		ScheduleAt:     req.ScheduleAt,
		Status:         core.MessageStatusQueued,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	// 策略快照：failover/quorum 运行时读它，改路由策略不影响在途消息。
	policyJSON, err := json.Marshal(strat)
	if err != nil {
		return store.EnqueueResult{}, fmt.Errorf("engine: 序列化策略快照: %w", err)
	}
	msg.Policy = policyJSON

	// span 属性：message_id 关联本条消息；deduped 缺省 false（命中时覆盖为 true）。
	obs.SetAttrs(ctx, obs.String("message_id", msg.ID), obs.Bool("deduped", false))

	// 2. 窗口去重：同键窗口内只放行首条，重复请求返回首条 ID 且不产生新投递。
	//    摘要消息（系统合成）跳过去重窗口，防止缺省键=route_id 的路由把摘要自己去重。
	if strat.DedupWindow.Std() > 0 && e.Dedup != nil && !req.skipDedup {
		key := rt.ID // 缺省去重键 = route_id
		if strat.DedupKeyExpr != "" {
			key, err = e.evalDedupKey(strat.DedupKeyExpr, req)
			if err != nil {
				return store.EnqueueResult{}, err
			}
		}
		pass, firstID, derr := e.Dedup.ShouldPass(ctx, key, strat.DedupWindow.Std(), msg.ID)
		if derr != nil {
			return store.EnqueueResult{}, fmt.Errorf("engine: 去重检查失败: %w", derr)
		}
		if !pass {
			e.metrics().StrategySuppressed(rt.ID, "dedup")
			e.logger().Warn("notify deduped", "message", msg.ID, "route", rt.ID, "first", firstID)
			obs.SetAttrs(ctx, obs.String("message_id", firstID), obs.Bool("deduped", true))
			return store.EnqueueResult{MessageID: firstID, Created: false, Deduped: true}, nil
		}
	}

	// trace_id 注入：enqueue span 的 trace_id/span_id 写进消息 metadata（系统保留键，
	// 覆盖同名用户键）—— worker 读取后以 span link 关联（异步边界）。tracing 未
	// 初始化时 span 上下文无效，零写入零拷贝。
	msg.Metadata = obs.InjectTraceContext(ctx, msg.Metadata)

	// 定时：delay 与 quiet_hours、请求级 schedule_at 取较晚者。
	// 对策略路由与工作流路由统一生效（工作流运行以 WakeAt 延迟唤醒）。
	at := now.Add(strat.Delay.Std())
	if strat.Qw != nil {
		until, qerr := strat.Qw.QuietHoldUntil(now)
		if qerr != nil {
			return store.EnqueueResult{}, fmt.Errorf("engine: quiet_hours: %w", qerr)
		}
		if until != nil && until.After(at) {
			at = *until
		}
	}
	if req.ScheduleAt != nil && req.ScheduleAt.After(at) {
		at = *req.ScheduleAt
	}

	// 工作流路由：消息作锚点，创建 Pipeline 运行；
	// 投递由执行器在 send 节点动态展开（AppendDeliveries），分支/循环由节点图决定。
	if len(rt.Workflow) > 0 {
		var wspec core.PipelineSpec
		if uerr := json.Unmarshal(rt.Workflow, &wspec); uerr != nil {
			return store.EnqueueResult{}, fmt.Errorf("engine: 路由 %q 工作流定义损坏: %w", rt.ID, uerr)
		}
		res, werr := e.Store.Enqueue(ctx, msg, nil)
		if werr != nil {
			return res, werr
		}
		if !res.Created {
			e.logger().Warn("notify idempotent", "message", res.MessageID, "route", rt.ID)
			return res, nil
		}
		run, werr := flow.StartRun(ctx, e.Store, rt.ID, res.MessageID, wspec, flow.Input{
			Payload:   req.Payload,
			Variables: req.Variables,
			Params:    req.Params,
			Targets:   req.Targets,
			Priority:  string(req.Priority),
		})
		if werr != nil {
			return store.EnqueueResult{}, fmt.Errorf("engine: 创建工作流运行失败: %w", werr)
		}
		// 延迟/免打扰/定时：运行挂起到 at（ClaimRuns 到期唤醒）。
		if at.After(now) {
			run.Status = core.RunStatusWaiting
			run.WakeAt = &at
			if uerr := e.Store.UpdateRun(ctx, run); uerr != nil {
				return store.EnqueueResult{}, fmt.Errorf("engine: 设置运行唤醒时间失败: %w", uerr)
			}
		}
		e.logger().Info("notify enqueued", "message", res.MessageID, "route", rt.ID, "deliveries", 0)
		return res, nil
	}

	// 3. 选择类策略：决定本条消息发给哪几个渠道（顺序类返回全集，运行时再排）。
	env := exprEnv(req)
	selected, err := strat.SelectChannels(rt.ChannelIDs, e.randValue(), func(expression string) (bool, error) {
		return evalBoolExpr(env, expression)
	})
	if err != nil {
		return store.EnqueueResult{}, fmt.Errorf("engine: 策略选择渠道: %w", err)
	}
	if len(selected) == 0 {
		return store.EnqueueResult{}, fmt.Errorf("engine: 策略 %q 未选中任何渠道", strat.Type)
	}

	// 4. 展开 outbox 行：failover 按链顺序（Seq=i，仅 seq=0 就绪），其余全部并行（Seq=0）。
	ordered := orderChannels(strat, selected)

	outs := make([]store.OutboxRecord, 0, len(ordered))
	for i, cid := range ordered {
		ch, err := e.Store.GetChannel(ctx, cid)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return store.EnqueueResult{}, fmt.Errorf("engine: 路由 %q 引用的渠道 %q 不存在", rt.ID, cid)
			}
			return store.EnqueueResult{}, fmt.Errorf("engine: 读取渠道 %q: %w", cid, err)
		}
		if !ch.Enabled {
			return store.EnqueueResult{}, fmt.Errorf("engine: 路由 %q 引用的渠道 %q 已禁用", rt.ID, cid)
		}
		p, ok := e.Plugins.Get(ch.ProviderID)
		if !ok {
			return store.EnqueueResult{}, fmt.Errorf("engine: 渠道 %q 的插件 %q 未安装", ch.ID, ch.ProviderID)
		}
		// 6. 限流/熔断注册：渠道配置的可选 rate_per_sec/rate_burst/
		//    breaker_failures/breaker_cooldown_s 同步给准入闸。
		if e.Gate != nil {
			rate, burst, bf, bc := parseGateConfig(ch.Config)
			e.Gate.Configure(ch.ID, rate, burst)
			e.Gate.ConfigureBreaker(ch.ID, bf, bc)
		}
		seq, status := 0, core.OutboxStatusPending
		if strat.Type == core.StrategyFailover {
			// failover 链：仅 seq=0 就绪，其余 waiting 待前序彻底失败后激活。
			seq = i
			if i > 0 {
				status = core.OutboxStatusWaiting
			}
		}
		outs = append(outs, store.OutboxRecord{
			ID:             core.NewID("out"),
			MessageID:      msg.ID,
			ChannelID:      ch.ID,
			ProviderID:     ch.ProviderID,
			PluginVersion:  p.Version(),
			ConfigSnapshot: ch.Config,
			Target:         resolveTarget(req.Targets, ch.Config),
			Seq:            seq,
			Status:         status,
			MaxAttempts:    e.maxAttempts(),
			NextAttemptAt:  at, // 全部行统一生效（waiting 行激活后也不回溯 delay/quiet）
			CreatedAt:      now,
			UpdatedAt:      now,
		})
	}

	// —— digest 归组（trailing digest）：同 key 首条照常投递，后续挂起等窗口合并 ——
	if dg != nil {
		d, derr := e.accumulateDigest(ctx, req, rt.ID, *dg, msg)
		if derr != nil {
			return store.EnqueueResult{}, derr
		}
		if d != nil && d.Suspend {
			// 挂起形态：全部投递行 waiting（worker 不认领），窗口结束由 digest
			// 管理器合并；消息置 waiting（记录在库、可查询，语义同 quiet_hours 挂起）。
			for i := range outs {
				outs[i].Status = core.OutboxStatusWaiting
				outs[i].NextAttemptAt = d.Deadline
			}
			msg.Status = digest.StatusWaiting
			msg.Metadata = digest.WithMeta(msg.Metadata, *dg, *d)
			res, err := e.Store.Enqueue(ctx, msg, outs)
			if err != nil {
				return res, err
			}
			res.Status = digest.StatusWaiting
			if res.Created {
				e.logger().Info("notify digest-held", "message", res.MessageID, "route", rt.ID,
					"group", d.KeyValue, "deadline", d.Deadline.Format(time.RFC3339))
			} else {
				e.logger().Warn("notify idempotent", "message", res.MessageID, "route", rt.ID)
			}
			return res, nil
		}
	}

	res, err := e.Store.Enqueue(ctx, msg, outs)
	if err != nil {
		return res, err
	}
	res.Status = core.MessageStatusQueued
	if res.Created {
		e.logger().Info("notify enqueued", "message", res.MessageID, "route", rt.ID, "deliveries", len(outs))
	} else {
		e.logger().Warn("notify idempotent", "message", res.MessageID, "route", rt.ID)
	}
	return res, nil
}

func (e *Enqueuer) maxAttempts() int {
	if e.MaxAttempts > 0 {
		return e.MaxAttempts
	}
	return 5
}

// accumulateDigest 是 digest 入口接线：把消息递交给聚合摘要管理器归组。
// 管理器未装配时降级为普通投递（告警日志），配置本身已校验。
func (e *Enqueuer) accumulateDigest(ctx context.Context, req EnqueueRequest, routeID string, cfg digest.Config, msg store.MessageRecord) (*digest.Decision, error) {
	if e.Digest == nil {
		e.logger().Warn("digest 管理器未装配：忽略 digest 配置按普通消息投递", "message", msg.ID)
		return nil, nil
	}
	d, err := e.Digest.Accumulate(ctx, digest.Item{
		Config:    cfg,
		AppID:     msg.AppID,
		RouteID:   routeID,
		MessageID: msg.ID,
		CreatedAt: msg.CreatedAt,
		Payload:   req.Payload,
		Variables: req.Variables,
		Priority:  req.Priority,
		Targets:   req.Targets,
		Format:    msg.Format,
	})
	if err != nil {
		return nil, fmt.Errorf("engine: digest: %w", err)
	}
	return &d, nil
}

// SendDigest 把合并后的摘要消息入队到同路由 —— digest.Manager 的 Sender 实现。
// 摘要消息走原链路（入 outbox、at-least-once）：payload={title, content, count}、
// variables.digest=true，幂等键防部分失败重发；跳过策略去重窗口（见 skipDedup）。
func (e *Enqueuer) SendDigest(ctx context.Context, out digest.Outbound) (string, error) {
	res, err := e.Enqueue(ctx, EnqueueRequest{
		AppID:          out.AppID,
		RouteID:        out.RouteID,
		IdempotencyKey: out.IdempotencyKey,
		Format:         out.Format,
		Targets:        out.Targets,
		Payload:        out.Payload,
		Variables:      out.Variables,
		Priority:       out.Priority,
		skipDedup:      true,
	})
	if err != nil {
		return "", err
	}
	return res.MessageID, nil
}

// metrics 返回指标出口，nil 退化为无操作实现。
func (e *Enqueuer) metrics() obs.Metrics {
	if e.Metrics != nil {
		return e.Metrics
	}
	return obs.Nop()
}

// randValue 返回 [0,100) 的随机数；nil 时用 math/rand（全局已随机播种）。
func (e *Enqueuer) randValue() int {
	if e.Rand != nil {
		return e.Rand()
	}
	return rand.Intn(100)
}

// exprEnv 构造策略表达式环境：payload / variables / priority / target。
// priority 以字符串参与比较；target 为接收方列表（core.Target）。
func exprEnv(req EnqueueRequest) map[string]any {
	return map[string]any{
		"payload":   req.Payload,
		"variables": req.Variables,
		"priority":  string(req.Priority),
		"target":    req.Targets,
	}
}

// evalBoolExpr 编译并求值 bool 表达式（conditional 的 when）。
func evalBoolExpr(env map[string]any, expression string) (bool, error) {
	prog, err := expr.Compile(expression, expr.Env(env))
	if err != nil {
		return false, fmt.Errorf("编译表达式 %q: %w", expression, err)
	}
	out, err := expr.Run(prog, env)
	if err != nil {
		return false, fmt.Errorf("求值表达式 %q: %w", expression, err)
	}
	b, ok := out.(bool)
	if !ok {
		return false, fmt.Errorf("表达式 %q 结果不是 bool（得到 %T）", expression, out)
	}
	return b, nil
}

// evalDedupKey 求值去重键表达式为字符串（数值等标量按 %v 转换）。
func (e *Enqueuer) evalDedupKey(expression string, req EnqueueRequest) (string, error) {
	env := exprEnv(req)
	prog, err := expr.Compile(expression, expr.Env(env))
	if err != nil {
		return "", fmt.Errorf("engine: 编译去重键表达式 %q: %w", expression, err)
	}
	out, err := expr.Run(prog, env)
	if err != nil {
		return "", fmt.Errorf("engine: 求值去重键表达式 %q: %w", expression, err)
	}
	switch v := out.(type) {
	case string:
		return v, nil
	case nil:
		return "", fmt.Errorf("engine: 去重键表达式 %q 结果为空", expression)
	default:
		return fmt.Sprintf("%v", v), nil
	}
}

// orderChannels 决定投递顺序：failover 按 strat.Order 缺省路由绑定顺序成链，
// 其余策略不排序（全部并行）。strat.Order 中未绑定到本路由的渠道被忽略。
func orderChannels(strat core.Strategy, selected []string) []string {
	if strat.Type != core.StrategyFailover || len(strat.Order) == 0 {
		return selected
	}
	inSel := make(map[string]bool, len(selected))
	for _, id := range selected {
		inSel[id] = true
	}
	seen := make(map[string]bool, len(selected))
	out := make([]string, 0, len(selected))
	for _, id := range strat.Order {
		if inSel[id] && !seen[id] {
			out = append(out, id)
			seen[id] = true
		}
	}
	for _, id := range selected { // order 未覆盖的渠道按原序接在链尾
		if !seen[id] {
			out = append(out, id)
			seen[id] = true
		}
	}
	return out
}

// parseGateConfig 从渠道配置解析可选准入参数：
// rate_per_sec: float / rate_burst: int / breaker_failures: int / breaker_cooldown_s: number。
// 缺省或非法均为 0（不限流；熔断维度回退全局）。
func parseGateConfig(cfg json.RawMessage) (ratePerSec float64, burst, breakerFailures int, breakerCooldown time.Duration) {
	var m map[string]any
	if err := json.Unmarshal(cfg, &m); err != nil {
		return 0, 0, 0, 0
	}
	rate, _ := m["rate_per_sec"].(float64)
	if v, ok := m["rate_burst"].(float64); ok {
		burst = int(v)
	}
	if v, ok := m["breaker_failures"].(float64); ok {
		breakerFailures = int(v)
	}
	if v, ok := m["breaker_cooldown_s"].(float64); ok {
		breakerCooldown = time.Duration(v * float64(time.Second))
	}
	return rate, burst, breakerFailures, breakerCooldown
}

// logger 返回入队日志出口，nil 时用 slog.Default()。
func (e *Enqueuer) logger() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.Default()
}

// appIDOr / formatOr 填缺省值。
func appIDOr(v string) string {
	if v == "" {
		return "_"
	}
	return v
}

func formatOr(v string) string {
	if v == "" {
		return "text"
	}
	return v
}

// DryRunPreview 是 dry_run 的结果：预览将发生什么，不落库、不投递。
type DryRunPreview struct {
	RouteID      string       `json:"route_id"`
	StrategyType string       `json:"strategy_type"`
	Workflow     bool         `json:"workflow"`
	Channels     []DryChannel `json:"channels,omitempty"`
	ScheduledAt  *time.Time   `json:"scheduled_at,omitempty"`
	Notes        []string     `json:"notes,omitempty"`
}

// DryChannel 是 dry_run 预览中的一个投递目标。
type DryChannel struct {
	ID         string `json:"id"`
	ProviderID string `json:"provider_id"`
	Target     string `json:"target,omitempty"`
}

// DryRun 与 Enqueue 同路径校验与展开，但零写入：返回策略选中的渠道/定时/节流提示。
func (e *Enqueuer) DryRun(ctx context.Context, req EnqueueRequest) (*DryRunPreview, error) {
	if req.RouteID == "" {
		return nil, errors.New("engine: route_id 必填")
	}
	if req.Payload == nil {
		req.Payload = map[string]any{}
	}
	if req.Priority == "" {
		req.Priority = core.PriorityNormal
	}
	rt, err := e.Store.GetRoute(ctx, req.RouteID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("engine: 路由 %q 不存在", req.RouteID)
		}
		return nil, err
	}
	if !rt.Enabled {
		return nil, fmt.Errorf("engine: 路由 %q 已禁用", req.RouteID)
	}
	strat, err := core.ParseStrategy(rt.StrategyJSON)
	if err != nil {
		return nil, fmt.Errorf("engine: 路由 %q 策略非法: %w", rt.ID, err)
	}
	out := &DryRunPreview{RouteID: rt.ID, StrategyType: string(strat.Type)}
	// digest 聚合摘要：与 Enqueue 同路径校验（window/key/template 非法 → 请求错误）。
	if req.Digest != nil {
		if len(rt.Workflow) > 0 {
			return nil, errors.New("engine: digest 聚合摘要暂不支持工作流路由")
		}
		cfg, cerr := digest.ParseConfig(*req.Digest, digest.EffectiveMaxWindow(ctx, e.Store))
		if cerr != nil {
			return nil, fmt.Errorf("engine: digest: %w", cerr)
		}
		out.Notes = append(out.Notes, fmt.Sprintf(
			"digest 聚合摘要：窗口 %s、分组 key=%q —— 同 key 首条照常投递，后续同 key 挂起至窗口结束合并为一条摘要（variables.digest=true）",
			cfg.Window, cfg.Key))
	}
	if strat.DedupWindow.Std() > 0 {
		out.Notes = append(out.Notes,
			fmt.Sprintf("去重窗口 %s（同键窗口内只放行首条，dry-run 不占用去重键）", strat.DedupWindow.Std()))
	}
	at := time.Now().Add(strat.Delay.Std())
	if strat.Qw != nil {
		until, qerr := strat.Qw.QuietHoldUntil(time.Now())
		if qerr != nil {
			return nil, fmt.Errorf("engine: quiet_hours: %w", qerr)
		}
		if until != nil && until.After(at) {
			at = *until
			out.Notes = append(out.Notes, "免打扰时段内：将挂起到窗口结束（"+until.Format(time.RFC3339)+"）")
		}
	}
	if req.ScheduleAt != nil && req.ScheduleAt.After(at) {
		at = *req.ScheduleAt
	}
	if at.After(time.Now().Add(time.Second)) {
		out.ScheduledAt = &at
		out.Notes = append(out.Notes, "定时投递："+at.Format(time.RFC3339))
	}
	if req.TTL > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("TTL %s：到期未投递的任务按失败落账", req.TTL))
	}

	// 工作流路由：send 节点在运行时展开，静态列出节点引用的渠道。
	if len(rt.Workflow) > 0 {
		out.Workflow = true
		var wspec core.PipelineSpec
		if uerr := json.Unmarshal(rt.Workflow, &wspec); uerr == nil {
			seen := map[string]bool{}
			for _, n := range wspec.Nodes {
				if n.Type != "send" {
					continue
				}
				var w struct {
					Channel string `json:"channel"`
					Target  string `json:"target"`
				}
				_ = json.Unmarshal(n.With, &w)
				if w.Channel != "" && !seen[w.Channel] {
					seen[w.Channel] = true
					out.Channels = append(out.Channels, DryChannel{ID: w.Channel, Target: w.Target})
				}
			}
		}
		out.Notes = append(out.Notes, "工作流路由：条件/循环的分支在运行时决定，此处仅列出 send 节点引用的渠道")
		return out, nil
	}

	// 策略路由：按选择类策略展开渠道（与 Enqueue 同一入口函数）。
	if len(rt.ChannelIDs) == 0 {
		return nil, fmt.Errorf("engine: 路由 %q 未绑定渠道", req.RouteID)
	}
	env := exprEnv(req)
	selected, err := strat.SelectChannels(rt.ChannelIDs, e.randValue(), func(expression string) (bool, error) {
		return evalBoolExpr(env, expression)
	})
	if err != nil {
		return nil, fmt.Errorf("engine: 策略选择渠道: %w", err)
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("engine: 策略 %q 未选中任何渠道", strat.Type)
	}
	for _, cid := range selected {
		ch, err := e.Store.GetChannel(ctx, cid)
		if err != nil {
			return nil, fmt.Errorf("engine: 渠道 %q 不存在", cid)
		}
		out.Channels = append(out.Channels, DryChannel{ID: ch.ID, ProviderID: ch.ProviderID,
			Target: resolveTarget(req.Targets, ch.Config)})
	}
	if strat.Type == core.StrategyWeighted || strat.Type == core.StrategyCanary {
		out.Notes = append(out.Notes, "选择类策略含随机性：dry-run 的选中结果仅供预览，实际每次入队独立抽取")
	}
	return out, nil
}

// resolveTarget：消息级目标优先，否则取渠道配置的 default_target。
func resolveTarget(targets []core.Target, cfg json.RawMessage) string {
	if len(targets) > 0 && targets[0].ID != "" {
		return targets[0].ID
	}
	var m map[string]any
	if err := json.Unmarshal(cfg, &m); err != nil {
		return ""
	}
	if s, ok := m["default_target"].(string); ok {
		return s
	}
	return ""
}
