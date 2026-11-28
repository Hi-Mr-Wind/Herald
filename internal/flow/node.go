package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// nodeResult 是节点执行结果。
type nodeResult struct {
	status    string
	output    any
	errMsg    string
	wake      time.Time // waiting 时的唤醒时刻
	err       error     // 基础设施错误（直接冒泡，非业务失败）
	breakLoop bool      // break 节点触发：所属 loop 应提前收工
}

// execNode 分发节点执行。iteration：body 节点为迭代序号，顶层为 -1；
// act 为被激活的入边（error-handler 上下文用，可为 nil）。
func (e *exec) execNode(ctx context.Context, n core.NodeSpec, iteration int, item any, index int, act *core.EdgeSpec) nodeResult {
	if err := ctx.Err(); err != nil {
		return nodeResult{err: err}
	}
	if !e.dry && time.Now().After(e.deadline) {
		return e.failNode(ctx, n.ID, iteration, "超过运行 deadline")
	}
	// apply 生效值对齐（DSL §3「script 节点」apply）：本运行已有 apply 记录时把
	// env 的 payload/variables 对齐消息记录，挂起唤醒/断点续跑后下游立即看到新值。
	if err := e.syncAppliedContext(ctx); err != nil {
		return nodeResult{err: err}
	}
	// 首次执行落 running 记录（续跑/重进等待不再重复写）。
	if e.recs[recKey(n.ID, iteration)].ID == "" {
		if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusRunning, nil, ""); err != nil {
			return nodeResult{err: err}
		}
	}
	// 干跑模拟注入：命中则以注入结果代替节点真实执行（用于推演失败分支）。
	if o, ok := e.overrides[n.ID]; ok {
		return e.execOverride(ctx, n, iteration, o)
	}
	switch n.Type {
	case TypeCondition:
		return e.execCondition(ctx, n, iteration, item, index)
	case TypeSwitch:
		return e.execSwitch(ctx, n, iteration, item, index)
	case TypeTransform:
		return e.execTransform(ctx, n, iteration, item, index)
	case TypeTemplate:
		return e.execTemplate(ctx, n, iteration, item, index)
	case TypeScript:
		return e.execScript(ctx, n, iteration, item, index)
	case TypeDelay:
		return e.execDelay(ctx, n, iteration)
	case TypeWaitUntil:
		return e.execWaitUntil(ctx, n, iteration, item, index)
	case TypeSend:
		return e.execSend(ctx, n, iteration, item, index)
	case TypeLoop:
		return e.execLoop(ctx, n, iteration, item, index)
	case TypeFanout:
		return e.execFanout(ctx, n, iteration)
	case TypeMerge:
		return e.execMerge(ctx, n, iteration)
	case TypeErrorHandler:
		return e.execErrorHandler(ctx, n, iteration, act)
	case TypeBreak:
		return e.execBreak(ctx, n, iteration, item, index)
	default:
		return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("节点类型 %s 未实现（M4c/后续）", n.Type))
	}
}

// failNode 落账节点失败并返回结果（所有失败都留 NodeRunRecord）。
func (e *exec) failNode(ctx context.Context, nodeID string, iteration int, msg string) nodeResult {
	if err := e.writeNode(ctx, nodeID, iteration, core.NodeStatusFailed, nil, msg); err != nil {
		return nodeResult{err: err}
	}
	return nodeResult{status: core.NodeStatusFailed, errMsg: msg}
}

// okNode 落账节点成功。
func (e *exec) okNode(ctx context.Context, nodeID string, iteration int, output any) nodeResult {
	if err := e.writeNode(ctx, nodeID, iteration, core.NodeStatusSucceeded, output, ""); err != nil {
		return nodeResult{err: err}
	}
	return nodeResult{status: core.NodeStatusSucceeded, output: output}
}

// execOverride 执行干跑注入的模拟结果：不跑节点真实逻辑，直接按注入落
// 成功/失败记录，让下游边（含 error 分支）按真实语义路由。
func (e *exec) execOverride(ctx context.Context, n core.NodeSpec, iteration int, o NodeOverride) nodeResult {
	switch strings.ToLower(strings.TrimSpace(o.Mode)) {
	case "fail":
		msg := strings.TrimSpace(o.Error)
		if msg == "" {
			msg = "模拟失败（干跑注入）"
		}
		return e.failNode(ctx, n.ID, iteration, msg)
	case "success":
		var out any
		if len(o.Output) > 0 && string(o.Output) != "null" {
			if err := json.Unmarshal(o.Output, &out); err != nil {
				return e.failNode(ctx, n.ID, iteration, "模拟输出不是合法 JSON: "+err.Error())
			}
		}
		if out == nil {
			out = defaultOverrideOutput(n.Type)
		}
		// send 模拟成功仍登记「将投递渠道」，干跑结果表里保留投递预览。
		if n.Type == TypeSend {
			var w sendWith
			if err := json.Unmarshal(n.With, &w); err == nil && w.Channel != "" {
				e.wouldSend[n.ID] = append(e.wouldSend[n.ID], w.Channel)
			}
		}
		return e.okNode(ctx, n.ID, iteration, out)
	default:
		return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("模拟模式 %q 非法（只能是 fail/success）", o.Mode))
	}
}

