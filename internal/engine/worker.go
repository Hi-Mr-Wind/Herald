package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
)

// Worker 是 outbox 消费者：认领（SKIP LOCKED + 租约）→ 调用 Provider → 落账。
// 崩溃后租约过期的任务会被重新认领，保证 at-least-once（ADR-0003）。
// 策略运行时（failover 链 / quorum / 渠道闸）在这里执行（docs/specs/policy-spec.md）。
type Worker struct {
	Store   store.Store
	Plugins *plugin.Registry
	Policy  RetryPolicy
	Workers int           // 并发处理数
	Poll    time.Duration // 轮询间隔
	Lease   time.Duration // 租约时长
	Timeout time.Duration // 单次投递尝试超时
	// Gate 是渠道准入闸（限流/熔断），nil 表示不拦截。
	Gate ChannelGate
	// Metrics 是指标出口，nil 时用 obs.Nop()。
	Metrics obs.Metrics
	Log     *slog.Logger
}

// ChannelGate 提供认领前的渠道准入判断（限流/熔断）。
type ChannelGate interface {
	// Configure 注册/更新渠道限流参数（入队与发送前调用）。
	Configure(channelID string, ratePerSec float64, burst int)
	// ConfigureBreaker 注册/更新渠道级熔断参数覆盖（<=0 的维度回退全局值）。
	ConfigureBreaker(channelID string, failures int, cooldown time.Duration)
	// Blocked 返回当前应排除认领的渠道（熔断开路或令牌耗尽）。
	Blocked() []string
	// Allow 发送前确认并消耗一次令牌（竞态兜底）。
	Allow(channelID string) bool
	// Record 记录投递结果（驱动熔断器）。
	Record(channelID string, ok bool)
}

