package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// —— 测试辅助 ——

// schedWorkflow 是 schedule 触发器路由的工作流模板（%s = trigger.config）。
const schedWorkflow = `{
  "trigger": {"type": "schedule", "config": %s},
  "nodes": [{"id": "t1", "type": "transform", "with": {"expr": "1"}}],
  "edges": []
}`

// mustScheduleRoute 创建一条 schedule 触发器路由。
func mustScheduleRoute(t *testing.T, st store.Store, id, config string) {
	t.Helper()
	now := time.Now()
	if err := st.CreateRoute(context.Background(), store.RouteRecord{
		ID: id, Name: id, Enabled: true,
		Workflow:  json.RawMessage(strings.Replace(schedWorkflow, "%s", config, 1)),
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateRoute %s: %v", id, err)
	}
}

// setScheduleRoute 更新路由的 schedule config（模拟管理面改 cron）。
func setScheduleRoute(t *testing.T, st store.Store, id, config string) {
	t.Helper()
	rt, err := st.GetRoute(context.Background(), id)
	if err != nil {
		t.Fatalf("GetRoute %s: %v", id, err)
	}
	rt.Workflow = json.RawMessage(strings.Replace(schedWorkflow, "%s", config, 1))
	rt.UpdatedAt = time.Now()
	if err := st.UpdateRoute(context.Background(), *rt); err != nil {
		t.Fatalf("UpdateRoute %s: %v", id, err)
	}
}

// schedOf 读取一条路由的计时器（无则 nil）。
func schedOf(m *TriggerManager, id string) *scheduleTimer {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.scheds[id]
}

func schedCount(m *TriggerManager) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.scheds)
}

// routeMsgs 读取某路由的全部消息锚点。
func routeMsgs(t *testing.T, st store.Store, routeID string) []store.MessageRecord {
	t.Helper()
	msgs, err := st.ListMessages(context.Background(), store.MessageFilter{RouteID: routeID})
	if err != nil {
		t.Fatalf("ListMessages %s: %v", routeID, err)
	}
	return msgs
}

// routeRuns 读取某路由的全部运行。
func routeRuns(t *testing.T, st store.Store, routeID string) []store.RunRecord {
	t.Helper()
	runs, err := st.ListRuns(context.Background(), routeID, 20)
	if err != nil {
		t.Fatalf("ListRuns %s: %v", routeID, err)
	}
	return runs
}

// —— schedule 触发器 config 解析 ——

func TestParseScheduleTrigger(t *testing.T) {
	// 全字段。
	cfg, err := parseScheduleTrigger(json.RawMessage(
		`{"cron":"0 9 * * *","timezone":"Asia/Shanghai","input":{"seed":"x","n":1}}`))
	if err != nil {
		t.Fatalf("parseScheduleTrigger: %v", err)
	}
	if cfg.Cron != "0 9 * * *" || cfg.Timezone != "Asia/Shanghai" {
		t.Fatalf("字段解析错误: %+v", cfg)
	}
	if cfg.Input["seed"] != "x" || cfg.Input["n"] != float64(1) {
		t.Fatalf("input 解析错误: %+v", cfg.Input)
	}

	// 缺省：timezone 空、input {}（可空={}）。
	cfg, err = parseScheduleTrigger(json.RawMessage(`{"cron":"@every 10s"}`))
	if err != nil || cfg.Timezone != "" || cfg.Input == nil || len(cfg.Input) != 0 {
		t.Fatalf("缺省值错误: cfg=%+v err=%v", cfg, err)
	}
	// input:null 同样按 {}。
	cfg, err = parseScheduleTrigger(json.RawMessage(`{"cron":"0 9 * * *","input":null}`))
	if err != nil || len(cfg.Input) != 0 {
		t.Fatalf("input null 应为 {}: cfg=%+v err=%v", cfg, err)
	}

	cases := []struct {
		name string
		cfg  string
	}{
		{"缺少 config", ``},
		{"config 非法 JSON", `{`},
		{"缺少 cron", `{"timezone":"Asia/Shanghai"}`},
		{"cron 为空", `{"cron":""}`},
		{"cron 解析失败", `{"cron":"not a cron"}`},
		{"cron 非 5 段", `{"cron":"0 0 9 * * *"}`},
		{"cron 字段越界", `{"cron":"60 * * * *"}`},
		{"timezone 非法", `{"cron":"0 9 * * *","timezone":"Nope/Zone"}`},
		{"input 非 object（数组）", `{"cron":"0 9 * * *","input":[1,2]}`},
		{"input 非 object（标量）", `{"cron":"0 9 * * *","input":"str"}`},
	}
	for _, c := range cases {
		var raw json.RawMessage
		if c.cfg != "" {
			raw = json.RawMessage(c.cfg)
		}
		if _, err := parseScheduleTrigger(raw); err == nil {
			t.Fatalf("%s 应报错", c.name)
		}
	}
}

// —— 下一次触发：错过不补 + 时间区生效（纯计算，确定性时间点）——