// defaultOverrideOutput 是 success 注入未给输出时的节点类型缺省值：
// condition 默认走 true 分支、switch 默认不命中任何 case（走 default 边）。
func defaultOverrideOutput(typ string) any {
	switch typ {
	case TypeCondition:
		return map[string]any{"result": true}
	case TypeSwitch:
		return map[string]any{"value": ""}
	default:
		return map[string]any{"mock": true}
	}
}

// ---------------------------------------------------------------------------
// 各节点类型
// ---------------------------------------------------------------------------

// execCondition：with.expr 求值 bool；结果存 output.result（续跑时据此重放出边）。
func (e *exec) execCondition(ctx context.Context, n core.NodeSpec, iteration int, item any, index int) nodeResult {
	var w conditionWith
	if err := parseWith(n, &w); err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	res, err := evalBool(w.Expr, e.env(n.ID, item, index), e.extras)
	if err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	return e.okNode(ctx, n.ID, iteration, map[string]any{"result": res})
}

// execSwitch：with.expr 求值字符串；结果存 output.value（续跑时据此匹配 case 边）。
func (e *exec) execSwitch(ctx context.Context, n core.NodeSpec, iteration int, item any, index int) nodeResult {
	var w switchWith
	if err := parseWith(n, &w); err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	val, err := evalString(w.Expr, e.env(n.ID, item, index), e.extras)
	if err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	return e.okNode(ctx, n.ID, iteration, map[string]any{"value": val})
}

// execTransform：with.expr 求值存 output。
func (e *exec) execTransform(ctx context.Context, n core.NodeSpec, iteration int, item any, index int) nodeResult {
	var w transformWith
	if err := parseWith(n, &w); err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	v, err := evalExpr("any", w.Expr, e.env(n.ID, item, index), e.extras)
	if err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	return e.okNode(ctx, n.ID, iteration, v)
}

// execTemplate：with.template Go 模板渲染，结果存 output.text。
func (e *exec) execTemplate(ctx context.Context, n core.NodeSpec, iteration int, item any, index int) nodeResult {
	var w templateWith
	if err := parseWith(n, &w); err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	text, err := renderTemplate(n.ID, w.Template, e.templateData(n.ID, item, index), e.extras)
	if err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	return e.okNode(ctx, n.ID, iteration, map[string]any{"text": text})
}

// execDelay：with.duration 等待。挂起节点写 waiting + output.wake_at_ms，
// run 由 walk 置 waiting（WakeAt=now+dur），到期由 ClaimRuns 唤醒续跑。
// 非正时长立即成功；dry 模式虚拟立即成功。
func (e *exec) execDelay(ctx context.Context, n core.NodeSpec, iteration int) nodeResult {
	var w delayWith
	if err := parseWith(n, &w); err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	dur, err := time.ParseDuration(w.Duration)
	if err != nil {
		return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("with.duration 无法解析: %v", err))
	}
	now := time.Now()
	rec := e.recs[recKey(n.ID, iteration)]

	// 续跑：已挂起的 delay 到点即成功，未到点保持等待。
	if rec.Status == core.NodeStatusWaiting {
		wakeAt := time.UnixMilli(0)
		if m := recMap(rec); m != nil {
			if f, ok := m["wake_at_ms"].(float64); ok {
				wakeAt = time.UnixMilli(int64(f))
			}
		}
		if now.Before(wakeAt) {
			return nodeResult{status: core.NodeStatusWaiting, wake: wakeAt}
		}
		return e.okNode(ctx, n.ID, iteration, map[string]any{"duration": w.Duration, "wake_at_ms": wakeAt.UnixMilli()})
	}

	if e.dry {
		return e.okNode(ctx, n.ID, iteration, map[string]any{"duration": w.Duration, "dry_run": true})
	}
	if dur <= 0 {
		return e.okNode(ctx, n.ID, iteration, map[string]any{"duration": w.Duration, "wake_at_ms": now.UnixMilli()})
	}
	wakeAt := now.Add(dur)
	if wakeAt.After(e.deadline) {
		return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("延迟 %s 唤醒时间超出运行 deadline", w.Duration))
	}
	out := map[string]any{"duration": w.Duration, "wake_at_ms": wakeAt.UnixMilli()}
	if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusWaiting, out, ""); err != nil {
		return nodeResult{err: err}
	}
	return nodeResult{status: core.NodeStatusWaiting, wake: wakeAt}
}

