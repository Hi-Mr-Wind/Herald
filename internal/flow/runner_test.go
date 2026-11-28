package flow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// ① 线性 DAG 顺序执行全 succeeded（后继表达式引用前驱输出，证明顺序）。
func TestRunner_线性DAG(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "t1", "type": "transform", "with": {"expr": "payload.x"}},
	    {"id": "t2", "type": "transform", "with": {"expr": "nodes.t1"}},
	    {"id": "t3", "type": "transform", "with": {"expr": "nodes.t2 == 'v1'"}}
	  ],
	  "edges": [{"from": "t1", "to": "t2"}, {"from": "t2", "to": "t3"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{Payload: map[string]any{"x": "v1"}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s，期望 succeeded", got)
	}
	for _, id := range []string{"t1", "t2", "t3"} {
		assertNodeStatus(t, st, run.ID, id, core.NodeStatusSucceeded)
	}
	// t2 引用 nodes.t1、t3 引用 nodes.t2 —— 数据流即顺序证明。
	if v := outputAny(t, nodeRec(t, st, run.ID, "t2")); v != "v1" {
		t.Fatalf("t2 输出 = %v，期望 v1（t1 未先执行？）", v)
	}
	if v := outputAny(t, nodeRec(t, st, run.ID, "t3")); v != true {
		t.Fatalf("t3 输出 = %v，期望 true", v)
	}
}

// ② condition 真/假分支 + skip 传播。
func TestRunner_条件分支与跳过传播(t *testing.T) {
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "c1", "type": "condition", "with": {"expr": "params.severity == 'P1'"}},
	    {"id": "high", "type": "transform", "with": {"expr": "'high'"}},
	    {"id": "low", "type": "transform", "with": {"expr": "'low'"}},
	    {"id": "low2", "type": "template", "with": {"template": "{{ nodes.low }}!"}}
	  ],
	  "edges": [
	    {"from": "c1", "to": "high", "when": "true"},
	    {"from": "c1", "to": "low", "when": "false"},
	    {"from": "low", "to": "low2"}
	  ]
	}`)

	// 真分支。
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-t")
	run := mustStart(t, st, "msg-t", spec, Input{Payload: map[string]any{"severity": "P1"}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s", got)
	}
	assertNodeStatus(t, st, run.ID, "c1", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "high", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "low", core.NodeStatusSkipped)
	assertNodeStatus(t, st, run.ID, "low2", core.NodeStatusSkipped) // skip 传播
	if v := outputAny(t, nodeRec(t, st, run.ID, "high")); v != "high" {
		t.Fatalf("high 输出 = %v", v)
	}

	// 假分支（params.severity 来自 payload）。
	st2, _, r2 := newTestEnv(t)
	mustMessage(t, st2, "msg-f")
	run2 := mustStart(t, st2, "msg-f", spec, Input{Payload: map[string]any{"severity": "P3"}})
	if err := r2.Execute(context.Background(), run2); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	assertNodeStatus(t, st2, run2.ID, "high", core.NodeStatusSkipped)
	assertNodeStatus(t, st2, run2.ID, "low", core.NodeStatusSucceeded)
	assertNodeStatus(t, st2, run2.ID, "low2", core.NodeStatusSucceeded)
	if v := outputMap(t, nodeRec(t, st2, run2.ID, "low2"))["text"]; v != "low!" {
		t.Fatalf("low2 text = %v", v)
	}
}

// ③ switch 多路 + default。
func TestRunner_switch多路(t *testing.T) {
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "sw", "type": "switch", "with": {"expr": "payload.kind"}},
	    {"id": "a", "type": "transform", "with": {"expr": "'A'"}},
	    {"id": "b", "type": "transform", "with": {"expr": "'B'"}},
	    {"id": "d", "type": "transform", "with": {"expr": "'D'"}}
	  ],
	  "edges": [
	    {"from": "sw", "to": "a", "when": "a"},
	    {"from": "sw", "to": "b", "when": "b"},
	    {"from": "sw", "to": "d", "when": "default"}
	  ]
	}`)
	cases := []struct {
		kind  string
		exec  string
		skip1 string
		skip2 string
	}{
		{"a", "a", "b", "d"},
		{"b", "b", "a", "d"},
		{"zzz", "d", "a", "b"}, // default
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			st, _, r := newTestEnv(t)
			mustMessage(t, st, "msg-1")
			run := mustStart(t, st, "msg-1", spec, Input{Payload: map[string]any{"kind": tc.kind}})
			if err := r.Execute(context.Background(), run); err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
				t.Fatalf("run 状态 = %s", got)
			}
			assertNodeStatus(t, st, run.ID, tc.exec, core.NodeStatusSucceeded)
			assertNodeStatus(t, st, run.ID, tc.skip1, core.NodeStatusSkipped)
			assertNodeStatus(t, st, run.ID, tc.skip2, core.NodeStatusSkipped)
		})
	}
}