func TestScheduleNextFire_错过不补与时间区(t *testing.T) {
	locSH, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	sched, err := compileSchedule(ScheduleTriggerConfig{Cron: "0 9 * * *", Timezone: "Asia/Shanghai"})
	if err != nil {
		t.Fatalf("compileSchedule: %v", err)
	}

	// 错过不补：今天 10:00 已过 9 点 → 下一次是明天 09:00（今天 9 点的触发点不补）。
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, locSH)
	next := sched.Next(now)
	if want := time.Date(2026, 11, 29, 9, 0, 0, 0, locSH); !next.Equal(want) {
		t.Fatalf("已过 9 点的下一次触发 = %v，期望 %v（错过不补）", next, want)
	}

	// 今天 8 点未到 → 今天 09:00。
	now = time.Date(2026, 11, 28, 8, 0, 0, 0, locSH)
	next = sched.Next(now)
	if want := time.Date(2026, 11, 28, 9, 0, 0, 0, locSH); !next.Equal(want) {
		t.Fatalf("未到 9 点的下一次触发 = %v，期望 %v", next, want)
	}

	// 时间区生效：Asia/Shanghai 的 09:00 = UTC 01:00。
	if h := next.In(time.UTC).Hour(); h != 1 || next.In(time.UTC).Minute() != 0 {
		t.Fatalf("Asia/Shanghai 09:00 应为 UTC 01:00，实际 UTC %02d:%02d", h, next.In(time.UTC).Minute())
	}
	// 对照组：同一 cron 配 UTC → 求值点为 UTC 09:00。
	schedUTC, err := compileSchedule(ScheduleTriggerConfig{Cron: "0 9 * * *", Timezone: "UTC"})
	if err != nil {
		t.Fatalf("compileSchedule UTC: %v", err)
	}
	nextUTC := schedUTC.Next(now) // now=2026-11-28 08:00+08:00 = 00:00 UTC
	if want := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC); !nextUTC.Equal(want) {
		t.Fatalf("UTC 时区下一次触发 = %v，期望 %v", nextUTC, want)
	}

	// 描述符可用（@every 短周期）：下一次触发严格在未来 ~1s 内。
	schedEvery, err := compileSchedule(ScheduleTriggerConfig{Cron: "@every 1s"})
	if err != nil {
		t.Fatalf("compileSchedule @every: %v", err)
	}
	nowE := time.Now()
	if d := schedEvery.Next(nowE).Sub(nowE); d <= 0 || d > 1100*time.Millisecond {
		t.Fatalf("@every 1s 下一次触发间隔 = %v，期望 (0s, 1.1s]", d)
	}
}

// —— Validate：schedule 触发器 config（API 层 400）——

func TestScheduleTriggerValidate(t *testing.T) {
	nodes := `"nodes": [{"id": "t1", "type": "transform", "with": {"expr": "1"}}], "edges": []`
	spec := func(trigger string) core.PipelineSpec {
		return mustSpec(t, fmt.Sprintf(`{"trigger": %s, %s}`, trigger, nodes))
	}

	// 合法。
	if err := Validate(spec(`{"type":"schedule","config":{"cron":"0 9 * * *","timezone":"Asia/Shanghai","input":{"seed":"x"}}}`)); err != nil {
		t.Fatalf("合法 schedule 触发器应通过: %v", err)
	}

	cases := []struct {
		name   string
		config string
		want   string
	}{
		{"cron 解析失败", `{"type":"schedule","config":{"cron":"nope"}}`, "cron"},
		{"cron 缺失", `{"type":"schedule","config":{}}`, "cron"},
		{"timezone 非法", `{"type":"schedule","config":{"cron":"0 9 * * *","timezone":"Nope/Zone"}}`, "timezone"},
		{"input 非 object", `{"type":"schedule","config":{"cron":"0 9 * * *","input":[1]}}`, "config"},
	}
	for _, c := range cases {
		err := Validate(spec(c.config))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s 应报错（含 %q），得到: %v", c.name, c.want, err)
		}
	}
}

// —— 到点触发：消息锚点 + 运行（直接驱动 fire handler，确定性断言）——