// dailyRe 校验 wait-until 的 with.daily "HH:MM" 形状。
var dailyRe = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)

// nextDailyAt 返回 loc 时区下 HH:MM 的下一次出现（DSL §3「wait-until 节点」）：
// 今天还没到该时刻 → 今天；已过（或恰好等于当前时刻）→ 明天。
func nextDailyAt(now time.Time, hhmm string, loc *time.Location) time.Time {
	hh, _ := strconv.Atoi(hhmm[:2])
	mm, _ := strconv.Atoi(hhmm[3:])
	local := now.In(loc)
	t := time.Date(local.Year(), local.Month(), local.Day(), hh, mm, 0, 0, loc)
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// fmtRFC3339 渲染 RFC3339 时刻（有亚秒保留，无亚秒与 RFC3339 同形）。
func fmtRFC3339(t time.Time) string { return t.Format(time.RFC3339Nano) }

// parseWaitAt 解析 wait-until 的时刻字面量（DSL §3「wait-until 节点」）：
//   - RFC3339（如 "2026-12-01T09:00:00+08:00"，带偏移则偏移优先于 timezone）；
//   - 或 "2006-01-02 15:04:05" / "2006-01-02T15:04:05"（无时区，按 loc 解析，
//     loc 缺省系统时区）。
func parseWaitAt(s string, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if loc == nil {
		loc = time.Local
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("时刻 %q 无法解析（期望 2026-12-01 09:00:00 风格（配 timezone）或 RFC3339 2026-12-01T09:00:00+08:00）", s)
}

// exprToTime 把 wait-until expr 模式的表达式结果转为时刻（DSL §3）：
// 字符串按 parseWaitAt 两种格式解析；数字按 unix 秒（小数截断）；其余类型报错。
func exprToTime(v any, loc *time.Location) (time.Time, error) {
	switch t := v.(type) {
	case string:
		return parseWaitAt(t, loc)
	case float64:
		return time.Unix(int64(t), 0).In(loc), nil
	case int:
		return time.Unix(int64(t), 0).In(loc), nil
	case int64:
		return time.Unix(t, 0).In(loc), nil
	case time.Time:
		return t, nil
	default:
		return time.Time{}, fmt.Errorf("表达式结果 %v 不能解析为时刻（期望时刻字符串或 unix 秒数字）", v)
	}
}

// execWaitUntil：等到指定时刻（DSL §3「wait-until 节点」）。三选一：
//   - with.at：绝对时刻字面量（"2006-01-02 15:04:05" 配 with.timezone，缺省系统
//     时区；或 RFC3339，带偏移则偏移优先于 timezone）；
//   - with.daily："HH:MM"（可配 with.timezone）= 下一个该时刻；
//   - with.expr：表达式求值为时刻（env 同表达式环境；字符串按 at 两种格式解析，
//     数字 = unix 秒，小数截断）。
//
// 运行期解析失败 = 节点失败（不挂起，走 error 边/失败语义）。
// 复用 delay 的挂起/续跑机制：挂起节点写 waiting + output.wake_at_ms/until，
// run 由 walk 置 waiting（WakeAt=目标时刻），到期由 ClaimRuns 唤醒续跑；
// 断点续跑以节点记录为准（跨重启天然兼容）。目标时刻已过/恰好等于当前 →
// 立即成功 {waited:false}；正常等到 → {waited:true, until:<RFC3339>}。
// dry 模式虚拟立即成功。目标时刻超出运行 deadline → 节点失败（同 delay 护栏语义，
// 长等待需相应放大 limits.deadline）。
func (e *exec) execWaitUntil(ctx context.Context, n core.NodeSpec, iteration int, item any, index int) nodeResult {
	var w waitUntilWith
	if err := parseWith(n, &w); err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	now := time.Now()
	rec := e.recs[recKey(n.ID, iteration)]

	// 续跑：已挂起的 wait-until 到点即成功，未到点保持等待。
	// until 以挂起时落账的字符串为准（跨重启/时区渲染稳定）。
	if rec.Status == core.NodeStatusWaiting {
		wakeAt := time.UnixMilli(0)
		until := ""
		if m := recMap(rec); m != nil {
			if f, ok := m["wake_at_ms"].(float64); ok {
				wakeAt = time.UnixMilli(int64(f))
			}
			if s, ok := m["until"].(string); ok {
				until = s
			}
		}
		if now.Before(wakeAt) {
			return nodeResult{status: core.NodeStatusWaiting, wake: wakeAt}
		}
		if until == "" {
			until = fmtRFC3339(wakeAt)
		}
		return e.okNode(ctx, n.ID, iteration, map[string]any{"waited": true, "until": until})
	}

	loc := time.Local
	if w.Timezone != "" {
		var lerr error
		if loc, lerr = time.LoadLocation(w.Timezone); lerr != nil {
			return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("with.timezone 非法: %v", lerr))
		}
	}

	// 目标时刻：at=字面量；daily=下一个该时刻；expr=表达式求值。
	var until time.Time
	switch {
	case w.At != "":
		t, err := parseWaitAt(w.At, loc)
		if err != nil {
			return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("with.at %v", err))
		}
		until = t
	case w.Daily != "":
		if !dailyRe.MatchString(w.Daily) {
			return e.failNode(ctx, n.ID, iteration, "with.daily 必须为 HH:MM")
		}
		until = nextDailyAt(now, w.Daily, loc)
	case w.Expr != "":
		v, err := evalExpr("any", w.Expr, e.env(n.ID, item, index), e.extras)
		if err != nil {
			return e.failNode(ctx, n.ID, iteration, err.Error())
		}
		t, err := exprToTime(v, loc)
		if err != nil {
			return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("with.expr %v", err))
		}
		until = t
	default:
		return e.failNode(ctx, n.ID, iteration, "缺少 with.at / with.daily / with.expr（三选一）")
	}

	if e.dry {
		return e.okNode(ctx, n.ID, iteration, map[string]any{"waited": false, "dry_run": true})
	}
	// 目标时刻已过/恰好等于当前 → 立即通过。
	if !until.After(now) {
		return e.okNode(ctx, n.ID, iteration, map[string]any{"waited": false})
	}
	if until.After(e.deadline) {
		return e.failNode(ctx, n.ID, iteration,
			fmt.Sprintf("等待到 %s 超出运行 deadline（limits.deadline 需覆盖等待时长）", fmtRFC3339(until)))
	}
	out := map[string]any{"until": fmtRFC3339(until), "wake_at_ms": until.UnixMilli()}
	if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusWaiting, out, ""); err != nil {
		return nodeResult{err: err}
	}
	return nodeResult{status: core.NodeStatusWaiting, wake: until}
}

