package flow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
)

// loop body 边驱动执行（Phase 1 画布所见即所得，2026-11-27）：
// 循环体从「数组序执行、连线只管激活」改为「边驱动执行」——画出来就是跑出来。
//
// 形态判定：body 成员间存在任何成员→成员的边（不含 loop 出入口边）→ 边驱动；
// 成员之间零边（旧图：只有 loop→member body 边 + 数组序）→ 回落数组序兼容路径。
// 混用：连通部分按边、孤立成员按 with.body 数组序追加执行（去重）。
//
// 断言手法：body 节点用 script 链式标记（返回 (nodes.<前驱>||'') + 自己的记号），
// 末位节点输出即执行序——执行序=边序则输出"边序串"，退化成数组序则输出可辨识的
// 错序串。单迭代（count:1）保证 nodes 引用不受跨迭代"最新迭代输出"影响。

// ① 边驱动顺序：A→B→C 边序 vs 数组逆序，断言执行序 = 边序。
func TestLoopEdge_边驱动顺序即画的顺序(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-e1")
	// 数组序故意逆序 ["c","b","a"]；边序 A→B→C（body 脊柱线）。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 1, "body": ["c", "b", "a"]}},
	    {"id": "a", "type": "script", "with": {"source": "return 'A';"}},
	    {"id": "b", "type": "script", "with": {"source": "return (nodes.a || '') + 'B';"}},
	    {"id": "c", "type": "script", "with": {"source": "return (nodes.b || '') + 'C';"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "a", "when": "body"},
	    {"from": "a", "to": "b", "when": "body"},
	    {"from": "b", "to": "c", "when": "body"},
	    {"from": "c", "to": "l1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-e1", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	// 执行序 = 边序 A→B→C：c 的输出 = "ABC"；数组序（c,b,a）会得到 "C"。
	if v := outputAny(t, bodyRec(t, st, run.ID, "c", 0)); v != "ABC" {
		t.Fatalf("c 输出 = %v，期望 ABC（执行序=边序 A→B→C，而非数组序 c,b,a）", v)
	}
	if v := outputAny(t, bodyRec(t, st, run.ID, "b", 0)); v != "AB" {
		t.Fatalf("b 输出 = %v，期望 AB", v)
	}
}

// ② 条件分支在 body 内路由：true/false 各走各的链，未走中的链 skipped（跳过传播）。
func TestLoopEdge_条件分支在body内路由(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-e2")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 2, "body": ["cond", "t1", "t2", "f1", "f2"]}},
	    {"id": "cond", "type": "condition", "with": {"expr": "item == 0"}},
	    {"id": "t1", "type": "script", "with": {"source": "return '<' + index + 'T1>';"}},
	    {"id": "t2", "type": "script", "with": {"source": "return (nodes.t1 || '') + '<' + index + 'T2>';"}},
	    {"id": "f1", "type": "script", "with": {"source": "return '<' + index + 'F1>';"}},
	    {"id": "f2", "type": "script", "with": {"source": "return (nodes.f1 || '') + '<' + index + 'F2>';"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "cond", "when": "body"},
	    {"from": "cond", "to": "t1", "when": "true"},
	    {"from": "t1", "to": "t2", "when": "body"},
	    {"from": "cond", "to": "f1", "when": "false"},
	    {"from": "f1", "to": "f2", "when": "body"},
	    {"from": "t2", "to": "l1", "when": "body"},
	    {"from": "f2", "to": "l1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-e2", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	// 迭代 0（item==0，true 链）：t 链执行、f 链 skipped。
	if v := outputAny(t, bodyRec(t, st, run.ID, "t2", 0)); v != "<0T1><0T2>" {
		t.Fatalf("t2@0 = %v，期望 <0T1><0T2>", v)
	}
	if rec := bodyRec(t, st, run.ID, "f1", 0); rec.Status != core.NodeStatusSkipped {
		t.Fatalf("f1@0 状态 = %s，期望 skipped（false 边未激活）", rec.Status)
	}
	if rec := bodyRec(t, st, run.ID, "f2", 0); rec.Status != core.NodeStatusSkipped {
		t.Fatalf("f2@0 状态 = %s，期望 skipped（跳过传播）", rec.Status)
	}
	// 迭代 1（item==1，false 链）：f 链执行、t 链 skipped。
	if v := outputAny(t, bodyRec(t, st, run.ID, "f2", 1)); v != "<1F1><1F2>" {
		t.Fatalf("f2@1 = %v，期望 <1F1><1F2>", v)
	}
	if rec := bodyRec(t, st, run.ID, "t1", 1); rec.Status != core.NodeStatusSkipped {
		t.Fatalf("t1@1 状态 = %s，期望 skipped", rec.Status)
	}
	if rec := bodyRec(t, st, run.ID, "t2", 1); rec.Status != core.NodeStatusSkipped {
		t.Fatalf("t2@1 状态 = %s，期望 skipped", rec.Status)
	}
}

// ③ catch 在边驱动下的吸收：失败节点接 error 兜底 → 兜底吸收、循环继续；
// 失败不走空边（下游 skipped）——"send 成功走空边"。
func TestLoopEdge_catch边驱动吸收(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-e3")
	mustChannel(t, st, "ch-bad", "p-nope")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 2, "body": ["s1", "b1"]}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch-bad", "await": true}},
	    {"id": "b1", "type": "script", "with": {"source": "return (nodes.s1 || '-') + '<' + index + 'B>';"}},
	    {"id": "eh", "type": "error-handler"},
	    {"id": "fb", "type": "script", "with": {"source": "return '<' + index + 'FB>';"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "s1", "when": "body"},
	    {"from": "s1", "to": "b1", "when": "body"},
	    {"from": "s1", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "fb"},
	    {"from": "b1", "to": "l1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-e3", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	rec := fetchRun(t, st, run.ID)
	if rec.Status != core.RunStatusSucceeded {
		t.Fatalf("catch 吸收后 run 应 succeeded，实际 %s（%s）", rec.Status, rec.Error)
	}
	for i := 0; i < 2; i++ {
		if s := bodyRec(t, st, run.ID, "s1", i).Status; s != core.NodeStatusFailed {
			t.Fatalf("s1@%d 状态 = %s，期望 failed", i, s)
		}
		if v := outputAny(t, bodyRec(t, st, run.ID, "fb", i)); v != "<"+string(rune('0'+i))+"FB>" {
			t.Fatalf("fb@%d = %v，期望 <iFB>（兜底每迭代跑一遍）", i, v)
		}
		// s1 失败不走空边（s1→b1 是 body 脊柱线）：b1 被跳过传播置 skipped。
		if s := bodyRec(t, st, run.ID, "b1", i).Status; s != core.NodeStatusSkipped {
			t.Fatalf("b1@%d 状态 = %s，期望 skipped（失败不走空边）", i, s)
		}
	}
}

// ④ break 在边驱动链中生效：链上 break 达成即跳出，loop 提前成功收工。
func TestLoopEdge_break在边驱动链中生效(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-e4")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 3, "body": ["br", "a"]}},
	    {"id": "a", "type": "script", "with": {"source": "return '<' + index + 'A>';"}},
	    {"id": "br", "type": "break", "with": {"expr": "item == 1"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "a", "when": "body"},
	    {"from": "a", "to": "br", "when": "body"},
	    {"from": "br", "to": "l1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-e4", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	out := outputMap(t, nodeRec(t, st, run.ID, "l1"))
	if out["iteration"] != float64(2) || out["broken"] != true {
		t.Fatalf("l1 输出 = %v，期望 {iteration:2, broken:true}", out)
	}
	// 数组序是 ["br","a"]——若退化成数组序，br 先跑、第 0 轮就跳出（iteration=1）。
	// 边序 a→br：0 轮 a+br(不跳)，1 轮 a+br(跳出)。
	if v := outputAny(t, bodyRec(t, st, run.ID, "a", 0)); v != "<0A>" {
		t.Fatalf("a@0 = %v，期望 <0A>（a 先于 br 执行）", v)
	}
	if v := outputAny(t, bodyRec(t, st, run.ID, "a", 1)); v != "<1A>" {
		t.Fatalf("a@1 = %v，期望 <1A>", v)
	}
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	for _, nr := range recs {
		if nr.NodeID == "a" && nr.Iteration == 2 {
			t.Fatalf("a@2 不应执行（第 1 轮 break 收工）")
		}
	}
}

// ⑤ 兼容回落：成员之间零边（旧图：只有 loop→member body 边 + 数组序）→ 数组序执行。
func TestLoopEdge_零边数组序兼容回落(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-e5")
	// 零成员边；loop→成员 body 边序（n3,n2,n1）与数组序（n1,n2,n3）相反。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 1, "body": ["n1", "n2", "n3"]}},
	    {"id": "n1", "type": "script", "with": {"source": "return '1';"}},
	    {"id": "n2", "type": "script", "with": {"source": "return (nodes.n1 || '') + '2';"}},
	    {"id": "n3", "type": "script", "with": {"source": "return (nodes.n2 || '') + '3';"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "n3", "when": "body"},
	    {"from": "l1", "to": "n2", "when": "body"},
	    {"from": "l1", "to": "n1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-e5", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	// 数组序 n1→n2→n3：n3 输出 "123"；若按 body 边序（n3,n2,n1）则为 "3"。
	if v := outputAny(t, bodyRec(t, st, run.ID, "n3", 0)); v != "123" {
		t.Fatalf("n3 输出 = %v，期望 123（兼容路径按 with.body 数组序执行）", v)
	}
}

// ⑥ 混用：连通部分按边、孤立成员按 with.body 数组序追加执行（去重）。
func TestLoopEdge_混用连通按边孤立按数组序(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-e6")
	// iso 无任何成员边（孤立成员）；a→b 是连通链。数组序 ["iso","a","b"]。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 1, "body": ["iso", "a", "b"]}},
	    {"id": "a", "type": "script", "with": {"source": "return 'A';"}},
	    {"id": "b", "type": "script", "with": {"source": "return (nodes.a || '') + 'B';"}},
	    {"id": "iso", "type": "script", "with": {"source": "return (nodes.b || '') + 'iso';"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "iso", "when": "body"},
	    {"from": "l1", "to": "a", "when": "body"},
	    {"from": "a", "to": "b", "when": "body"},
	    {"from": "b", "to": "l1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-e6", spec, Input{Payload: map[string]any{}})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	// 连通部分先按边跑完（A→B），孤立 iso 按数组序追加在后："ABiso"。
	if v := outputAny(t, bodyRec(t, st, run.ID, "iso", 0)); v != "ABiso" {
		t.Fatalf("iso 输出 = %v，期望 ABiso（连通按边、孤立按数组序追加）", v)
	}
	if v := outputAny(t, bodyRec(t, st, run.ID, "b", 0)); v != "AB" {
		t.Fatalf("b 输出 = %v，期望 AB", v)
	}
}

// ⑦ 断点续跑跨形态：混用图中途 send-await 挂起 → 续跑不重跑、不乱序
// （(node, iteration) 记录仍是唯一依据）。
func TestLoopEdge_断点续跑跨形态(t *testing.T) {
	st, reg, r := newTestEnv(t)
	mustMessage(t, st, "msg-e7")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 2, "body": ["a", "s", "b", "iso"]}},
	    {"id": "a", "type": "script", "with": {"source": "return '<' + index + 'A>';"}},
	    {"id": "s", "type": "send", "with": {"channel": "ch1", "await": true}},
	    {"id": "b", "type": "script", "with": {"source": "return (nodes.a || '') + '<' + index + 'B>';"}},
	    {"id": "iso", "type": "script", "with": {"source": "return (nodes.b || '') + '<' + index + 'iso>';"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "a", "when": "body"},
	    {"from": "a", "to": "s", "when": "body"},
	    {"from": "s", "to": "b", "when": "body"},
	    {"from": "b", "to": "l1", "when": "body"},
	    {"from": "l1", "to": "iso", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-e7", spec, Input{Payload: map[string]any{}})

	// 阶段一：迭代 0 的 send-await 挂起。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("run 应 waiting: %s", got)
	}
	if n := len(deliveries(t, st, "msg-e7")); n != 1 {
		t.Fatalf("阶段一应 1 条投递: %d", n)
	}
	// 挂起时迭代内顺序未乱：a 先于 s。
	if v := outputAny(t, bodyRec(t, st, run.ID, "a", 0)); v != "<0A>" {
		t.Fatalf("a@0 = %v，期望 <0A>", v)
	}

	// 阶段二：完成投递 → 续跑（迭代 0 收尾 + 迭代 1 挂起）。
	outs := deliveries(t, st, "msg-e7")
	if err := st.Complete(context.Background(), outs[0].ID, "ext-0", time.Now()); err != nil {
		t.Fatal(err)
	}
	r2 := NewRunner(st, reg, nil, nil)
	if err := r2.Execute(context.Background(), fetchRun(t, st, run.ID)); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	// 迭代 0 收尾：b/iso 追加完成，a 不重跑（边序 + 孤立追加）。
	if v := outputAny(t, bodyRec(t, st, run.ID, "b", 0)); v != "<0A><0B>" {
		t.Fatalf("b@0 = %v，期望 <0A><0B>（续跑不乱序）", v)
	}
	if v := outputAny(t, bodyRec(t, st, run.ID, "iso", 0)); v != "<0A><0B><0iso>" {
		t.Fatalf("iso@0 = %v，期望 <0A><0B><0iso>", v)
	}
	// 迭代 1 挂起中。
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("阶段二后 run 应 waiting: %s", got)
	}

	// 阶段三：完成第 2 条投递 → 全部收尾。
	outs = deliveries(t, st, "msg-e7")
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
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	// 跨迭代不乱序：b@1 引用的是 a@1（而非上一轮的 a@0）。
	if v := outputAny(t, bodyRec(t, st, run.ID, "b", 1)); v != "<1A><1B>" {
		t.Fatalf("b@1 = %v，期望 <1A><1B>（续跑后按边序推进、不重跑）", v)
	}
	if v := outputAny(t, bodyRec(t, st, run.ID, "iso", 1)); v != "<1A><1B><1iso>" {
		t.Fatalf("iso@1 = %v，期望 <1A><1B><1iso>", v)
	}
	// 去重：每个 (node, iteration) 恰好一条记录。
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	counts := map[string]int{}
	for _, nr := range recs {
		counts[nr.NodeID+"|"+fmt.Sprintf("%d", nr.Iteration)]++
	}
	for _, k := range []string{"a|0", "a|1", "s|0", "s|1", "b|0", "b|1", "iso|0", "iso|1"} {
		if counts[k] != 1 {
			t.Fatalf("%s 记录数 = %d，期望 1（去重）", k, counts[k])
		}
	}
}

// ⑧ delay 挂起续跑不乱序：边驱动链中途 delay 挂起 → 到期续跑，顺序保持、不重跑。
func TestLoopEdge_delay挂起续跑不乱序(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-e8")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 1, "body": ["d", "a", "b"]}},
	    {"id": "a", "type": "script", "with": {"source": "return '<0A>';"}},
	    {"id": "d", "type": "delay", "with": {"duration": "50ms"}},
	    {"id": "b", "type": "script", "with": {"source": "return (nodes.a || '') + (nodes.d && nodes.d.duration === '50ms' ? 'D' : '-') + '<0B>';"}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "a", "when": "body"},
	    {"from": "a", "to": "d", "when": "body"},
	    {"from": "d", "to": "b", "when": "body"},
	    {"from": "b", "to": "l1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-e8", spec, Input{Payload: map[string]any{}})

	// 阶段一：a 执行 → delay 挂起。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("run 应 waiting: %s", got)
	}
	if v := outputAny(t, bodyRec(t, st, run.ID, "a", 0)); v != "<0A>" {
		t.Fatalf("a@0 = %v，期望 <0A>（delay 挂起前 a 已执行）", v)
	}

	// 阶段二：到期认领 → 续跑收尾。
	claimed := waitClaimed(t, st, run.ID)
	r2 := NewRunner(st, nil, nil, nil)
	if err := r2.Execute(context.Background(), claimed); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	// 续跑后顺序保持 a→d→b，且 a 不重跑（nodes 引用链未断）。
	if v := outputAny(t, bodyRec(t, st, run.ID, "b", 0)); v != "<0A>D<0B>" {
		t.Fatalf("b@0 = %v，期望 <0A>D<0B>（delay 挂起续跑不乱序）", v)
	}
	recs, _ := st.ListNodeRuns(context.Background(), run.ID)
	n := 0
	for _, nr := range recs {
		if nr.NodeID == "a" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("a 记录数 = %d，期望 1（不重跑）", n)
	}
}