func TestScheduleFire_消息锚点与运行(t *testing.T) {
	st := memstore.New()
	m := NewTriggerManager(st, &fakeMQTT{}, slog.Default())
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	mustScheduleRoute(t, st, "r1", `{"cron":"@every 1s","input":{"seed":"x","n":1}}`)
	firedAt := time.Date(2026, 11, 28, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	m.onScheduleFire("r1", firedAt, map[string]any{"seed": "x", "n": float64(1)})

	// 消息锚点（同 MQTT 触发器：Enqueue(msg, nil) 建消息）。
	msgs := routeMsgs(t, st, "r1")
	if len(msgs) != 1 {
		t.Fatalf("应有 1 条消息锚点，实际 %d", len(msgs))
	}
	msg := msgs[0]
	if msg.Payload["seed"] != "x" || msg.Payload["n"] != float64(1) {
		t.Fatalf("锚点 payload 应为 config.input: %+v", msg.Payload)
	}
	if len(msg.Variables) != 1 || msg.Variables["schedule_fired_at"] != "2026-11-28T09:00:00+08:00" {
		t.Fatalf("锚点 variables 应仅含 schedule_fired_at: %+v", msg.Variables)
	}
	if msg.Status != core.MessageStatusQueued || msg.ID == "" || msg.RouteID != "r1" {
		t.Fatalf("锚点状态/ID/路由错误: %+v", msg)
	}

	// 运行锚定消息，payload=input、variables 含 schedule_fired_at，DSL 快照。
	runs := routeRuns(t, st, "r1")
	if len(runs) != 1 {
		t.Fatalf("应有 1 次运行，实际 %d", len(runs))
	}
	run := runs[0]
	if run.MessageID != msg.ID {
		t.Fatalf("运行应锚定消息: run.message=%s msg=%s", run.MessageID, msg.ID)
	}
	var input Input
	if err := json.Unmarshal(run.Input, &input); err != nil {
		t.Fatalf("运行输入解析: %v", err)
	}
	if input.Payload["seed"] != "x" || input.Variables["schedule_fired_at"] != "2026-11-28T09:00:00+08:00" {
		t.Fatalf("运行输入错误: %+v", input)
	}
	var spec core.PipelineSpec
	if err := json.Unmarshal(run.Spec, &spec); err != nil || spec.Trigger.Type != "schedule" {
		t.Fatalf("运行应快照 DSL: %v", err)
	}

	// 每到点 = 一次运行：再触发一次 → 2 条消息、2 次运行。
	m.onScheduleFire("r1", firedAt.Add(time.Minute), map[string]any{"seed": "x", "n": float64(1)})
	if n := len(routeMsgs(t, st, "r1")); n != 2 {
		t.Fatalf("每到点应各建一条消息锚点，实际 %d", n)
	}
	if n := len(routeRuns(t, st, "r1")); n != 2 {
		t.Fatalf("每到点应各启动一次运行，实际 %d", n)
	}

	// input 可空 = {}。
	mustScheduleRoute(t, st, "r2", `{"cron":"@every 1s"}`)
	m.onScheduleFire("r2", firedAt, nil)
	msgs2 := routeMsgs(t, st, "r2")
	if len(msgs2) != 1 || len(msgs2[0].Payload) != 0 {
		t.Fatalf("空 input 应为 {} payload: %+v", msgs2)
	}
}

// 禁用路由/坏定义：到点丢弃，不建消息不建运行。
func TestScheduleFire_禁用与坏定义丢弃(t *testing.T) {
	st := memstore.New()
	m := NewTriggerManager(st, &fakeMQTT{}, slog.Default())
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	// 禁用。
	mustScheduleRoute(t, st, "off", `{"cron":"@every 1s"}`)
	rt, err := st.GetRoute(context.Background(), "off")
	if err != nil {
		t.Fatalf("GetRoute: %v", err)
	}
	rt.Enabled = false
	rt.UpdatedAt = time.Now()
	if err := st.UpdateRoute(context.Background(), *rt); err != nil {
		t.Fatalf("UpdateRoute: %v", err)
	}
	m.onScheduleFire("off", time.Now(), nil)

	// 坏工作流定义。
	now := time.Now()
	if err := st.CreateRoute(context.Background(), store.RouteRecord{
		ID: "bad", Name: "bad", Enabled: true,
		Workflow:  json.RawMessage(`{"trigger":`),
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateRoute bad: %v", err)
	}
	m.onScheduleFire("bad", time.Now(), nil)

	if n := len(routeMsgs(t, st, "off")) + len(routeMsgs(t, st, "bad")); n != 0 {
		t.Fatalf("丢弃路径不应建消息锚点，实际 %d", n)
	}
	if n := len(routeRuns(t, st, "off")) + len(routeRuns(t, st, "bad")); n != 0 {
		t.Fatalf("丢弃路径不应启动运行，实际 %d", n)
	}
}

// panic 隔离：fire handler 内炸掉只记日志，不影响计时。
func TestScheduleFire_panic隔离(t *testing.T) {
	st := memstore.New()
	var buf bytes.Buffer
	m := NewTriggerManager(panicEnqueueStore{st}, &fakeMQTT{},
		slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	mustScheduleRoute(t, st, "r1", `{"cron":"@every 1s"}`)
	m.onScheduleFire("r1", time.Now(), nil) // panic 不得逃逸
	if !strings.Contains(buf.String(), "已隔离") {
		t.Fatalf("panic 应被隔离并记日志: %s", buf.String())
	}
	if schedCount(m) != 0 {
		t.Fatalf("panic 路径不应留下计时（未 Reconcile）")
	}
}

// —— 真调度：cron 到点触发（@every 1s 短周期实测）——

func TestScheduleTimer_到点触发(t *testing.T) {
	st := memstore.New()
	m := NewTriggerManager(st, &fakeMQTT{}, slog.Default())
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	mustScheduleRoute(t, st, "r1", `{"cron":"@every 1s","input":{"seed":"tick"}}`)
	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if schedCount(m) != 1 {
		t.Fatalf("应建立 1 条计时")
	}

	deadline := time.Now().Add(5 * time.Second)
	var run store.RunRecord
	for time.Now().Before(deadline) {
		if runs := routeRuns(t, st, "r1"); len(runs) > 0 {
			run = runs[0]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if run.ID == "" {
		t.Fatal("@every 1s 计时应在 5s 内触发一次运行")
	}

	// 输入映射 + variables。
	var input Input
	if err := json.Unmarshal(run.Input, &input); err != nil {
		t.Fatalf("运行输入解析: %v", err)
	}
	if input.Payload["seed"] != "tick" {
		t.Fatalf("payload 应为 config.input: %+v", input.Payload)
	}
	fired, err := time.Parse(time.RFC3339, input.Variables["schedule_fired_at"])
	if err != nil {
		t.Fatalf("schedule_fired_at 应为 RFC3339: %q (%v)", input.Variables["schedule_fired_at"], err)
	}
	if fired.After(time.Now().Add(time.Second)) {
		t.Fatalf("schedule_fired_at 不应在未来: %v", fired)
	}
	if run.MessageID == "" {
		t.Fatal("运行应锚定消息锚点")
	}
}

// —— Reconcile：计时建立/无变化不动/改配置先撤旧建新/多路由独立/删除撤销/Shutdown ——

func TestScheduleReconcile_建撤改与多路由(t *testing.T) {
	st := memstore.New()
	m := NewTriggerManager(st, &fakeMQTT{}, slog.Default())
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	ctx := context.Background()

	// 建立：r1 计时。
	mustScheduleRoute(t, st, "r1", `{"cron":"@every 1s","input":{"seed":"a"}}`)
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	t1 := schedOf(m, "r1")
	if t1 == nil || t1.stopped.Load() {
		t.Fatalf("应建立 r1 计时: %+v", t1)
	}

	// 无变化：不重建（同一计时器对象）。
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := schedOf(m, "r1"); got != t1 {
		t.Fatal("无变化不应重建计时")
	}

	// 改配置（input 变更）：先撤旧再建新。
	setScheduleRoute(t, st, "r1", `{"cron":"@every 1s","input":{"seed":"b"}}`)
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	t2 := schedOf(m, "r1")
	if t2 == nil || t2 == t1 || !t1.stopped.Load() || t2.stopped.Load() {
		t.Fatalf("改配置应先撤旧再建新: old.stopped=%v new=%+v", t1.stopped.Load(), t2)
	}

	// 多路由同 cron：各自独立计时、运行各跑各的。
	mustScheduleRoute(t, st, "r2", `{"cron":"@every 1s","input":{"seed":"c"}}`)
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	t3 := schedOf(m, "r2")
	if t3 == nil || t3 == t2 || t3.stopped.Load() || t2.stopped.Load() {
		t.Fatalf("同 cron 多路由应各自独立计时: %+v %+v", t2, t3)
	}
	// 两条路由在 ~2s 内各自触发（各跑各的，payload 各自独立）。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(routeRuns(t, st, "r1")) > 0 && len(routeRuns(t, st, "r2")) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	runs1, runs2 := routeRuns(t, st, "r1"), routeRuns(t, st, "r2")
	if len(runs1) == 0 || len(runs2) == 0 {
		t.Fatalf("两条路由应各自触发: r1=%d r2=%d", len(runs1), len(runs2))
	}
	var in1, in2 Input
	_ = json.Unmarshal(runs1[0].Input, &in1)
	_ = json.Unmarshal(runs2[0].Input, &in2)
	if in1.Payload["seed"] != "b" || in2.Payload["seed"] != "c" {
		t.Fatalf("多路由运行各跑各的（payload 独立）: r1=%+v r2=%+v", in1.Payload, in2.Payload)
	}

	// 改 cron：同样先撤旧建新。
	setScheduleRoute(t, st, "r1", `{"cron":"@every 5s","input":{"seed":"b"}}`)
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	t4 := schedOf(m, "r1")
	if t4 == nil || t4 == t2 || !t2.stopped.Load() {
		t.Fatalf("改 cron 应先撤旧再建新: %+v", t4)
	}

	// 删除路由：计时撤销。
	if err := st.DeleteRoute(ctx, "r2"); err != nil {
		t.Fatalf("DeleteRoute: %v", err)
	}
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := schedOf(m, "r2"); got != nil || !t3.stopped.Load() {
		t.Fatalf("删除路由应撤销计时: got=%+v stopped=%v", got, t3.stopped.Load())
	}
	if schedCount(m) != 1 {
		t.Fatalf("应仅剩 r1 计时")
	}

	// Shutdown：全部停止，幂等。
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if schedCount(m) != 0 || !t4.stopped.Load() {
		t.Fatalf("Shutdown 应停止全部计时")
	}
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown 幂等: %v", err)
	}
}

// 配置非法（cron/timezone/input）→ Reconcile 聚合错误并记日志，不影响其他路由。
func TestScheduleReconcile_非法配置不影响其他路由(t *testing.T) {
	st := memstore.New()
	var buf bytes.Buffer
	m := NewTriggerManager(st, &fakeMQTT{}, slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	mustScheduleRoute(t, st, "bad", `{"cron":"nope"}`)
	mustScheduleRoute(t, st, "good", `{"cron":"@every 1s"}`)
	err := m.Reconcile(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cron") {
		t.Fatalf("非法 cron 应聚合进错误: %v", err)
	}
	if schedCount(m) != 1 || schedOf(m, "good") == nil {
		t.Fatalf("仅 good 路由应建立计时")
	}
	if !strings.Contains(buf.String(), "schedule 触发器配置非法") {
		t.Fatalf("配置非法应记日志: %s", buf.String())
	}
}

// 错过不补（断言下一次触发）：计时只排未来触发点，停机/重启期间错过的不补跑。
func TestSchedule_错过不补零补跑(t *testing.T) {
	st := memstore.New()
	m := NewTriggerManager(st, &fakeMQTT{}, slog.Default())
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	// 每天 09:00 的 cron：无论现在几点，下一次触发严格在未来（= sched.Next(now)），
	// 历史触发点一个都不补——建立计时后短窗口内必须零触发。
	cfg := ScheduleTriggerConfig{Cron: "0 9 * * *", Timezone: "Asia/Shanghai"}
	sched, err := compileSchedule(cfg)
	if err != nil {
		t.Fatalf("compileSchedule: %v", err)
	}
	if next := sched.Next(time.Now()); !next.After(time.Now()) {
		t.Fatalf("下一次触发必须严格在未来（错过不补）: %v", next)
	}

	mustScheduleRoute(t, st, "r1", `{"cron":"0 9 * * *","timezone":"Asia/Shanghai"}`)
	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(routeRuns(t, st, "r1")); n != 0 {
		t.Fatalf("过去触发点不应补跑，实际触发 %d 次", n)
	}
}

// —— wait-until：at 未来 → 挂起 → 到期续跑 ——

func TestWaitUntil_at未来挂起与续跑(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	at := time.Now().Add(300 * time.Millisecond)
	atStr := at.Format(time.RFC3339Nano)
	wantUntil := at.Format(time.RFC3339Nano)
	spec := mustSpec(t, fmt.Sprintf(`{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "w1", "type": "wait-until", "with": {"at": %q}},
	    {"id": "t1", "type": "transform", "with": {"expr": "'done'"}}
	  ],
	  "edges": [{"from": "w1", "to": "t1"}]
	}`, atStr))
	run := mustStart(t, st, "msg-1", spec, Input{})

	// 挂起：run waiting + WakeAt，节点 waiting，后继不提前执行。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got := fetchRun(t, st, run.ID)
	if got.Status != core.RunStatusWaiting {
		t.Fatalf("run 状态 = %s，期望 waiting", got.Status)
	}
	if got.WakeAt == nil {
		t.Fatal("run.WakeAt 应已设置")
	}
	assertNodeStatus(t, st, run.ID, "w1", core.NodeStatusWaiting)
	assertNodeStatus(t, st, run.ID, "t1", core.NodeStatusPending)
	// 挂起记录带断点续跑锚点（until/wake_at_ms）。
	wm := outputMap(t, nodeRec(t, st, run.ID, "w1"))
	if wm["until"] != wantUntil {
		t.Fatalf("挂起记录 until = %v，期望 %q", wm["until"], wantUntil)
	}
	if wm["wake_at_ms"] != float64(at.UnixMilli()) {
		t.Fatalf("挂起记录 wake_at_ms = %v，期望 %d", wm["wake_at_ms"], at.UnixMilli())
	}

	// 未到点：ClaimRuns 不认领。
	claimed, err := st.ClaimRuns(context.Background(), "owner-x", time.Now(), time.Minute, 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("未到期不应被认领: %v %v", claimed, err)
	}

	// 到期续跑：输出契约 {waited:true, until:<RFC3339>}。
	woken := waitClaimed(t, st, run.ID)
	if err := r.Execute(context.Background(), woken); err != nil {
		t.Fatalf("续跑 Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s，期望 succeeded", got)
	}
	assertNodeStatus(t, st, run.ID, "w1", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "t1", core.NodeStatusSucceeded)
	out := outputMap(t, nodeRec(t, st, run.ID, "w1"))
	if len(out) != 2 || out["waited"] != true || out["until"] != wantUntil {
		t.Fatalf("等到输出应为 {waited:true, until:%q}，实际 %+v", wantUntil, out)
	}
}

// —— wait-until：at 过去 → 立即通过 {waited:false} ——

func TestWaitUntil_at过去立即通过(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	atStr := time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	spec := mustSpec(t, fmt.Sprintf(`{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "w1", "type": "wait-until", "with": {"at": %q}}],
	  "edges": []
	}`, atStr))
	run := mustStart(t, st, "msg-1", spec, Input{})

	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s，期望 succeeded（过去时刻立即通过）", got)
	}
	out := outputMap(t, nodeRec(t, st, run.ID, "w1"))
	if len(out) != 1 || out["waited"] != false {
		t.Fatalf("过去时刻输出应恰为 {waited:false}，实际 %+v", out)
	}
}

// —— wait-until：daily 计算（今天未过/已过/跨月/时区）+ daily 挂起锚点 ——

func TestWaitUntil_daily计算(t *testing.T) {
	locSH, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	cases := []struct {
		name  string
		now   time.Time
		daily string
		loc   *time.Location
		want  time.Time
	}{
		{"今天未过", time.Date(2026, 11, 28, 8, 0, 0, 0, locSH), "09:00", locSH,
			time.Date(2026, 11, 28, 9, 0, 0, 0, locSH)},
		{"已过今天则明天", time.Date(2026, 11, 28, 10, 0, 0, 0, locSH), "09:00", locSH,
			time.Date(2026, 11, 29, 9, 0, 0, 0, locSH)},
		{"恰好等于视为已过", time.Date(2026, 11, 28, 9, 0, 0, 0, locSH), "09:00", locSH,
			time.Date(2026, 11, 29, 9, 0, 0, 0, locSH)},
		{"跨月", time.Date(2026, 12, 31, 23, 0, 0, 0, locSH), "01:00", locSH,
			time.Date(2027, 1, 1, 1, 0, 0, 0, locSH)},
		{"时区生效", time.Date(2026, 11, 28, 23, 30, 0, 0, locSH), "09:00", time.UTC,
			time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		got := nextDailyAt(c.now, c.daily, c.loc)
		if !got.Equal(c.want) {
			t.Fatalf("%s: nextDailyAt(%v, %q) = %v，期望 %v", c.name, c.now, c.daily, got, c.want)
		}
	}

	// daily 节点运行期：挂起锚点指向下一个该时刻（等待计入 deadline，
	// 长等待需放大 limits.deadline）。
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "w1", "type": "wait-until", "with": {"daily": "09:00", "timezone": "Asia/Shanghai"}}],
	  "edges": [],
	  "limits": {"deadline": "48h"}
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("run 状态 = %s，期望 waiting（daily 未到点）", got)
	}
	wm := outputMap(t, nodeRec(t, st, run.ID, "w1"))
	untilStr, _ := wm["until"].(string)
	until, perr := time.Parse(time.RFC3339Nano, untilStr)
	if perr != nil {
		t.Fatalf("until 应为 RFC3339: %q (%v)", untilStr, perr)
	}
	sh, _ := time.LoadLocation("Asia/Shanghai")
	loc := until.In(sh)
	if loc.Hour() != 9 || loc.Minute() != 0 {
		t.Fatalf("daily 09:00 的目标时刻应为上海 09:00，实际 %v", loc)
	}
	if !until.After(time.Now()) || until.After(time.Now().Add(25*time.Hour)) {
		t.Fatalf("目标时刻应是下一个 09:00（未来 24h 内）: %v", until)
	}
	if wm["wake_at_ms"] != float64(until.UnixMilli()) {
		t.Fatalf("wake_at_ms 应与 until 同一时刻: %+v", wm)
	}
}

// —— wait-until：断点续跑跨挂起（多次挂起、新 Runner 接续）——

func TestWaitUntil_断点续跑跨挂起(t *testing.T) {
	st, reg, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	at1 := time.Now().Add(250 * time.Millisecond).Format(time.RFC3339Nano)
	at2 := time.Now().Add(700 * time.Millisecond).Format(time.RFC3339Nano)
	spec := mustSpec(t, fmt.Sprintf(`{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "w1", "type": "wait-until", "with": {"at": %q}},
	    {"id": "t1", "type": "transform", "with": {"expr": "'mid'"}},
	    {"id": "w2", "type": "wait-until", "with": {"at": %q}}
	  ],
	  "edges": [{"from": "w1", "to": "t1"}, {"from": "t1", "to": "w2"}]
	}`, at1, at2))
	run := mustStart(t, st, "msg-1", spec, Input{})

	// 阶段一：w1 挂起。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("阶段一后 run 应 waiting: %s", got)
	}

	// 阶段二：新 Runner（模拟重启）跨挂起接续：w1 完成 → t1 → w2 挂起。
	woken := waitClaimed(t, st, run.ID)
	r2 := NewRunner(st, reg, nil, nil)
	if err := r2.Execute(context.Background(), woken); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("阶段二后 run 应 waiting: %s", got)
	}
	assertNodeStatus(t, st, run.ID, "w1", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "t1", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "w2", core.NodeStatusWaiting)

	// 阶段三：再换一个 Runner 收尾。
	woken = waitClaimed(t, st, run.ID)
	r3 := NewRunner(st, reg, nil, nil)
	if err := r3.Execute(context.Background(), woken); err != nil {
		t.Fatalf("阶段三: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	for _, id := range []string{"w1", "w2"} {
		out := outputMap(t, nodeRec(t, st, run.ID, id))
		if len(out) != 2 || out["waited"] != true || out["until"] == "" {
			t.Fatalf("节点 %s 输出应为 {waited:true, until:…}，实际 %+v", id, out)
		}
	}
	// 跨挂起不重跑：t1 恰好一次。
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	n := 0
	for _, nr := range recs {
		if nr.NodeID == "t1" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("t1 记录数 = %d，期望 1（断点续跑不重跑）", n)
	}
}

// —— wait-until：与 loop / break 兼容 ——

func TestWaitUntil_loop与break兼容(t *testing.T) {
	t.Run("loop体内等待按迭代挂起续跑", func(t *testing.T) {
		st, _, r := newTestEnv(t)
		mustMessage(t, st, "msg-1")
		atStr := time.Now().Add(150 * time.Millisecond).Format(time.RFC3339Nano)
		spec := mustSpec(t, fmt.Sprintf(`{
		  "trigger": {"type": "api"},
		  "nodes": [
		    {"id": "l1", "type": "loop", "with": {"count": 2, "body": ["w", "t"]}},
		    {"id": "w", "type": "wait-until", "with": {"at": %q}},
		    {"id": "t", "type": "transform", "with": {"expr": "1"}}
		  ],
		  "edges": [
		    {"from": "l1", "to": "w", "when": "body"},
		    {"from": "w", "to": "t", "when": "body"},
		    {"from": "t", "to": "l1", "when": "body"}
		  ]
		}`, atStr))
		run := mustStart(t, st, "msg-1", spec, Input{})

		// 迭代 0：w 挂起 → run waiting（loop 置 waiting，锚点不变）。
		if err := r.Execute(context.Background(), run); err != nil {
			t.Fatalf("阶段一: %v", err)
		}
		if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
			t.Fatalf("阶段一后 run 应 waiting: %s", got)
		}

		// 到期续跑：迭代 0 完成（waited:true）→ 迭代 1（at 已过 → 立即通过 waited:false）。
		woken := waitClaimed(t, st, run.ID)
		r2 := NewRunner(st, nil, nil, nil)
		if err := r2.Execute(context.Background(), woken); err != nil {
			t.Fatalf("阶段二: %v", err)
		}
		if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
			t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
		}
		w0 := outputMap(t, bodyRec(t, st, run.ID, "w", 0))
		if w0["waited"] != true {
			t.Fatalf("w@0 输出 = %+v，期望 waited:true（等到）", w0)
		}
		w1 := outputMap(t, bodyRec(t, st, run.ID, "w", 1))
		if w1["waited"] != false {
			t.Fatalf("w@1 输出 = %+v，期望 waited:false（绝对时刻已过，立即通过）", w1)
		}
		recs, _ := st.ListNodeRuns(context.Background(), run.ID)
		for _, iter := range []int{0, 1} {
			found := false
			for _, nr := range recs {
				if nr.NodeID == "t" && nr.Iteration == iter && nr.Status == core.NodeStatusSucceeded {
					found = true
				}
			}
			if !found {
				t.Fatalf("t@%d 应成功", iter)
			}
		}
	})

	t.Run("等待后break兼容", func(t *testing.T) {
		st, _, r := newTestEnv(t)
		mustMessage(t, st, "msg-1")
		atStr := time.Now().Add(120 * time.Millisecond).Format(time.RFC3339Nano)
		spec := mustSpec(t, fmt.Sprintf(`{
		  "trigger": {"type": "api"},
		  "nodes": [
		    {"id": "l1", "type": "loop", "with": {"count": 5, "body": ["w", "br"]}},
		    {"id": "w", "type": "wait-until", "with": {"at": %q}},
		    {"id": "br", "type": "break"}
		  ],
		  "edges": [
		    {"from": "l1", "to": "w", "when": "body"},
		    {"from": "w", "to": "br", "when": "body"},
		    {"from": "br", "to": "l1", "when": "body"}
		  ]
		}`, atStr))
		run := mustStart(t, st, "msg-1", spec, Input{})

		if err := r.Execute(context.Background(), run); err != nil {
			t.Fatalf("阶段一: %v", err)
		}
		if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
			t.Fatalf("阶段一后 run 应 waiting: %s", got)
		}
		woken := waitClaimed(t, st, run.ID)
		r2 := NewRunner(st, nil, nil, nil)
		if err := r2.Execute(context.Background(), woken); err != nil {
			t.Fatalf("阶段二: %v", err)
		}
		got := fetchRun(t, st, run.ID)
		if got.Status != core.RunStatusSucceeded {
			t.Fatalf("run 状态 = %s（%s）", got.Status, got.Error)
		}
		w0 := outputMap(t, bodyRec(t, st, run.ID, "w", 0))
		if w0["waited"] != true {
			t.Fatalf("w@0 输出 = %+v，期望 waited:true", w0)
		}
		br0 := outputMap(t, bodyRec(t, st, run.ID, "br", 0))
		if br0["break"] != true {
			t.Fatalf("br@0 输出 = %+v，期望 break:true", br0)
		}
		// break 跳出：只跑 1 轮。
		recs, _ := st.ListNodeRuns(context.Background(), run.ID)
		for _, nr := range recs {
			if nr.NodeID == "br" && nr.Iteration > 0 {
				t.Fatalf("break 后不应有第 %d 轮记录", nr.Iteration)
			}
		}
	})
}