// execSend：with{channel,target?,template?,await?}。查渠道 + 插件版本后
// core.NewID("out") 组 OutboxRecord 走 AppendDeliveries 动态展开投递。
// await=true → 节点 waiting 并轮询投递终态（succeeded→节点成功/dead→节点失败走 error 边）；
// await 缺省 false → 立即成功 output={delivery_id}。dry 模式只登记 WouldSend。
func (e *exec) execSend(ctx context.Context, n core.NodeSpec, iteration int, item any, index int) nodeResult {
	var w sendWith
	if err := parseWith(n, &w); err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	if w.Channel == "" {
		return e.failNode(ctx, n.ID, iteration, "缺少 with.channel")
	}
	ch, err := e.st.GetChannel(ctx, w.Channel)
	if errors.Is(err, store.ErrNotFound) {
		return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("渠道 %q 不存在", w.Channel))
	}
	if err != nil {
		return nodeResult{err: fmt.Errorf("flow: 节点 %s 读取渠道 %q: %w", n.ID, w.Channel, err)}
	}
	p, ok := e.plugins.Get(ch.ProviderID)
	if !ok {
		return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("插件 %q 未注册", ch.ProviderID))
	}

	// 模板（若有）：渲染进节点输出文本。
	var text string
	if w.Template != "" {
		text, err = renderTemplate(n.ID, w.Template, e.templateData(n.ID, item, index), e.extras)
		if err != nil {
			return e.failNode(ctx, n.ID, iteration, err.Error())
		}
	}

	rec := e.recs[recKey(n.ID, iteration)]

	// 续跑：await 等待中 → 轮询投递终态。
	if rec.Status == core.NodeStatusWaiting {
		outMap := recMap(rec)
		deliveryID, _ := outMap["delivery_id"].(string)
		detail, err := e.st.GetMessage(ctx, e.run.MessageID)
		if errors.Is(err, store.ErrNotFound) {
			return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("消息 %q 不存在", e.run.MessageID))
		}
		if err != nil {
			return nodeResult{err: fmt.Errorf("flow: 节点 %s 查询投递 %s: %w", n.ID, deliveryID, err)}
		}
		var ob *store.OutboxRecord
		for i := range detail.Deliveries {
			if detail.Deliveries[i].ID == deliveryID {
				ob = &detail.Deliveries[i]
				break
			}
		}
		if ob == nil {
			return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("投递 %q 不存在", deliveryID))
		}
		switch ob.Status {
		case core.OutboxStatusSucceeded:
			out := map[string]any{"delivery_id": deliveryID, "external_id": ob.ExternalID}
			if text != "" {
				out["text"] = text
			}
			return e.okNode(ctx, n.ID, iteration, out)
		case core.OutboxStatusDead:
			return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("投递 %s 死信: %s", deliveryID, ob.LastError))
		default:
			// 仍在途：保持等待，到点再轮询。
			if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusWaiting, outMap, ""); err != nil {
				return nodeResult{err: err}
			}
			return nodeResult{status: core.NodeStatusWaiting, wake: time.Now().Add(awaitPoll)}
		}
	}

	// dry：虚拟投递，登记 WouldSend。
	if e.dry {
		e.wouldSend[n.ID] = append(e.wouldSend[n.ID], ch.ID)
		out := map[string]any{"channel": ch.ID, "dry_run": true}
		if text != "" {
			out["text"] = text
		}
		return e.okNode(ctx, n.ID, iteration, out)
	}

	// 首次执行：展开 outbox 行（挂在 run.MessageID 名下）。
	now := time.Now()
	outID := core.NewID("out")
	ob := store.OutboxRecord{
		ID:             outID,
		MessageID:      e.run.MessageID,
		ChannelID:      ch.ID,
		ProviderID:     ch.ProviderID,
		PluginVersion:  p.Version(),
		ConfigSnapshot: ch.Config,
		Target:         w.Target,
		Seq:            0,
		Status:         core.OutboxStatusPending,
		MaxAttempts:    e.r.maxAttempts(),
		NextAttemptAt:  now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := e.st.AppendDeliveries(ctx, e.run.MessageID, []store.OutboxRecord{ob}); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return e.failNode(ctx, n.ID, iteration, fmt.Sprintf("消息 %q 不存在（send 节点需要消息锚点）", e.run.MessageID))
		}
		return nodeResult{err: fmt.Errorf("flow: 节点 %s 追加投递: %w", n.ID, err)}
	}
	out := map[string]any{"delivery_id": outID}
	if text != "" {
		out["text"] = text
	}
	if w.Await {
		if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusWaiting, out, ""); err != nil {
			return nodeResult{err: err}
		}
		return nodeResult{status: core.NodeStatusWaiting, wake: now.Add(awaitPoll)}
	}
	return e.okNode(ctx, n.ID, iteration, out)
}

