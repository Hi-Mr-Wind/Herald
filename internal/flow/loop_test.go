package flow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
)

// ④ loop 3 次迭代输出/迭代记录 + 超 maxIterations 失败。
func TestLoop_三次迭代与迭代记录(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["b1"], "maxIterations": 10}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}},
	    {"id": "after", "type": "transform", "with": {"expr": "nodes.l1.iteration"}}
	  ],
	  "edges": [{"from": "l1", "to": "after", "when": "done"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload: map[string]any{"items": []any{"a", "b", "c"}},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		rec := fetchRun(t, st, run.ID)
		t.Fatalf("run 状态 = %s（error=%s）", rec.Status, rec.Error)
	}

	// body 节点按迭代记录（Iteration=0/1/2，输出分别为 a/b/c）。
	recs, err := st.ListNodeRuns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]any{}
	for _, rec := range recs {
		if rec.NodeID != "b1" {
			continue
		}
		if rec.Status != core.NodeStatusSucceeded {
			t.Fatalf("b1 第 %d 次迭代状态 = %s", rec.Iteration, rec.Status)
		}
		got[rec.Iteration] = outputAny(t, rec)
	}
	want := map[int]any{0: "a", 1: "b", 2: "c"}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("b1 第 %d 次迭代输出 = %v，期望 %v（全部: %v）", i, got[i], w, got)
		}
	}

	// loop 自身记录 Output={"iteration": 3}（断点续跑锚点推进到末尾）。
	l1 := nodeRec(t, st, run.ID, "l1")
	if v := outputMap(t, l1)["iteration"]; v != float64(3) {
		t.Fatalf("l1 输出 iteration = %v，期望 3", v)
	}
	// done 边放行后继。
	assertNodeStatus(t, st, run.ID, "after", core.NodeStatusSucceeded)
	if v := outputAny(t, nodeRec(t, st, run.ID, "after")); v != float64(3) {
		t.Fatalf("after 输出 = %v，期望 3", v)
	}
}

// 超 with.maxIterations → loop 节点失败 → run failed（无 error 边）。
func TestLoop_超maxIterations失败(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["b1"], "maxIterations": 3}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}}
	  ],
	  "edges": []
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload: map[string]any{"items": []any{"a", "b", "c", "d", "e"}},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute（业务失败应返 nil）: %v", err)
	}
	got := fetchRun(t, st, run.ID)
	if got.Status != core.RunStatusFailed {
		t.Fatalf("run 状态 = %s，期望 failed", got.Status)
	}
	if !strings.Contains(got.Error, "超过最大迭代次数") {
		t.Fatalf("run.Error = %s", got.Error)
	}
	if !strings.Contains(got.Error, "l1") {
		t.Fatalf("run.Error 应带节点 ID: %s", got.Error)
	}
	assertNodeStatus(t, st, run.ID, "l1", core.NodeStatusFailed)
}

// limits.maxLoopIterations 收紧（DSL 可收紧不可放宽）。
func TestLoop_limits收紧(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["b1"]}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}}
	  ],
	  "edges": [],
	  "limits": {"maxLoopIterations": 2}
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload: map[string]any{"items": []any{"a", "b", "c"}},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	got := fetchRun(t, st, run.ID)
	if got.Status != core.RunStatusFailed {
		t.Fatalf("run 状态 = %s，期望 failed（limits 收紧到 2）", got.Status)
	}
	assertNodeStatus(t, st, run.ID, "l1", core.NodeStatusFailed)
}

// loop 失败走 error 边兜底 → run succeeded。
func TestLoop_error边兜底(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["b1"], "maxIterations": 1}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}},
	    {"id": "eh", "type": "error-handler"},
	    {"id": "fb", "type": "transform", "with": {"expr": "'fallback'"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "fb"}
	  ]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload: map[string]any{"items": []any{"a", "b"}},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("error 分支兜底后 run 应 succeeded: %s", got)
	}
	assertNodeStatus(t, st, run.ID, "l1", core.NodeStatusFailed)
	assertNodeStatus(t, st, run.ID, "eh", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "fb", core.NodeStatusSucceeded)
	eh := outputMap(t, nodeRec(t, st, run.ID, "eh"))
	if eh["failed_node"] != "l1" {
		t.Fatalf("eh.failed_node = %v，期望 l1", eh["failed_node"])
	}
	if s, _ := eh["error"].(string); !strings.Contains(s, "超过最大迭代次数") {
		t.Fatalf("eh.error = %v", eh["error"])
	}
}

// loop 断点续跑：中途 waiting 后从锚点迭代续跑，不重复已完成迭代。
func TestLoop_断点续跑(t *testing.T) {
	st, reg, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["s1"]}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch1", "await": true}}
	  ],
	  "edges": []
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload: map[string]any{"items": []any{"a", "b"}},
	})

	// 阶段一：迭代 0 的 send-await 挂起。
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

	// 完成投递 → 阶段二：迭代 0 收尾 + 迭代 1 全新执行 + 新挂起。
	outs := deliveries(t, st, "msg-1")
	if err := st.Complete(context.Background(), outs[0].ID, "ext-0", time.Now()); err != nil {
		t.Fatal(err)
	}
	r2 := NewRunner(st, reg, nil, nil)
	if err := r2.Execute(context.Background(), fetchRun(t, st, run.ID)); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if n := len(deliveries(t, st, "msg-1")); n != 2 {
		t.Fatalf("阶段二应共 2 条投递（迭代 0 不重复）: %d", n)
	}

	// 完成第 2 条投递 → 阶段三：loop 完成。
	outs = deliveries(t, st, "msg-1")
	for _, o := range outs {
		if o.Status == core.OutboxStatusPending {
			if err := st.Complete(context.Background(), o.ID, "ext-1", time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := r2.Execute(context.Background(), fetchRun(t, st, run.ID)); err != nil {
		t.Fatalf("阶段三: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		rec := fetchRun(t, st, run.ID)
		t.Fatalf("run 状态 = %s（error=%s）", rec.Status, rec.Error)
	}
	// s1 两次迭代各 1 条记录（Iteration 0/1），共 2 条投递。
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	iters := map[int]string{}
	for _, rec := range recs {
		if rec.NodeID == "s1" {
			iters[rec.Iteration] = rec.Status
		}
	}
	if len(iters) != 2 || iters[0] != core.NodeStatusSucceeded || iters[1] != core.NodeStatusSucceeded {
		t.Fatalf("s1 迭代记录 = %v", iters)
	}
}