// Run 启动 worker 池，阻塞到 ctx 取消。返回时在途任务已尽量完成。
func (w *Worker) Run(ctx context.Context) error {
	if w.Workers < 1 {
		w.Workers = 1
	}
	if w.Poll <= 0 {
		w.Poll = 200 * time.Millisecond
	}
	if w.Log == nil {
		w.Log = slog.Default()
	}
	owner := instanceOwner()

	ticker := time.NewTicker(w.Poll)
	defer ticker.Stop()

	sem := make(chan struct{}, w.Workers)
	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		batch, err := w.Store.Claim(ctx, owner, time.Now(), w.Lease, w.Workers*2, w.excludedChannels())
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			w.Log.Error("认领失败", "err", err)
		}
		for _, o := range batch {
			sem <- struct{}{}
			wg.Add(1)
			go func(o store.OutboxRecord) {
				defer wg.Done()
				defer func() { <-sem }()
				w.process(ctx, o)
			}(o)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// process 处理一次投递任务（一次尝试）。
func (w *Worker) process(ctx context.Context, o store.OutboxRecord) {
	start := time.Now()
	attempt := store.AttemptRecord{
		ID:        core.NewID("att"),
		OutboxID:  o.ID,
		Attempt:   o.Attempts,
		StartedAt: start,
	}

	finish := func(res *core.SendResult, err error) {
		attempt.FinishedAt = time.Now()
		if res != nil {
			attempt.OK = res.OK
			attempt.Retryable = res.Retryable
			attempt.ExternalID = res.ExternalID
			attempt.Error = res.Error
		}
		if err != nil {
			attempt.Error = err.Error()
		}
		// 投递明细摘要（res.Log，如 hosted 逐会话结果）拼进尝试日志。
		if res != nil && res.Log != "" {
			if attempt.Error != "" {
				attempt.Error += "; "
			}
			attempt.Error += res.Log
		}
		if aerr := w.Store.InsertAttempt(ctx, attempt); aerr != nil {
			w.Log.Error("写入投递尝试失败", "outbox", o.ID, "err", aerr)
		}
	}

	p, ok := w.Plugins.Get(o.ProviderID)

	detail, err := w.Store.GetMessage(ctx, o.MessageID)
	if err != nil {
		readErr := fmt.Sprintf("读取消息失败: %v", err)
		// 读不到消息 = 拿不到链路关联信息：独立 trace 记录本次尝试。
		ctx, endSpan := obs.StartSpan(ctx, "delivery.attempt", attemptSpanAttrs(o)...)
		defer endSpan()
		finish(nil, err)
		w.settle(ctx, o, store.FailRecord{LastError: readErr})
		w.observe(ctx, o, obs.OutcomeDead, start)
		w.logDelivery(ctx, o, obs.OutcomeDead, start, "", readErr)
		return
	}

	// delivery.attempt span：一次投递尝试（覆盖渠道插件 Send，同 ctx 传导给插件层）。
	// 消息 metadata 带 enqueue 的 trace_id 时以 span link 指向 enqueue span（异步
	// 语义：attempt 自成 trace，link 关联 producer 侧）；消息无 trace_id 时独立 trace。
	var endSpan obs.EndFunc
	if link, lok := obs.LinkFromMetadata(detail.Message.Metadata); lok {
		ctx, endSpan = obs.StartSpanWithLink(ctx, "delivery.attempt", link,
			append(attemptSpanAttrs(o), obs.String("trace_id", detail.Message.Metadata[obs.MetaTraceID]))...)
	} else {
		ctx, endSpan = obs.StartSpan(ctx, "delivery.attempt", attemptSpanAttrs(o)...)
	}
	defer endSpan()

	if !ok {
		missErr := fmt.Sprintf("插件 %q 未安装", o.ProviderID)
		finish(nil, fmt.Errorf("%s", missErr))
		w.settle(ctx, o, store.FailRecord{LastError: missErr})
		w.observe(ctx, o, obs.OutcomeDead, start)
		w.logDelivery(ctx, o, obs.OutcomeDead, start, "", missErr)
		return
	}

	// 策略快照：空/解析失败按 fanout 兜底（在途消息不受配置错误影响）。
	strat := w.strategyOf(detail.Message.Policy)

	// 渠道级覆盖：配置快照的 rate_per_sec/rate_burst/breaker_* 发送前热应用。
	if w.Gate != nil {
		rate, burst, bf, bc := parseGateConfig(o.ConfigSnapshot)
		w.Gate.Configure(o.ChannelID, rate, burst)
		w.Gate.ConfigureBreaker(o.ChannelID, bf, bc)
	}

	// 渠道闸（限流/熔断）：发送前拦截，RefundAttempt 不烧尝试次数，退避 1s 重排。
	if w.Gate != nil && !w.Gate.Allow(o.ChannelID) {
		finish(&core.SendResult{OK: false, Retryable: true, Error: "gated"}, nil)
		w.settle(ctx, o, store.FailRecord{
			LastError:     "渠道限流/熔断拦截",
			Retry:         true,
			NextAttemptAt: time.Now().Add(time.Second),
			RefundAttempt: true,
		})
		w.observe(ctx, o, obs.OutcomeRetry, start)
		w.logDelivery(ctx, o, obs.OutcomeRetry, start, "", "渠道限流/熔断拦截")
		w.metrics().RateLimited(o.ChannelID)
		return
	}

	msg := core.Message{
		ID:          o.MessageID,
		RouteID:     detail.Message.RouteID,
		Format:      detail.Message.Format,
		Payload:     detail.Message.Payload,
		Variables:   detail.Message.Variables,
		Metadata:    detail.Message.Metadata,
		Attachments: detail.Message.Attachments,
		Priority:    detail.Message.Priority,
		CreatedAt:   detail.Message.CreatedAt,
	}
	// TTL 执行：创建后超过 TTL 的消息不再投递（按不可重试失败落账）。
	if detail.Message.TTL > 0 && time.Now().After(detail.Message.CreatedAt.Add(detail.Message.TTL)) {
		// 此路径不记指标/日志（保持既有行为），只补 attempt span 属性与失败事件。
		obs.SetAttrs(ctx,
			obs.String("outcome", string(obs.OutcomeDead)),
			obs.Int64("latency_ms", time.Since(start).Milliseconds()))
		obs.RecordError(ctx, errors.New("消息已过 TTL 有效期，未投递"))
		finish(nil, fmt.Errorf("消息已过 TTL 有效期，未投递"))
		w.settle(ctx, o, store.FailRecord{LastError: "消息已过 TTL 有效期，未投递"})
		return
	}
	if len(detail.Message.Targets) > 0 {
		// 多收件人场景（如邮件）：传全量接收方，单目标取首个的语义由插件层决定。
		msg.Targets = detail.Message.Targets
	} else if o.Target != "" {
		msg.Targets = []core.Target{{Kind: "raw", ID: o.Target}}
	}

	sendCtx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	res, serr := p.Send(sendCtx, &msg, o.ConfigSnapshot)
	sendOK := serr == nil && res != nil && res.OK
	// 发送结果驱动熔断器（成功闭合 / 失败计数）。
	if w.Gate != nil {
		w.Gate.Record(o.ChannelID, sendOK)
	}

	if sendOK {
		finish(res, nil)
		if err := w.Store.Complete(ctx, o.ID, res.ExternalID, time.Now()); err != nil {
			w.Log.Error("落账成功失败", "outbox", o.ID, "err", err)
		}
		w.observe(ctx, o, obs.OutcomeOK, start)
		w.logDelivery(ctx, o, obs.OutcomeOK, start, res.ExternalID, "")
		w.onDelivered(ctx, strat, detail, o) // 策略收尾：failover/quorum 抑制其余
		// 回调：投递成功事件（含尝试轨迹与消息状态）。
		w.dispatchCallback(&detail.Message, w.callbackEvent(ctx, o, &detail.Message,
			"delivery.succeeded", true, res.ExternalID, ""))
		return
	}

	// 失败：Provider 返回的 retryable 决定值不值得重试；尝试次数耗尽或不可重试 → 死信。
	retryable := serr == nil && res != nil && res.Retryable
	lastErr := ""
	switch {
	case serr != nil:
		lastErr = serr.Error()
	case res != nil:
		lastErr = res.Error
	}
	finish(res, serr)

	rec := store.FailRecord{LastError: lastErr, Retry: retryable && o.Attempts < o.MaxAttempts}
	if rec.Retry {
		rec.NextAttemptAt = time.Now().Add(w.Policy.NextBackoff(o.Attempts))
		w.settle(ctx, o, rec)
		w.observe(ctx, o, obs.OutcomeRetry, start)
		w.logDelivery(ctx, o, obs.OutcomeRetry, start, "", lastErr)
		return
	}

	// 彻底失败（本该进死信）前的策略收尾。
	outcome := obs.OutcomeDead
	if serr != nil {
		outcome = obs.OutcomeError
	}
	if strat.Type == core.StrategyQuorum && w.quorumReached(ctx, strat, detail, o.MessageID) {
		// quorum 已达标：本行记为策略性抑制而不是死信（消息聚合为 sent）。
		rec.Suppress = true
		outcome = obs.OutcomeSuppressed
	}
	w.settle(ctx, o, rec)
	w.observe(ctx, o, outcome, start)
	w.logDelivery(ctx, o, outcome, start, "", lastErr)
	if strat.Type == core.StrategyFailover && !rec.Suppress {
		// failover 链：彻底失败后激活下一个后备（waiting → pending）。
		if ok, err := w.Store.ActivateNext(ctx, o.MessageID, o.Seq, time.Now()); err != nil {
			w.Log.Error("激活链上下一个失败", "outbox", o.ID, "err", err)
		} else if !ok {
			w.Log.Warn("failover 链已耗尽", "outbox", o.ID, "message", o.MessageID, "seq", o.Seq)
		}
	}
}

// onDelivered 成功落账后的策略收尾：
// failover 任一成功即抑制其余后备；quorum 达标后抑制未尝试的剩余任务。
func (w *Worker) onDelivered(ctx context.Context, strat core.Strategy, detail *store.MessageDetail, o store.OutboxRecord) {
	var suppress bool
	switch strat.Type {
	case core.StrategyFailover:
		suppress = true
	case core.StrategyQuorum:
		suppress = w.quorumReached(ctx, strat, detail, o.MessageID)
	}
	if !suppress {
		return
	}
	if _, err := w.Store.SuppressWaiting(ctx, o.MessageID, time.Now()); err != nil {
		w.Log.Error("抑制剩余任务失败", "outbox", o.ID, "err", err)
	}
}

// quorumReached 判定 quorum 是否达标：k=0 表示全部（用该消息的投递行数）。
func (w *Worker) quorumReached(ctx context.Context, strat core.Strategy, detail *store.MessageDetail, messageID string) bool {
	need := strat.K
	if need <= 0 {
		need = len(detail.Deliveries)
	}
	n, err := w.Store.CountSucceeded(ctx, messageID)
	if err != nil {
		w.Log.Error("统计成功数失败", "message", messageID, "err", err)
		return false
	}
	return n >= need
}

// strategyOf 解析消息的策略快照；空/失败按 fanout 兜底。
func (w *Worker) strategyOf(raw json.RawMessage) core.Strategy {
	s, err := core.ParseStrategy(raw)
	if err != nil {
		if w.Log != nil {
			w.Log.Warn("策略快照解析失败，按 fanout 处理", "err", err)
		}
		return core.Strategy{Type: core.StrategyFanout}
	}
	return s
}

// metrics 返回指标出口，nil 退化为无操作实现。
func (w *Worker) metrics() obs.Metrics {
	if w.Metrics != nil {
		return w.Metrics
	}
	return obs.Nop()
}

// observe 记录一次投递尝试的指标（每次尝试落账时调用），并给 delivery.attempt
// span 补 outcome / latency_ms 属性。outcome 映射：成功→ok、可重试→retry、
// 死信→dead、抑制→suppressed、Send 错误→error。
func (w *Worker) observe(ctx context.Context, o store.OutboxRecord, outcome obs.DeliveryOutcome, start time.Time) {
	d := time.Since(start)
	w.metrics().DeliveryAttempt(o.ChannelID, o.ProviderID, outcome, d)
	obs.SetAttrs(ctx,
		obs.String("outcome", string(outcome)),
		obs.Int64("latency_ms", d.Milliseconds()))
}

// logDelivery 每次投递落账记一行日志（≤1 行/投递，别刷屏）：
// 成功 INFO、重试 WARN、死信 ERROR、策略抑制 INFO。
// errStr 非空时同步记为 attempt span 的失败事件（err）。
func (w *Worker) logDelivery(ctx context.Context, o store.OutboxRecord, outcome obs.DeliveryOutcome, start time.Time, externalID, errStr string) {
	dur := fmt.Sprintf("%dms", time.Since(start).Milliseconds())
	switch outcome {
	case obs.OutcomeOK:
		w.Log.Info("delivery ok", "channel", o.ChannelID, "message", o.MessageID,
			"dur", dur, "external_id", externalID)
	case obs.OutcomeRetry:
		w.Log.Warn("delivery retry", "channel", o.ChannelID, "message", o.MessageID,
			"attempt", fmt.Sprintf("%d/%d", o.Attempts, o.MaxAttempts), "err", errStr)
	case obs.OutcomeSuppressed:
		w.Log.Info("delivery suppressed", "channel", o.ChannelID, "message", o.MessageID, "err", errStr)
	default: // OutcomeDead / OutcomeError：进死信
		w.Log.Error("delivery dead", "channel", o.ChannelID, "message", o.MessageID,
			"attempt", fmt.Sprintf("%d/%d", o.Attempts, o.MaxAttempts), "err", errStr)
	}
	if errStr != "" {
		obs.RecordError(ctx, errors.New(errStr))
	}
}

// attemptSpanAttrs 是 delivery.attempt span 的基础属性（outcome/latency_ms
// 由 observe 在落账时补）。
func attemptSpanAttrs(o store.OutboxRecord) []obs.Attr {
	return []obs.Attr{
		obs.String("channel_id", o.ChannelID),
		obs.String("provider_id", o.ProviderID),
		obs.String("message_id", o.MessageID),
		obs.Int("attempt", o.Attempts),
	}
}

// settle 落账失败（重排、死信或策略性抑制），只在落账出错时告警。
// 投递结果本身由 logDelivery 每次落账记一行。
func (w *Worker) settle(ctx context.Context, o store.OutboxRecord, rec store.FailRecord) {
	if err := w.Store.Fail(ctx, o.ID, rec, time.Now()); err != nil {
		w.Log.Error("落账失败", "outbox", o.ID, "err", err)
		return
	}
	// 回调：仅终态死信（重排与策略性抑制不回调）。
	if !rec.Retry && !rec.Suppress {
		if detail, err := w.Store.GetMessage(ctx, o.MessageID); err == nil {
			w.dispatchCallback(&detail.Message, w.callbackEvent(ctx, o, &detail.Message,
				"delivery.dead", false, "", rec.LastError))
		}
	}
}

// excludedChannels 返回当前应被认领排除的渠道（限流/熔断开路，不烧尝试次数）。
func (w *Worker) excludedChannels() []string {
	if w.Gate == nil {
		return nil
	}
	return w.Gate.Blocked()
}

// instanceOwner 生成本进程的租约持有者标识。
func instanceOwner() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("%s-%d", host, os.Getpid())
}