// ⑤ delay → waiting → 到期续跑完成（ClaimRuns 到期唤醒驱动）。
func TestRunner_delay等待与到期续跑(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "d1", "type": "delay", "with": {"duration": "500ms"}},
	    {"id": "t1", "type": "transform", "with": {"expr": "'done'"}}
	  ],
	  "edges": [{"from": "d1", "to": "t1"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})

	// 第一阶段：delay 挂起 run（waiting + WakeAt，租约释放）。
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
	assertNodeStatus(t, st, run.ID, "d1", core.NodeStatusWaiting)
	assertNodeStatus(t, st, run.ID, "t1", core.NodeStatusPending) // 后继不提前执行

	// 未到点：ClaimRuns 不认领。
	claimed, err := st.ClaimRuns(context.Background(), "owner-x", time.Now(), time.Minute, 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("未到期不应被认领: %v %v", claimed, err)
	}

	// 到点：ClaimRuns 唤醒 → 续跑完成。
	woken := waitClaimed(t, st, run.ID)
	if err := r.Execute(context.Background(), woken); err != nil {
		t.Fatalf("续跑 Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s，期望 succeeded", got)
	}
	assertNodeStatus(t, st, run.ID, "d1", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "t1", core.NodeStatusSucceeded)
}

// 非正 duration 立即成功。
func TestRunner_delay零时长立即成功(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "d1", "type": "delay", "with": {"duration": "0s"}}],
	  "edges": []
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s", got)
	}
	assertNodeStatus(t, st, run.ID, "d1", core.NodeStatusSucceeded)
}

// cancelAfterStore：第 N 次节点记录写入后取消 ctx，模拟执行中途取消。
type cancelAfterStore struct {
	*memstore.MemStore
	after  int
	n      int
	cancel context.CancelFunc
}

func (s *cancelAfterStore) UpsertNodeRun(ctx context.Context, n store.NodeRunRecord) error {
	err := s.MemStore.UpsertNodeRun(ctx, n)
	s.n++
	if s.n == s.after {
		s.cancel()
	}
	return err
}

