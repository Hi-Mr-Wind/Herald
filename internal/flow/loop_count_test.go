package flow

import (
	"context"
	"testing"

	"github.com/hi-mr-wind/herald/internal/core"
)

// loop.count：按次数迭代（item=0..N-1），字面量与表达式两形态；
// over 与 count 二选一（并存被校验拒绝）。
func TestLoop_Count迭代(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-c1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 3, "body": ["b1"]}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}}
	  ],
	  "edges": [{"from": "l1", "to": "b1", "when": "body"}, {"from": "b1", "to": "l1", "when": "body"}]
	}`)
	run := mustStart(t, st, "msg-c1", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		rec := fetchRun(t, st, run.ID)
		t.Fatalf("run 状态 = %s（error=%s）", rec.Status, rec.Error)
	}
	recs, err := st.ListNodeRuns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]any{}
	for _, rec := range recs {
		if rec.NodeID == "b1" && rec.Status == core.NodeStatusSucceeded {
			got[rec.Iteration] = outputAny(t, rec)
		}
	}
	want := map[int]any{0: float64(0), 1: float64(1), 2: float64(2)}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("b1 第 %d 次迭代输出 = %v，期望 %v（全部 %v）", i, got[i], w, got)
		}
	}
}

func TestLoop_Count表达式(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-c2")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": "payload.times", "body": ["b1"]}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}}
	  ],
	  "edges": [{"from": "l1", "to": "b1", "when": "body"}, {"from": "b1", "to": "l1", "when": "body"}]
	}`)
	run := mustStart(t, st, "msg-c2", spec, Input{Payload: map[string]any{"times": 2}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		rec := fetchRun(t, st, run.ID)
		t.Fatalf("run 状态 = %s（error=%s）", rec.Status, rec.Error)
	}
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	iters := map[int]bool{}
	for _, rec := range recs {
		if rec.NodeID == "b1" {
			iters[rec.Iteration] = rec.Status == core.NodeStatusSucceeded
		}
	}
	if !iters[0] || !iters[1] || iters[2] {
		t.Fatalf("times=2 应恰好 2 次迭代: %v", iters)
	}
}

func TestLoop_Over与Count并存拒绝(t *testing.T) {
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "[1]", "count": 2, "body": ["b1"]}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}}
	  ],
	  "edges": [{"from": "l1", "to": "b1", "when": "body"}, {"from": "b1", "to": "l1", "when": "body"}]
	}`)
	if err := Validate(spec); err == nil {
		t.Fatal("over 与 count 并存应校验失败")
	}
}