// execLoop：with.over 求值列表，按 body 执行图串行迭代（Phase 1 画布所见即所得）。
// 每迭代绑定 item（vars[as]）与 index；body 节点状态按迭代落记录；
// loop 自身记录 Output={"iteration": i} 作断点续跑锚点（崩溃后从第 i 续，
// 该迭代内已落账的 body 节点跳过/续跑）。
//
// 执行序（docs/specs/pipeline-dsl.md §5「执行序」）：
//   - body 成员间存在成员→成员边 → 边驱动 mini-walk（画什么顺序就跑什么顺序）；
//   - 成员之间零边（旧图）→ with.body 数组序兼容路径（现状语义，零回归）；
//   - 混用：连通部分按边、孤立成员按数组序追加执行（去重）。
//
// 护栏：maxIterations=min(with.maxIterations, limits.maxLoopIterations, 缺省 100)，
// 超出 → loop 节点失败（由其 error 边兜底，否则 run failed）。
func (e *exec) execLoop(ctx context.Context, n core.NodeSpec, iteration int, item any, index int) nodeResult {
	var w loopWith
	if err := parseWith(n, &w); err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	// 迭代来源二选一：over=求值列表；count=按次数（item=0..N-1）。
	var list []any
	if len(w.Count) > 0 {
		nCount, err := evalCount(w.Count, e.env(n.ID, item, index), e.extras)
		if err != nil {
			return e.failNode(ctx, n.ID, iteration, err.Error())
		}
		for i := 0; i < nCount; i++ {
			list = append(list, i)
		}
	} else {
		var err error
		list, err = evalList(w.Over, e.env(n.ID, item, index), e.extras)
		if err != nil {
			return e.failNode(ctx, n.ID, iteration, err.Error())
		}
	}
	maxIter := e.maxIterations(w)
	if len(list) > maxIter {
		return e.failNode(ctx, n.ID, iteration,
			fmt.Sprintf("loop 超过最大迭代次数: %d > %d", len(list), maxIter))
	}

	// 断点续跑：读锚点 iteration，从该次迭代继续。
	start := 0
	rec := e.recs[recKey(n.ID, iteration)]
	if rec.Status == core.NodeStatusRunning || rec.Status == core.NodeStatusWaiting {
		if m := recMap(rec); m != nil {
			if f, ok := m["iteration"].(float64); ok && f >= 0 {
				start = int(f)
			}
		}
	}

	g := e.bodyGraphs[n.ID]
	for i := start; i < len(list); i++ {
		if err := ctx.Err(); err != nil {
			return nodeResult{err: err}
		}
		// 迭代锚点：Output={"iteration": i}（崩溃后从第 i 续）。
		if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusRunning, map[string]any{"iteration": i}, ""); err != nil {
			return nodeResult{err: err}
		}
		iterItem := list[i]
		var br bodyIterResult
		if g != nil && g.edgeDriven {
			br = e.iterEdge(ctx, n, g, i, iterItem)
		} else {
			br = e.iterArray(ctx, n, g, i, iterItem)
		}
		switch {
		case br.infra != nil:
			return nodeResult{err: br.infra}
		case br.broke:
			// break 触发：跳过剩余迭代，loop 提前成功收工。
			return e.okNode(ctx, n.ID, iteration, map[string]any{"iteration": i + 1, "broken": true})
		case br.bizErr != nil:
			if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusFailed, map[string]any{"iteration": i}, br.bizErr.Error()); err != nil {
				return nodeResult{err: err}
			}
			return nodeResult{status: core.NodeStatusFailed, errMsg: br.bizErr.Error()}
		case br.wake != nil:
			// loop 置 waiting（保留 iteration 锚点），run 由 walk 挂起。
			if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusWaiting, map[string]any{"iteration": i}, ""); err != nil {
				return nodeResult{err: err}
			}
			return nodeResult{status: core.NodeStatusWaiting, wake: *br.wake}
		}
	}
	out := map[string]any{"iteration": len(list)}
	return e.okNode(ctx, n.ID, iteration, out)
}