// —— wait-until：DryRun 虚拟立即成功 ——

func TestWaitUntil_dryRun虚拟立即成功(t *testing.T) {
	st, reg, _ := newTestEnv(t)
	atStr := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
	spec := mustSpec(t, fmt.Sprintf(`{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "w1", "type": "wait-until", "with": {"at": %q}}],
	  "edges": []
	}`, atStr))
	p, err := DryRun(context.Background(), st, reg, spec, Input{})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	if len(p.Nodes) != 1 || p.Nodes[0].Status != core.NodeStatusSucceeded {
		t.Fatalf("dry 模式 wait-until 应虚拟立即成功: %+v", p.Nodes)
	}
}

// —— wait-until：时刻解析（at 两种格式 / expr 结果转换）——

func TestParseWaitAt与exprToTime(t *testing.T) {
	locSH, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}

	// 人性化格式：按 timezone 解析（主格式）。
	got, err := parseWaitAt("2026-12-01 09:00:00", locSH)
	if err != nil {
		t.Fatalf("人性化格式解析: %v", err)
	}
	if want := time.Date(2026, 12, 1, 9, 0, 0, 0, locSH); !got.Equal(want) || fmtRFC3339(got) != "2026-12-01T09:00:00+08:00" {
		t.Fatalf("人性化格式 = %v（%s），期望 %v", got, fmtRFC3339(got), want)
	}
	// T 分隔无偏移同理。
	if got, err = parseWaitAt("2026-12-01T09:00:00", locSH); err != nil || got.Hour() != 9 {
		t.Fatalf("T 分隔无偏移解析: %v %v", got, err)
	}

	// RFC3339：带偏移则偏移优先于 timezone。
	got, err = parseWaitAt("2026-12-01T09:00:00+08:00", time.UTC)
	if err != nil {
		t.Fatalf("RFC3339 解析: %v", err)
	}
	if want := time.Date(2026, 12, 1, 9, 0, 0, 0, time.FixedZone("CST", 8*3600)); !got.Equal(want) {
		t.Fatalf("RFC3339 偏移应优先于 timezone: %v，期望 %v", got, want)
	}

	// 非法字面量。
	for _, s := range []string{"tomorrow", "2026-12-01", "", "09:00"} {
		if _, err := parseWaitAt(s, locSH); err == nil {
			t.Fatalf("非法时刻 %q 应报错", s)
		}
	}

	// expr 结果转换：数字 = unix 秒（小数截断）。
	if got, err := exprToTime(float64(1764000000.9), locSH); err != nil ||
		got.Unix() != 1764000000 {
		t.Fatalf("unix 秒截断: %v %v", got, err)
	}
	if got, err := exprToTime("2026-12-01 09:00:00", locSH); err != nil || got.Hour() != 9 {
		t.Fatalf("字符串结果: %v %v", got, err)
	}
	for _, v := range []any{true, nil, map[string]any{}, []any{1}} {
		if _, err := exprToTime(v, locSH); err == nil {
			t.Fatalf("expr 结果 %v 应报错", v)
		}
	}
}

