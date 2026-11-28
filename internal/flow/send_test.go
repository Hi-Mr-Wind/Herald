package flow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// ⑥ send await 成功（造 outbox 行后手动 Complete）与失败（Fail 到 dead）走 error-handler 兜底。
func TestSend_await成功(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "send", "with": {"channel": "ch1", "await": true}},
	    {"id": "t1", "type": "transform", "with": {"expr": "nodes.s1.external_id"}}
	  ],
	  "edges": [{"from": "s1", "to": "t1"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})

	// 阶段一：send-await 挂起，outbox 行已展开。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	got := fetchRun(t, st, run.ID)
	if got.Status != core.RunStatusWaiting {
		t.Fatalf("run 应 waiting: %s", got.Status)
	}
	assertNodeStatus(t, st, run.ID, "s1", core.NodeStatusWaiting)
	assertNodeStatus(t, st, run.ID, "t1", core.NodeStatusPending)

	outs := deliveries(t, st, "msg-1")
	if len(outs) != 1 {
		t.Fatalf("应展开 1 条投递: %d", len(outs))
	}
	ob := outs[0]
	if ob.ChannelID != "ch1" || ob.ProviderID != "test-provider" || ob.PluginVersion != "1.2.3" {
		t.Fatalf("投递行字段错误: %+v", ob)
	}
	if ob.MessageID != "msg-1" || ob.Status != core.OutboxStatusPending || ob.Seq != 0 {
		t.Fatalf("投递行锚点/状态错误: %+v", ob)
	}
	if ob.MaxAttempts != 5 {
		t.Fatalf("MaxAttempts = %d，期望默认 5", ob.MaxAttempts)
	}
	if !strings.Contains(string(ob.ConfigSnapshot), "example.invalid") {
		t.Fatalf("ConfigSnapshot 应为渠道配置快照: %s", ob.ConfigSnapshot)
	}
	// 等待节点记录携带 delivery_id 便于续跑。
	s1out := outputMap(t, nodeRec(t, st, run.ID, "s1"))
	if s1out["delivery_id"] != ob.ID {
		t.Fatalf("s1.output.delivery_id = %v，期望 %s", s1out["delivery_id"], ob.ID)
	}

	// 模拟 worker 完成投递 → 续跑。
	if err := st.Complete(context.Background(), ob.ID, "ext-9", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.Execute(context.Background(), fetchRun(t, st, run.ID)); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s", got)
	}
	assertNodeStatus(t, st, run.ID, "s1", core.NodeStatusSucceeded)
	s1out = outputMap(t, nodeRec(t, st, run.ID, "s1"))
	if s1out["delivery_id"] != ob.ID || s1out["external_id"] != "ext-9" {
		t.Fatalf("s1 输出 = %v", s1out)
	}
	// 后继可引用投递结果。
	if v := outputAny(t, nodeRec(t, st, run.ID, "t1")); v != "ext-9" {
		t.Fatalf("t1 输出 = %v，期望 ext-9", v)
	}
}

// await 失败（Fail 到 dead）→ 节点失败走 error 边 → error-handler 兜底 → run succeeded。
func TestSend_await失败走errorHandler(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "send", "with": {"channel": "ch1", "await": true}},
	    {"id": "eh", "type": "error-handler"},
	    {"id": "fb", "type": "transform", "with": {"expr": "'fallback'"}}
	  ],
	  "edges": [
	    {"from": "s1", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "fb"}
	  ]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})

	// 阶段一：挂起。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	outs := deliveries(t, st, "msg-1")
	if len(outs) != 1 {
		t.Fatalf("应 1 条投递: %d", len(outs))
	}

	// 投递死信 → 续跑：s1 失败，error 分支兜底。
	if err := st.Fail(context.Background(), outs[0].ID, store.FailRecord{
		LastError: "boom",
		Retry:     false,
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.Execute(context.Background(), fetchRun(t, st, run.ID)); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	// error 边吸收失败 → run succeeded。
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		rec := fetchRun(t, st, run.ID)
		t.Fatalf("run 状态 = %s（error=%s），error 分支应兜底", rec.Status, rec.Error)
	}
	assertNodeStatus(t, st, run.ID, "s1", core.NodeStatusFailed)
	assertNodeStatus(t, st, run.ID, "eh", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "fb", core.NodeStatusSucceeded)

	eh := outputMap(t, nodeRec(t, st, run.ID, "eh"))
	if eh["failed_node"] != "s1" {
		t.Fatalf("eh.failed_node = %v，期望 s1", eh["failed_node"])
	}
	if s, _ := eh["error"].(string); !strings.Contains(s, "死信") || !strings.Contains(s, "boom") {
		t.Fatalf("eh.error = %v", eh["error"])
	}
	if v := outputAny(t, nodeRec(t, st, run.ID, "fb")); v != "fallback" {
		t.Fatalf("fb 输出 = %v", v)
	}
}

// await=false（缺省）：立即成功 output={delivery_id}，不进入等待。
func TestSend_不等待立即成功(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "s1", "type": "send", "with": {"channel": "ch1"}}],
	  "edges": []
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s", got)
	}
	assertNodeStatus(t, st, run.ID, "s1", core.NodeStatusSucceeded)
	outs := deliveries(t, st, "msg-1")
	if len(outs) != 1 {
		t.Fatalf("应 1 条投递: %d", len(outs))
	}
	out := outputMap(t, nodeRec(t, st, run.ID, "s1"))
	if out["delivery_id"] != outs[0].ID {
		t.Fatalf("s1 输出 = %v", out)
	}
	if _, ok := out["external_id"]; ok {
		t.Fatalf("不等待模式不应有 external_id: %v", out)
	}
}

// 渠道不存在 → 节点失败（error 边兜底 / 无 error 边则 run failed）。
func TestSend_渠道不存在(t *testing.T) {
	// 无 error 边 → run failed，错误带节点 ID。
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "s1", "type": "send", "with": {"channel": "nope"}}],
	  "edges": []
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got := fetchRun(t, st, run.ID)
	if got.Status != core.RunStatusFailed {
		t.Fatalf("run 状态 = %s，期望 failed", got.Status)
	}
	if !strings.Contains(got.Error, "s1") || !strings.Contains(got.Error, "不存在") {
		t.Fatalf("run.Error = %s", got.Error)
	}

	// 插件未注册 → 节点失败。
	st2, _, r2 := newTestEnv(t)
	mustMessage(t, st2, "msg-1")
	mustChannel(t, st2, "ch2", "no-such-provider")
	spec2 := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "s1", "type": "send", "with": {"channel": "ch2"}}],
	  "edges": []
	}`)
	run2 := mustStart(t, st2, "msg-1", spec2, Input{})
	if err := r2.Execute(context.Background(), run2); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got2 := fetchRun(t, st2, run2.ID)
	if got2.Status != core.RunStatusFailed || !strings.Contains(got2.Error, "未注册") {
		t.Fatalf("run = %s / %s", got2.Status, got2.Error)
	}
}

// MaxAttempts 可配置。
func TestSend_MaxAttempts(t *testing.T) {
	st, reg, _ := newTestEnv(t)
	r := NewRunner(st, reg, nil, nil)
	r.MaxAttempts = 9
	mustMessage(t, st, "msg-1")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "s1", "type": "send", "with": {"channel": "ch1"}}],
	  "edges": []
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	outs := deliveries(t, st, "msg-1")
	if len(outs) != 1 || outs[0].MaxAttempts != 9 {
		t.Fatalf("投递行 MaxAttempts = %d，期望 9", outs[0].MaxAttempts)
	}
}