// tryCatch 处理 loop body 内节点失败（catch 语义）：
//   - 接了 error 兜底（出边 when="error" 指向 error-handler）→ 执行兜底分支
//     （error-handler 及其成功传播可达的普通出边闭包），视为"已处理" → (nil, false, nil)；
//   - 兜底分支里 break 触发 → (nil, true, nil)，loop 提前收工；
//   - 兜底分支进入等待（delay 等）→ (wake, false, nil)，loop 挂起续跑；
//   - 无兜底 / 兜底自身失败（双重故障）→ (nil, false, err)，循环失败。
//
// 兜底分支各节点按迭代落记录：已 succeeded 的跳过（防双跑，脊柱后续遇到
// 同样跳过）；回连 loop 的边表示迭代结束，不再展开。
func (e *exec) tryCatch(ctx context.Context, nodeID string, iteration int, item any, index int) (*time.Time, bool, error) {
	var edge *core.EdgeSpec
	for i := range e.allSuccs[nodeID] {
		if e.allSuccs[nodeID][i].When == "error" {
			edge = &e.allSuccs[nodeID][i]
			break
		}
	}
	if edge == nil {
		rec := e.recs[recKey(nodeID, iteration)]
		msg := rec.Error
		if msg == "" {
			msg = fmt.Sprintf("body 节点 %s 在第 %d 次迭代失败", nodeID, iteration)
		}
		return nil, false, fmt.Errorf("%s", msg)
	}
	queue := []string{edge.To}
	seen := map[string]bool{}
	first := true
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		bn, ok := e.nodes[id]
		if !ok || bn.Type == TypeLoop {
			continue // 回连 loop = 迭代收尾，不递归执行 loop
		}
		var act *core.EdgeSpec
		if first {
			act = edge // error-handler 的失败上下文（error/failed_node）
			first = false
		}
		rec := e.recs[recKey(id, iteration)]
		if rec.Status == core.NodeStatusSucceeded {
			// 已执行过：继续传播其成功出边下游（防断链）。
			for _, ed := range e.allSuccs[id] {
				if ed.When == "" {
					queue = append(queue, ed.To)
				}
			}
			continue
		}
		if rec.Status == core.NodeStatusFailed {
			return nil, false, fmt.Errorf("兜底分支节点 %s 失败: %s", id, rec.Error)
		}
		res := e.execNode(ctx, bn, iteration, item, index, act)
		if res.err != nil {
			return nil, false, res.err
		}
		if res.breakLoop {
			return nil, true, nil // 兜底链里的 break：loop 提前收工
		}
		switch res.status {
		case core.NodeStatusFailed:
			return nil, false, fmt.Errorf("兜底分支节点 %s 失败: %s", id, res.errMsg)
		case core.NodeStatusWaiting:
			w := res.wake
			return &w, false, nil
		}
		for _, ed := range e.allSuccs[id] {
			if ed.When == "" {
				queue = append(queue, ed.To)
			}
		}
	}
	return nil, false, nil
}