// —— wait-until：at 人性化格式 + timezone（挂起/续跑实测）——

func TestWaitUntil_at人性化格式与timezone(t *testing.T) {
	locSH, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	// 必须按 timezone 生成字面量：宿主时区为 UTC 时，用本地时间格式化会被按 +08:00 解析成过去时刻。
	atStr := time.Now().In(locSH).Add(3 * time.Second).Format("2006-01-02 15:04:05")
	atParsed, perr := parseWaitAt(atStr, locSH)
	if perr != nil {
		t.Fatalf("parseWaitAt: %v", perr)
	}
	wantUntil := fmtRFC3339(atParsed)
	spec := mustSpec(t, fmt.Sprintf(`{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "w1", "type": "wait-until", "with": {"at": %q, "timezone": "Asia/Shanghai"}}
	  ],
	  "edges": []
	}`, atStr))
	run := mustStart(t, st, "msg-1", spec, Input{})

	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("run 状态 = %s，期望 waiting", got)
	}
	wm := outputMap(t, nodeRec(t, st, run.ID, "w1"))
	if wm["until"] != wantUntil {
		t.Fatalf("until = %v，期望 %q", wm["until"], wantUntil)
	}
	if s, _ := wm["until"].(string); !strings.HasSuffix(s, "+08:00") {
		t.Fatalf("timezone 应决定无偏移 at 的解析时区（+08:00）: %q", s)
	}

	woken := waitClaimed(t, st, run.ID)
	if err := r.Execute(context.Background(), woken); err != nil {
		t.Fatalf("续跑 Execute: %v", err)
	}
	out := outputMap(t, nodeRec(t, st, run.ID, "w1"))
	if len(out) != 2 || out["waited"] != true || out["until"] != wantUntil {
		t.Fatalf("等到输出应为 {waited:true, until:%q}，实际 %+v", wantUntil, out)
	}
}

