package flow

import (
	"context"
	"testing"

	"github.com/hi-mr-wind/herald/internal/core"
)

// loop body catch 语义（2026-11-26）：失败节点接了 error 兜底 → 兜底吸收、
// 循环继续；无兜底才炸；兜底自身失败 = 双重故障 → 炸。
// 失败源用「渠道引用未注册插件」的 send（provider 查找失败 → 节点失败，瞬时确定）。

// ① body 失败 + error 兜底：3 次迭代全部执行、每次兜底都跑、run succeeded。
func TestLoopCatch_兜底吸收循环继续(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-lc1")
	mustChannel(t, st, "ch-bad", "p-nope")
	mustChannel(t, st, "ch-ok", "webhook-test")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 3, "body": ["s1"]}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch-bad", "await": true}},
	    {"id": "eh", "type": "error-handler"},
	    {"id": "t1", "type": "transform", "with": {"expr": "1"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "s1", "when": "body"},
	    {"from": "s1", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "t1"}
	  ]
	}`)
	run := mustStart(t, st, "msg-lc1", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute 基础设施错误: %v", err)
	}
	rec := fetchRun(t, st, run.ID)
	if rec.Status != core.RunStatusSucceeded {
		t.Fatalf("接了兜底后 run 应 succeeded，实际 %s（%s）", rec.Status, rec.Error)
	}
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	iter := map[string]map[int]string{}
	for _, nr := range recs {
		if iter[nr.NodeID] == nil {
			iter[nr.NodeID] = map[int]string{}
		}
		iter[nr.NodeID][nr.Iteration] = nr.Status
	}
	for i := 0; i < 3; i++ {
		if iter["s1"][i] != core.NodeStatusFailed {
			t.Fatalf("s1 第 %d 次迭代应 failed，实际 %v", i, iter["s1"])
		}
		if iter["t1"][i] != core.NodeStatusSucceeded {
			t.Fatalf("兜底分支 t1 第 %d 次迭代应执行（succeeded），实际 %v", i, iter["t1"])
		}
	}
}

// ② body 失败无兜底：循环失败（现状语义保持）。
func TestLoopCatch_无兜底仍炸(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-lc2")
	mustChannel(t, st, "ch-bad", "p-nope")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 3, "body": ["s1"]}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch-bad", "await": true}}
	  ],
	  "edges": [{"from": "l1", "to": "s1", "when": "body"}]
	}`)
	run := mustStart(t, st, "msg-lc2", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute 基础设施错误: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusFailed {
		t.Fatalf("无兜底应 run failed，实际 %s", got)
	}
}

// ③ 兜底分支自身失败（双重故障）：循环失败。
func TestLoopCatch_兜底自身失败炸(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-lc3")
	mustChannel(t, st, "ch-bad", "p-nope")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 3, "body": ["s1"]}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch-bad", "await": true}},
	    {"id": "eh", "type": "error-handler"},
	    {"id": "tbad", "type": "send", "with": {"channel": "ch-bad", "await": true}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "s1", "when": "body"},
	    {"from": "s1", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "tbad"}
	  ]
	}`)
	run := mustStart(t, st, "msg-lc3", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute 基础设施错误: %v", err)
	}
	rec := fetchRun(t, st, run.ID)
	if rec.Status != core.RunStatusFailed {
		t.Fatalf("兜底自身失败应 run failed，实际 %s", rec.Status)
	}
}

// ④ 老式画法（error-handler 也在 body 数组里）：兜底不双跑，循环照常完成。
func TestLoopCatch_老式画法不双跑(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-lc4")
	mustChannel(t, st, "ch-bad", "p-nope")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 2, "body": ["s1", "eh"]}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch-bad", "await": true}},
	    {"id": "eh", "type": "error-handler"}
	  ],
	  "edges": [
	    {"from": "l1", "to": "s1", "when": "body"},
	    {"from": "s1", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "l1"}
	  ]
	}`)
	run := mustStart(t, st, "msg-lc4", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute 基础设施错误: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("老式画法应 succeeded（兜底吸收），实际 %s", got)
	}
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	ehIters := map[int]int{}
	for _, nr := range recs {
		if nr.NodeID == "eh" && nr.Iteration >= 0 {
			ehIters[nr.Iteration]++
		}
	}
	for i := 0; i < 2; i++ {
		if ehIters[i] != 1 {
			t.Fatalf("eh 第 %d 次迭代应恰好 1 条记录（不双跑），实际 %d", i, ehIters[i])
		}
	}
}