// execBreak：跳出循环（loop body/catch 子图内专用）。
// with.expr 为空 = 无条件跳出（执行到即收工）；否则求值为真才跳出，
// 为假则本节点 succeeded（output={break:false}）继续脊柱。
// 跳出时 output={break:true}，所属 loop 以 {iteration:N, broken:true} 提前成功收工。
func (e *exec) execBreak(ctx context.Context, n core.NodeSpec, iteration int, item any, index int) nodeResult {
	var w struct {
		Expr string `json:"expr"`
	}
	_ = parseWith(n, &w)
	fire := true
	if w.Expr != "" {
		v, err := evalBool(w.Expr, e.env(n.ID, item, index), e.extras)
		if err != nil {
			return e.failNode(ctx, n.ID, iteration, err.Error())
		}
		fire = v
	}
	if !fire {
		return e.okNode(ctx, n.ID, iteration, map[string]any{"break": false})
	}
	if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusSucceeded, map[string]any{"break": true}, ""); err != nil {
		return nodeResult{err: err}
	}
	return nodeResult{status: core.NodeStatusSucceeded, output: map[string]any{"break": true}, breakLoop: true}
}

// maxIterations 护栏取收紧值：min(with.maxIterations, limits.maxLoopIterations, 缺省 100)。
func (e *exec) maxIterations(w loopWith) int {
	m := defaultMaxIterations
	if w.MaxIterations > 0 && w.MaxIterations < m {
		m = w.MaxIterations
	}
	if lim := e.spec.Limits.MaxLoopIterations; lim > 0 && lim < m {
		m = lim
	}
	return m
}

// execFanout：透传。单前驱原样透传其 output；多前驱按前驱 ID 归并；无前驱透传 payload。
func (e *exec) execFanout(ctx context.Context, n core.NodeSpec, iteration int) nodeResult {
	preds := e.predNodesIter(n.ID, iteration)
	var out any
	switch len(preds) {
	case 0:
		out = e.input.Payload
	case 1:
		out = e.nodeOutput(preds[0], e.nodeIterOf(preds[0], iteration))
	default:
		out = e.mergeOutputs(preds, iteration)
	}
	return e.okNode(ctx, n.ID, iteration, out)
}

// mergeWith 是 merge 节点的 with 形状（DSL §3「merge 节点」）。
// K 是成功定数（quorum）："4 个渠道 3 个成功就算赢"。
//   - K=0（或缺省 with）：等全部前驱终态（现状行为，零改动语义）；
//   - K>0：k 条入边分支成功即提前成功，不等其余分支。
//
// 校验（Validate）：K 不能为负，且不得超过入边分支数（否则永不可能达成）。
type mergeWith struct {
	K int `json:"k"`
}

// mergeK 读取 merge 节点的 k 定数（with 缺失/解析失败按 0 处理，保持缺省语义）。
func mergeK(n core.NodeSpec) int {
	if len(n.With) == 0 {
		return 0
	}
	var w mergeWith
	if err := json.Unmarshal(n.With, &w); err != nil {
		return 0
	}
	return w.K
}

// execMerge：k=0（或缺省）合并全部前驱 output（按前驱 ID 归并成 map，原形态不变）；
// 带 k（with.k>0）时按定数语义（DSL §3「merge 节点」）：
//   - 成功分支 ≥ k → 提前成功（不等其余，waiting 分支也不等），并把尚未开始、
//     下游闭包仅汇入本 merge 的分支节点写 skipped（省掉多余发送；已在途的不撤回）；
//   - 全部前驱终态仍 < k → 失败（错误文本含成功数/要求数，error 边可兜底）；
//   - k 未达成且仍有分支在途 → 保持等待（waiting 分支不算终态）。
//
// 输出：k=0 = 前驱输出归并 map；k>0 =
// {"succeeded":[节点id…（升序）], "failed":[…（升序）], "k":N, "total":M}
// （total=入边分支数；未启动/在途/skipped 分支两个列表都不出现）。
func (e *exec) execMerge(ctx context.Context, n core.NodeSpec, iteration int) nodeResult {
	k := mergeK(n)
	if k <= 0 {
		return e.okNode(ctx, n.ID, iteration, e.mergeOutputs(e.predNodesIter(n.ID, iteration), iteration))
	}
	preds := e.predNodesIter(n.ID, iteration)
	succeeded, failed, allSettled := e.quorumBranches(n.ID, iteration)
	out := map[string]any{"succeeded": succeeded, "failed": failed, "k": k, "total": len(preds)}
	if len(succeeded) >= k {
		// 提前成功：先跳过未启动的同汇分支（断点续跑以记录为准、幂等），
		// 再落成功记录（崩溃后 merge 记录已落则不重算）。
		if err := e.skipIdleBranches(ctx, n.ID, iteration); err != nil {
			return nodeResult{err: err}
		}
		return e.okNode(ctx, n.ID, iteration, out)
	}
	if !allSettled {
		// 仍有分支在途且 k 未达成：继续等（await/delay/wait-until 挂起不算终态）。
		if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusWaiting, out, ""); err != nil {
			return nodeResult{err: err}
		}
		return nodeResult{status: core.NodeStatusWaiting, wake: time.Now().Add(awaitPoll)}
	}
	// 全部终态仍 < k → 失败（错误文本含成功数/要求数；失败输出同样带定数明细，
	// error 边上的 error-handler 可直接消费 succeeded/failed/k/total）。
	msg := fmt.Sprintf("merge 定数未达成: 成功 %d 条，要求 %d 条（共 %d 条分支）", len(succeeded), k, len(preds))
	if err := e.writeNode(ctx, n.ID, iteration, core.NodeStatusFailed, out, msg); err != nil {
		return nodeResult{err: err}
	}
	return nodeResult{status: core.NodeStatusFailed, errMsg: msg}
}