// —— wait-until：expr 模式（表达式求值为时刻）——

func TestWaitUntil_expr模式(t *testing.T) {
	locSH, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}

	t.Run("字符串结果按at格式解析_过去立即通过", func(t *testing.T) {
		st, _, r := newTestEnv(t)
		mustMessage(t, st, "msg-1")
		spec := mustSpec(t, `{
		  "trigger": {"type": "api"},
		  "nodes": [{"id": "w1", "type": "wait-until", "with": {"expr": "payload.deadline", "timezone": "Asia/Shanghai"}}],
		  "edges": []
		}`)
		run := mustStart(t, st, "msg-1", spec, Input{Payload: map[string]any{
			"deadline": time.Now().In(locSH).Add(-time.Hour).Format("2006-01-02 15:04:05"),
		}})
		if err := r.Execute(context.Background(), run); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
			t.Fatalf("run 状态 = %s，期望 succeeded", got)
		}
		out := outputMap(t, nodeRec(t, st, run.ID, "w1"))
		if len(out) != 1 || out["waited"] != false {
			t.Fatalf("过去时刻输出应恰为 {waited:false}，实际 %+v", out)
		}
	})

	t.Run("数字结果按unix秒_挂起续跑", func(t *testing.T) {
		st, _, r := newTestEnv(t)
		mustMessage(t, st, "msg-1")
		future := time.Now().Add(2 * time.Second).Truncate(time.Second).Unix()
		wantUntil := fmtRFC3339(time.Unix(future, 0).In(locSH))
		spec := mustSpec(t, `{
		  "trigger": {"type": "api"},
		  "nodes": [{"id": "w1", "type": "wait-until", "with": {"expr": "payload.deadline", "timezone": "Asia/Shanghai"}}],
		  "edges": []
		}`)
		run := mustStart(t, st, "msg-1", spec, Input{Payload: map[string]any{
			"deadline": float64(future),
		}})

		if err := r.Execute(context.Background(), run); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
			t.Fatalf("run 状态 = %s，期望 waiting", got)
		}
		wm := outputMap(t, nodeRec(t, st, run.ID, "w1"))
		if wm["until"] != wantUntil {
			t.Fatalf("until = %v，期望 %q（unix 秒 + timezone 渲染）", wm["until"], wantUntil)
		}

		woken := waitClaimed(t, st, run.ID)
		if err := r.Execute(context.Background(), woken); err != nil {
			t.Fatalf("续跑 Execute: %v", err)
		}
		out := outputMap(t, nodeRec(t, st, run.ID, "w1"))
		if len(out) != 2 || out["waited"] != true || out["until"] != wantUntil {
			t.Fatalf("等到输出 = %+v，期望 {waited:true, until:%q}", out, wantUntil)
		}
	})

	t.Run("env同表达式环境_params", func(t *testing.T) {
		st, _, r := newTestEnv(t)
		mustMessage(t, st, "msg-1")
		spec := mustSpec(t, `{
		  "trigger": {"type": "api"},
		  "params": [{"name": "run_at", "type": "string"}],
		  "nodes": [{"id": "w1", "type": "wait-until", "with": {"expr": "params.run_at"}}],
		  "edges": []
		}`)
		run := mustStart(t, st, "msg-1", spec, Input{Params: map[string]any{
			"run_at": time.Now().Add(-time.Minute).Format("2006-01-02 15:04:05"),
		}})
		if err := r.Execute(context.Background(), run); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
			t.Fatalf("run 状态 = %s，期望 succeeded", got)
		}
		out := outputMap(t, nodeRec(t, st, run.ID, "w1"))
		if out["waited"] != false {
			t.Fatalf("params.run_at 过去时刻应立即通过: %+v", out)
		}
	})

	// 解析失败/类型错误/求值失败 → 节点失败（不是挂起）。
	failCases := []struct {
		name string
		with string
		val  any
	}{
		{"字符串无法解析", `{"expr": "payload.deadline"}`, "not-a-time"},
		{"结果类型错误", `{"expr": "payload.deadline"}`, true},
		{"求值失败", `{"expr": "payload.missing.deep"}`, "x"},
	}
	for _, c := range failCases {
		t.Run("失败语义_"+c.name, func(t *testing.T) {
			st, _, r := newTestEnv(t)
			mustMessage(t, st, "msg-1")
			spec := mustSpec(t, fmt.Sprintf(`{
			  "trigger": {"type": "api"},
			  "nodes": [{"id": "w1", "type": "wait-until", "with": %s}],
			  "edges": []
			}`, c.with))
			run := mustStart(t, st, "msg-1", spec, Input{Payload: map[string]any{"deadline": c.val}})
			if err := r.Execute(context.Background(), run); err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusFailed {
				t.Fatalf("run 状态 = %s，期望 failed（解析失败=节点失败）", got)
			}
			assertNodeStatus(t, st, run.ID, "w1", core.NodeStatusFailed)
		})
	}
}