// ⑦ 断点续跑：Execute 中途取消，新 Runner.Execute 续跑不重复执行已完成节点
// （send 节点不重复展开投递行，可观测）。
func TestRunner_断点续跑不重复执行(t *testing.T) {
	base := memstore.New()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &cancelAfterStore{MemStore: base, after: 2, cancel: cancel} // s1 的 running+succeeded 两次写入后取消
	reg := mustReg(t)
	r := NewRunner(st, reg, nil, nil)

	mustMessage(t, st, "msg-1")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s3", "type": "send", "with": {"channel": "ch1"}}
	  ],
	  "edges": [{"from": "s1", "to": "s2"}, {"from": "s2", "to": "s3"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})

	// 第一阶段：s1 完成后 ctx 取消，Execute 返回 ctx 错误。
	err := r.Execute(ctx, run)
	if err == nil {
		t.Fatal("中途取消应返回 error")
	}
	if !strings.Contains(err.Error(), "cancel") && err != context.Canceled {
		t.Fatalf("期望 context.Canceled，得到 %v", err)
	}
	assertNodeStatus(t, st, run.ID, "s1", core.NodeStatusSucceeded)
	if n := len(deliveries(t, st, "msg-1")); n != 1 {
		t.Fatalf("取消后应只有 s1 的 1 条投递，得到 %d", n)
	}

	// 第二阶段：新 Runner 续跑（不重复执行 s1）。
	r2 := NewRunner(base, reg, nil, nil)
	run2 := fetchRun(t, base, run.ID)
	if err := r2.Execute(context.Background(), run2); err != nil {
		t.Fatalf("续跑 Execute: %v", err)
	}
	if got := fetchRun(t, base, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s，期望 succeeded", got)
	}
	for _, id := range []string{"s1", "s2", "s3"} {
		assertNodeStatus(t, base, run.ID, id, core.NodeStatusSucceeded)
	}
	// s1 未被重复执行：每个 send 节点恰好 1 条投递。
	outs := deliveries(t, base, "msg-1")
	if len(outs) != 3 {
		t.Fatalf("应恰好 3 条投递（s1 不重复展开），得到 %d", len(outs))
	}
	seen := map[string]bool{}
	for _, o := range outs {
		if seen[o.ID] {
			t.Fatalf("重复的投递行 %s", o.ID)
		}
		seen[o.ID] = true
	}
}

// 断点续跑：waiting 节点分步驱动续跑（delay 中途暂停，另一 Runner 完成）。
func TestRunner_分步驱动续跑(t *testing.T) {
	st, reg, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "d1", "type": "delay", "with": {"duration": "500ms"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch1"}}
	  ],
	  "edges": [{"from": "s1", "to": "d1"}, {"from": "d1", "to": "s2"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{})

	// 阶段一：s1 已执行，d1 挂起。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	got := fetchRun(t, st, run.ID)
	if got.Status != core.RunStatusWaiting {
		t.Fatalf("run 应 waiting: %s", got.Status)
	}
	if n := len(deliveries(t, st, "msg-1")); n != 1 {
		t.Fatalf("阶段一应 1 条投递: %d", n)
	}

	// 阶段二：到期唤醒，新 Runner 续跑，s1 不重复执行。
	woken := waitClaimed(t, st, run.ID)
	r2 := NewRunner(st, reg, nil, nil)
	if err := r2.Execute(context.Background(), woken); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s", got)
	}
	if n := len(deliveries(t, st, "msg-1")); n != 2 {
		t.Fatalf("应恰好 2 条投递（s1 不重复）: %d", n)
	}
}

// StartRun 生成 queued 运行并快照 spec/input。
func TestStartRun(t *testing.T) {
	st, _, _ := newTestEnv(t)
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "t1", "type": "transform", "with": {"expr": "1"}}],
	  "edges": []
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{Payload: map[string]any{"a": 1}})
	if run.Status != core.RunStatusQueued {
		t.Fatalf("新运行应为 queued: %s", run.Status)
	}
	if run.ID == "" || len(run.Spec) == 0 || len(run.Input) == 0 {
		t.Fatalf("运行快照不完整: %+v", run)
	}
	got := fetchRun(t, st, run.ID)
	if got.MessageID != "msg-1" || got.RouteID != "route-test" {
		t.Fatalf("运行锚点错误: %+v", got)
	}

	// 非法规格拒绝创建。
	bad := core.PipelineSpec{}
	if _, err := StartRun(context.Background(), st, "r", "m", bad, Input{}); err == nil {
		t.Fatal("空 spec 应拒绝")
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func mustReg(t *testing.T) *plugin.Registry {
	t.Helper()
	reg := plugin.NewRegistry()
	if err := reg.Register(testProvider{id: "test-provider", version: "1.2.3"}); err != nil {
		t.Fatal(err)
	}
	return reg
}