// skipIdleBranches：k 定数提前放行后，把"尚未开始（无节点记录）且下游闭包仅汇入
// 本 merge"的分支节点写 skipped（省掉多余发送）。保守边界（避免误伤共享节点）：
//   - 有任何其他下游（共享数据节点、共享汇点；error 兜底出边同样计入"其他下游"）
//     即不跳——只跳"无其他下游"的纯分支节点；
//   - 已在途的分支不撤回（waiting/running/终态记录照常跑完），skipped 传播照旧。
//
// 迭代内与顶层同语义（记录按 nodeIterOf 落对应迭代）。
func (e *exec) skipIdleBranches(ctx context.Context, mergeID string, iteration int) error {
	memo := map[string]bool{}
	// confined：节点未开始，且沿非 error 出边往下走最终只汇入本 merge
	// （下游每个节点要么是本 merge、要么同样 confined；递归天然覆盖分支链）。
	var confined func(id string) bool
	confined = func(id string) bool {
		if v, ok := memo[id]; ok {
			return v
		}
		memo[id] = false // 环兜底（Validate 已拒顶层环；body 内环按不可跳处理）
		if e.recs[recKey(id, e.nodeIterOf(id, iteration))].ID != "" {
			return false // 已在途/已终态：不撤回
		}
		hasSucc := false
		for _, ed := range e.allSuccs[id] {
			if ed.When == "error" {
				continue // error 兜底出边不计入数据下游
			}
			if ed.To == e.bodyOf[id] {
				continue // body 成员回连所属 loop = 迭代收尾标记，非数据下游
			}
			hasSucc = true
			if ed.To == mergeID {
				continue
			}
			if !confined(ed.To) {
				return false // 有其他下游（共享节点）：不跳
			}
		}
		if !hasSucc {
			return false // 无数据下游：不是本 merge 的分支
		}
		memo[id] = true
		return true
	}
	for _, n := range e.spec.Nodes {
		if n.ID == mergeID {
			continue
		}
		if !confined(n.ID) {
			continue
		}
		if err := e.writeNode(ctx, n.ID, e.nodeIterOf(n.ID, iteration), core.NodeStatusSkipped, nil, ""); err != nil {
			return err
		}
	}
	return nil
}

// execErrorHandler：error 边进入时透传失败上下文（output={error, failed_node}
// 并并入失败节点输出）；普通进入时透传前驱输出。
func (e *exec) execErrorHandler(ctx context.Context, n core.NodeSpec, iteration int, act *core.EdgeSpec) nodeResult {
	out := map[string]any{}
	if act != nil && act.When == "error" {
		srcIter := -1
		if e.bodyOf[act.From] != "" {
			srcIter = iteration
		}
		rec := e.recs[recKey(act.From, srcIter)]
		out["error"] = rec.Error
		out["failed_node"] = act.From
		if m := recMap(rec); m != nil {
			for k, v := range m {
				if k == "error" || k == "failed_node" {
					continue
				}
				out[k] = v
			}
		}
	} else {
		preds := e.predNodesIter(n.ID, iteration)
		if len(preds) == 1 {
			if v := e.nodeOutput(preds[0], e.nodeIterOf(preds[0], iteration)); v != nil {
				if m, ok := v.(map[string]any); ok {
					for k, mv := range m {
						out[k] = mv
					}
				} else {
					out["in"] = v
				}
			}
		} else {
			for k, v := range e.mergeOutputs(preds, iteration) {
				out[k] = v
			}
		}
	}
	return e.okNode(ctx, n.ID, iteration, out)
}