// —— Validate：wait-until 节点（API 层 400）——

func TestWaitUntilValidate(t *testing.T) {
	specWith := func(with string) core.PipelineSpec {
		return mustSpec(t, fmt.Sprintf(`{
		  "trigger": {"type": "api"},
		  "nodes": [{"id": "w1", "type": "wait-until", "with": %s}],
		  "edges": []
		}`, with))
	}

	// 合法：at 两种格式各一例 + expr 一例（+timezone 组合）。
	for _, with := range []string{
		`{"at": "2026-12-01 09:00:00"}`,
		`{"at": "2026-12-01 09:00:00", "timezone": "Asia/Shanghai"}`,
		`{"at": "2026-12-01T09:00:00+08:00"}`,
		`{"daily": "09:00"}`,
		`{"daily": "23:59", "timezone": "Asia/Shanghai"}`,
		`{"expr": "payload.deadline"}`,
		`{"expr": "params.run_at", "timezone": "Asia/Shanghai"}`,
	} {
		if err := Validate(specWith(with)); err != nil {
			t.Fatalf("合法 wait-until 应通过（%s）: %v", with, err)
		}
	}

	cases := []struct {
		name string
		with string
		want string
	}{
		{"at 非法", `{"at": "tomorrow"}`, "无法解析"},
		{"at 缺时间部分", `{"at": "2026-12-01"}`, "无法解析"},
		{"daily 非 HH:MM（缺前导零）", `{"daily": "9:00"}`, "HH:MM"},
		{"daily 非 HH:MM（分钟越界）", `{"daily": "09:60"}`, "HH:MM"},
		{"daily 非 HH:MM（小时越界）", `{"daily": "25:00"}`, "HH:MM"},
		{"三者并存", `{"at": "2026-12-01 09:00:00", "daily": "09:00", "expr": "payload.x"}`, "三选一"},
		{"at 与 daily 并存", `{"at": "2026-12-01 09:00:00", "daily": "09:00"}`, "三选一"},
		{"at 与 expr 并存", `{"at": "2026-12-01 09:00:00", "expr": "payload.x"}`, "三选一"},
		{"daily 与 expr 并存", `{"daily": "09:00", "expr": "payload.x"}`, "三选一"},
		{"三者皆缺", `{}`, "缺少"},
		{"expr 编译失败", `{"expr": "payload."}`, "编译失败"},
		{"timezone 非法（daily）", `{"daily": "09:00", "timezone": "Nope/Zone"}`, "timezone"},
		{"timezone 非法（at）", `{"at": "2026-12-01 09:00:00", "timezone": "Nope/Zone"}`, "timezone"},
	}
	for _, c := range cases {
		err := Validate(specWith(c.with))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s 应报错（含 %q），得到: %v", c.name, c.want, err)
		}
	}
}
