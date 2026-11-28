package flow

import (
	"context"
	"testing"

	"github.com/hi-mr-wind/herald/internal/core"
)

// break 节点：loop body/catch 内"达成目的即跳出"。
// ① 无条件 break：执行到即收工（只跑 1 轮）；② 条件 break：条件轮跳出、
// 未达成跑满（= 重试直到成功语义）；③ catch 链里的 break 同样收工；
// ④ 校验：loop 外 break / break 有出边 → 拒绝。

func TestBreak_无条件跳出(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-br1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 5, "body": ["t1", "br"]}},
	    {"id": "t1", "type": "transform", "with": {"expr": "item"}},
	    {"id": "br", "type": "break"}
	  ],
	  "edges": [
	    {"from": "l1", "to": "t1", "when": "body"},
	    {"from": "t1", "to": "br", "when": "body"},
	    {"from": "br", "to": "l1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-br1", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 应 succeeded，实际 %s", got)
	}
	l1 := nodeRec(t, st, run.ID, "l1")
	out := outputMap(t, l1)
	if out["iteration"] != float64(1) || out["broken"] != true {
		t.Fatalf("loop 输出应 {iteration:1, broken:true}，实际 %v", out)
	}
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	iters := 0
	for _, nr := range recs {
		if nr.NodeID == "t1" && nr.Iteration >= 0 {
			iters++
		}
	}
	if iters != 1 {
		t.Fatalf("无条件 break 应只跑 1 轮（t1 一次），实际 %d", iters)
	}
}

func TestBreak_条件跳出即重试语义(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-br2")
	// item==2 时跳出：跑了 0/1/2 三轮后收工（等价"达成目的即停"）。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 5, "body": ["t1", "br"]}},
	    {"id": "t1", "type": "transform", "with": {"expr": "item"}},
	    {"id": "br", "type": "break", "with": {"expr": "item == 2"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "t1", "when": "body"},
	    {"from": "t1", "to": "br", "when": "body"},
	    {"from": "br", "to": "l1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-br2", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	l1 := nodeRec(t, st, run.ID, "l1")
	out := outputMap(t, l1)
	if out["iteration"] != float64(3) || out["broken"] != true {
		t.Fatalf("loop 输出应 {iteration:3, broken:true}，实际 %v", out)
	}
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	ran := map[int]bool{}
	for _, nr := range recs {
		if nr.NodeID == "t1" && nr.Iteration >= 0 {
			ran[nr.Iteration] = true
		}
	}
	if !ran[0] || !ran[1] || !ran[2] || ran[3] || ran[4] {
		t.Fatalf("应跑满 0/1/2 后跳出，实际 %v", ran)
	}
}

func TestBreak_兜底链里跳出(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-br3")
	mustChannel(t, st, "ch-bad", "p-nope")
	// s1 失败 → 兜底链直接 break：第 1 轮即收工。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 5, "body": ["s1"]}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch-bad", "await": true}},
	    {"id": "eh", "type": "error-handler"},
	    {"id": "br", "type": "break"}
	  ],
	  "edges": [
	    {"from": "l1", "to": "s1", "when": "body"},
	    {"from": "s1", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "br"}
	  ]
	}`)
	run := mustStart(t, st, "msg-br3", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	rec := fetchRun(t, st, run.ID)
	if rec.Status != core.RunStatusSucceeded {
		t.Fatalf("catch 里的 break 应让 run succeeded，实际 %s（%s）", rec.Status, rec.Error)
	}
	l1 := nodeRec(t, st, run.ID, "l1")
	if out := outputMap(t, l1); out["broken"] != true {
		t.Fatalf("loop 输出应 broken:true，实际 %v", out)
	}
}

func TestBreak_校验规则(t *testing.T) {
	// loop 外的 break → 拒绝。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "t1", "type": "transform", "with": {"expr": "1"}},
	    {"id": "br", "type": "break"}
	  ],
	  "edges": [{"from": "t1", "to": "br"}]
	}`)
	if err := Validate(spec); err == nil {
		t.Fatal("loop 外的 break 应被拒绝")
	}
	// break 有出边 → 拒绝。
	spec2 := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 2, "body": ["br", "t1"]}},
	    {"id": "br", "type": "break"},
	    {"id": "t1", "type": "transform", "with": {"expr": "1"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "br", "when": "body"},
	    {"from": "br", "to": "t1", "when": "body"},
	    {"from": "t1", "to": "l1", "when": "body"}
	  ]
	}`)
	if err := Validate(spec2); err == nil {
		t.Fatal("break 有出边应被拒绝")
	}
}
