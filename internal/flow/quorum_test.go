package flow

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// merge 节点 k 定数语义（quorum："4 个渠道 3 个成功就算赢"，DSL §3「merge 节点」）：
//   - k=0/缺省：等全部前驱终态（现状行为，零改动）；
//   - 成功分支 ≥ k：提前成功（不等其余），输出 {"succeeded":[], "failed":[], "k":N, "total":M}，
//     未启动的同汇分支自动 skipped（省掉多余发送）；已在途的不撤回；
//   - 全部终态仍 < k：失败（错误文本含成功/要求数，error 边可兜底）；
//   - waiting 分支不算终态（k 已满足则不必等它）。

// outputStrings 读取节点输出中的字符串数组字段（succeeded/failed）。
func outputStrings(t *testing.T, rec store.NodeRunRecord, key string) []string {
	t.Helper()
	m := outputMap(t, rec)
	raw, ok := m[key].([]any)
	if !ok {
		t.Fatalf("节点 %s 输出 %s 不是数组: %v（原始 %s）", rec.NodeID, key, m[key], rec.Output)
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

// assertQuorumOut 断言 k>0 merge 的输出契约：succeeded/failed/k/total 四字段、
// 列表按节点 id 升序。
func assertQuorumOut(t *testing.T, rec store.NodeRunRecord, succeeded, failed []string, k, total int) {
	t.Helper()
	got := outputMap(t, rec)
	if len(got) != 4 {
		t.Fatalf("merge 输出应恰为 succeeded/failed/k/total 四字段: %v", got)
	}
	if v := outputStrings(t, rec, "succeeded"); !equalStrings(v, succeeded) {
		t.Fatalf("succeeded = %v，期望 %v", v, succeeded)
	}
	if v := outputStrings(t, rec, "failed"); !equalStrings(v, failed) {
		t.Fatalf("failed = %v，期望 %v", v, failed)
	}
	if v, _ := got["k"].(float64); int(v) != k {
		t.Fatalf("k = %v，期望 %d", got["k"], k)
	}
	if v, _ := got["total"].(float64); int(v) != total {
		t.Fatalf("total = %v，期望 %d", got["total"], total)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ① 4 进 3 成功提前放行：第 4 路未启动被跳过（写 skipped、省掉多余发送），
// 输出字段齐备；已在途的 delay 分支不撤回、照常跑完。
func TestQuorum_四进三提前放行跳过未启动分支(t *testing.T) {
	st, reg, r := newTestEnv(t)
	mustMessage(t, st, "msg-q1")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "t", "type": "transform", "with": {"expr": "'go'"}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s3", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "d4", "type": "delay", "with": {"duration": "300ms"}},
	    {"id": "s4", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "m", "type": "merge", "with": {"k": 3}}
	  ],
	  "edges": [
	    {"from": "t", "to": "s1"}, {"from": "t", "to": "s2"}, {"from": "t", "to": "s3"}, {"from": "t", "to": "d4"},
	    {"from": "d4", "to": "s4"},
	    {"from": "s1", "to": "m"}, {"from": "s2", "to": "m"}, {"from": "s3", "to": "m"}, {"from": "s4", "to": "m"}
	  ]
	}`)
	run := mustStart(t, st, "msg-q1", spec, Input{})

	// 阶段一：s1..s3 三路成功即提前放行；s4 未启动被跳过；d4 在途不撤回。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("run 应 waiting（d4 在途）: %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	assertNodeStatus(t, st, run.ID, "m", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "s4", core.NodeStatusSkipped)
	assertNodeStatus(t, st, run.ID, "d4", core.NodeStatusWaiting)
	assertQuorumOut(t, nodeRec(t, st, run.ID, "m"), []string{"s1", "s2", "s3"}, nil, 3, 4)
	if n := len(deliveries(t, st, "msg-q1")); n != 3 {
		t.Fatalf("提前放行应省掉 s4 的发送：投递 = %d，期望 3", n)
	}

	// 阶段二：d4 到期续跑（在途分支跑完），skipped 不复活、merge 不重算。
	woken := waitClaimed(t, st, run.ID)
	r2 := NewRunner(st, reg, nil, nil)
	if err := r2.Execute(context.Background(), woken); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	assertNodeStatus(t, st, run.ID, "d4", core.NodeStatusSucceeded) // 在途不撤回：照常跑完
	assertNodeStatus(t, st, run.ID, "s4", core.NodeStatusSkipped)   // 跳过记录持久
	assertQuorumOut(t, nodeRec(t, st, run.ID, "m"), []string{"s1", "s2", "s3"}, nil, 3, 4)
	if n := len(deliveries(t, st, "msg-q1")); n != 3 {
		t.Fatalf("s4 复活发送了？投递 = %d，期望 3", n)
	}
}

// ② 全败 < k：分支失败不直接炸运行（k merge 吸收），merge 终判失败走 error 边，
// 错误文本含成功数/要求数，输出 failed 列表齐备。
func TestQuorum_全败不足定数失败走error边(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-q2")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "send", "with": {"channel": "nope1"}},
	    {"id": "s2", "type": "send", "with": {"channel": "nope2"}},
	    {"id": "s3", "type": "send", "with": {"channel": "nope3"}},
	    {"id": "s4", "type": "send", "with": {"channel": "nope4"}},
	    {"id": "m", "type": "merge", "with": {"k": 3}},
	    {"id": "eh", "type": "error-handler"},
	    {"id": "fb", "type": "transform", "with": {"expr": "'fallback'"}}
	  ],
	  "edges": [
	    {"from": "s1", "to": "m"}, {"from": "s2", "to": "m"}, {"from": "s3", "to": "m"}, {"from": "s4", "to": "m"},
	    {"from": "m", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "fb"}
	  ]
	}`)
	run := mustStart(t, st, "msg-q2", spec, Input{})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// error 边吸收 merge 的失败 → run succeeded（不是 run failed）。
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s），merge 失败应走 error 边兜底", got, fetchRun(t, st, run.ID).Error)
	}
	for _, id := range []string{"s1", "s2", "s3", "s4"} {
		assertNodeStatus(t, st, run.ID, id, core.NodeStatusFailed) // 分支失败被 merge 吸收
	}
	assertNodeStatus(t, st, run.ID, "m", core.NodeStatusFailed)
	assertNodeStatus(t, st, run.ID, "eh", core.NodeStatusSucceeded)
	assertNodeStatus(t, st, run.ID, "fb", core.NodeStatusSucceeded)
	assertQuorumOut(t, nodeRec(t, st, run.ID, "m"), nil, []string{"s1", "s2", "s3", "s4"}, 3, 4)
	eh := outputMap(t, nodeRec(t, st, run.ID, "eh"))
	if eh["failed_node"] != "m" {
		t.Fatalf("eh.failed_node = %v，期望 m", eh["failed_node"])
	}
	errText, _ := eh["error"].(string)
	if !strings.Contains(errText, "成功 0") || !strings.Contains(errText, "要求 3") {
		t.Fatalf("错误文本应含成功/要求数（成功 0 / 要求 3）: %q", errText)
	}
}

// ③ k=1 即首成放行：第一个分支成功立即放行，其余未启动分支跳过。
func TestQuorum_k1首成放行(t *testing.T) {
	st, reg, r := newTestEnv(t)
	mustMessage(t, st, "msg-q3")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "t", "type": "transform", "with": {"expr": "'go'"}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "d2", "type": "delay", "with": {"duration": "300ms"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "m", "type": "merge", "with": {"k": 1}}
	  ],
	  "edges": [
	    {"from": "t", "to": "s1"}, {"from": "t", "to": "d2"},
	    {"from": "d2", "to": "s2"},
	    {"from": "s1", "to": "m"}, {"from": "s2", "to": "m"}
	  ]
	}`)
	run := mustStart(t, st, "msg-q3", spec, Input{})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	assertNodeStatus(t, st, run.ID, "m", core.NodeStatusSucceeded) // 首成即放行
	assertQuorumOut(t, nodeRec(t, st, run.ID, "m"), []string{"s1"}, nil, 1, 2)
	assertNodeStatus(t, st, run.ID, "s2", core.NodeStatusSkipped) // 未启动分支跳过
	if n := len(deliveries(t, st, "msg-q3")); n != 1 {
		t.Fatalf("k=1 首成放行应只发 1 条: %d", n)
	}
	woken := waitClaimed(t, st, run.ID)
	if err := NewRunner(st, reg, nil, nil).Execute(context.Background(), woken); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	assertNodeStatus(t, st, run.ID, "s2", core.NodeStatusSkipped)
	if n := len(deliveries(t, st, "msg-q3")); n != 1 {
		t.Fatalf("投递 = %d，期望 1", n)
	}
}

// ④ 含 waiting 分支的提前放行：send-await 在途分支不算终态、但 k 已满足即放行；
// 在途分支不撤回（记录继续轮询到终态）。
func TestQuorum_waiting分支提前放行在途不撤回(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-q4")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "t", "type": "transform", "with": {"expr": "'go'"}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s3", "type": "send", "with": {"channel": "ch1", "await": true}},
	    {"id": "m", "type": "merge", "with": {"k": 2}}
	  ],
	  "edges": [
	    {"from": "t", "to": "s1"}, {"from": "t", "to": "s2"}, {"from": "t", "to": "s3"},
	    {"from": "s1", "to": "m"}, {"from": "s2", "to": "m"}, {"from": "s3", "to": "m"}
	  ]
	}`)
	run := mustStart(t, st, "msg-q4", spec, Input{})

	// 阶段一：s1/s2 成功即放行（不等 awaiting 的 s3）；s3 在途不撤回。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("run 应 waiting（s3 await 在途）: %s", got)
	}
	assertNodeStatus(t, st, run.ID, "m", core.NodeStatusSucceeded)
	assertQuorumOut(t, nodeRec(t, st, run.ID, "m"), []string{"s1", "s2"}, nil, 2, 3)
	assertNodeStatus(t, st, run.ID, "s3", core.NodeStatusWaiting) // 在途：非 skipped
	outs := deliveries(t, st, "msg-q4")
	if len(outs) != 3 {
		t.Fatalf("应 3 条投递（s3 在途已展开）: %d", len(outs))
	}

	// 阶段二：s3 的投递完成 → 续跑到终态，merge 输出不重算。
	// （按 s3 记录里的 delivery_id 定位：GetMessage 按 CreatedAt 排序且同刻不保序。）
	s3out := outputMap(t, nodeRec(t, st, run.ID, "s3"))
	deliveryID, _ := s3out["delivery_id"].(string)
	if deliveryID == "" {
		t.Fatalf("s3 输出缺 delivery_id: %v", s3out)
	}
	if err := st.Complete(context.Background(), deliveryID, "ext-q4", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.Execute(context.Background(), fetchRun(t, st, run.ID)); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	assertNodeStatus(t, st, run.ID, "s3", core.NodeStatusSucceeded) // 在途分支跑完
	assertQuorumOut(t, nodeRec(t, st, run.ID, "m"), []string{"s1", "s2"}, nil, 2, 3)
}

// ⑤ k=0/缺省行为不变：等全部前驱终态（慢分支不提前放行），输出保持
// 「前驱输出按 ID 归并」原形态（无 succeeded/failed/k/total 字段）。
func TestQuorum_k0行为不变(t *testing.T) {
	for _, tc := range []struct {
		name string
		with string
	}{
		{"缺省无with", ""},
		{"显式k0", `, "with": {"k": 0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, reg, r := newTestEnv(t)
			mustMessage(t, st, "msg-q5")
			spec := mustSpec(t, `{
			  "trigger": {"type": "api"},
			  "nodes": [
			    {"id": "a", "type": "transform", "with": {"expr": "'A'"}},
			    {"id": "d", "type": "delay", "with": {"duration": "100ms"}},
			    {"id": "b", "type": "transform", "with": {"expr": "'B'"}},
			    {"id": "m", "type": "merge"`+tc.with+`}
			  ],
			  "edges": [
			    {"from": "a", "to": "m"},
			    {"from": "d", "to": "b"},
			    {"from": "b", "to": "m"}
			  ]
			}`)
			run := mustStart(t, st, "msg-q5", spec, Input{})

			// 阶段一：b 未终态 → merge 不触发（不提前放行）。
			if err := r.Execute(context.Background(), run); err != nil {
				t.Fatalf("阶段一: %v", err)
			}
			if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
				t.Fatalf("run 应 waiting: %s", got)
			}
			assertNodeStatus(t, st, run.ID, "m", core.NodeStatusPending)

			// 阶段二：全部终态后 merge 输出为原形态（前驱输出归并 map）。
			woken := waitClaimed(t, st, run.ID)
			if err := NewRunner(st, reg, nil, nil).Execute(context.Background(), woken); err != nil {
				t.Fatalf("阶段二: %v", err)
			}
			if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
				t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
			}
			assertNodeStatus(t, st, run.ID, "m", core.NodeStatusSucceeded)
			out := outputMap(t, nodeRec(t, st, run.ID, "m"))
			if len(out) != 2 || out["a"] != "A" || out["b"] != "B" {
				t.Fatalf("k=0 输出应为前驱归并 map {a:A, b:B}，实际 %v", out)
			}
		})
	}
}

// ⑥ loop body 内 k 语义（按迭代独立计数）：每迭代 3 成功提前放行、
// 未启动的 s4 按迭代写 skipped、多省 2 次发送。
func TestQuorum_loop内k语义(t *testing.T) {
	st, reg, r := newTestEnv(t)
	mustMessage(t, st, "msg-q6")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 2, "body": ["s1", "s2", "s3", "d4", "s4", "m"]}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s3", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "d4", "type": "delay", "with": {"duration": "50ms"}},
	    {"id": "s4", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "m", "type": "merge", "with": {"k": 3}}
	  ],
	  "edges": [
	    {"from": "l1", "to": "s1", "when": "body"},
	    {"from": "l1", "to": "s2", "when": "body"},
	    {"from": "l1", "to": "s3", "when": "body"},
	    {"from": "l1", "to": "d4", "when": "body"},
	    {"from": "d4", "to": "s4"},
	    {"from": "s1", "to": "m"}, {"from": "s2", "to": "m"}, {"from": "s3", "to": "m"}, {"from": "s4", "to": "m"},
	    {"from": "m", "to": "l1", "when": "body"}
	  ]
	}`)
	run := mustStart(t, st, "msg-q6", spec, Input{})

	// 阶段一：迭代 0 的 s1..s3 成功后 d4 挂起，迭代暂停（mini-walk 串行）。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("run 应 waiting: %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}

	// 阶段二：迭代 0 收尾（d4 唤醒 → merge 提前放行 → s4@0 跳过），迭代 1 起步。
	woken := waitClaimed(t, st, run.ID)
	if err := NewRunner(st, reg, nil, nil).Execute(context.Background(), woken); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusWaiting {
		t.Fatalf("阶段二后 run 应 waiting（迭代 1 的 d4）: %s", got)
	}

	// 阶段三：迭代 1 收尾。
	woken = waitClaimed(t, st, run.ID)
	if err := NewRunner(st, reg, nil, nil).Execute(context.Background(), woken); err != nil {
		t.Fatalf("阶段三: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	// 每迭代独立计数：merge 按迭代各放行一次，s4 按迭代各跳过一次。
	for i := 0; i < 2; i++ {
		assertQuorumOut(t, bodyRec(t, st, run.ID, "m", i), []string{"s1", "s2", "s3"}, nil, 3, 4)
		if s := bodyRec(t, st, run.ID, "s4", i).Status; s != core.NodeStatusSkipped {
			t.Fatalf("s4@%d 状态 = %s，期望 skipped（提前放行省掉发送）", i, s)
		}
	}
	// 每迭代 3 发（s4 省掉）：3 × 2 = 6。
	if n := len(deliveries(t, st, "msg-q6")); n != 6 {
		t.Fatalf("投递 = %d，期望 6（每迭代省 1 发）", n)
	}
	if out := outputMap(t, nodeRec(t, st, run.ID, "l1")); out["iteration"] != float64(2) {
		t.Fatalf("l1 输出 = %v，期望 iteration:2", out)
	}
}

// ⑦ 断点续跑跨提前放行：merge 记录已落（提前成功）后中断，续跑不重算 merge、
// skipped 传播照旧；在途分支后续成功不并入已落账的 merge 输出。
func TestQuorum_断点续跑跨提前放行(t *testing.T) {
	base := memstore.New()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// s1(2)+s2(2)+s3(2)+m(2)=8 次节点记录写入后取消：merge 成功记录刚落账即中断。
	st := &cancelAfterStore{MemStore: base, after: 8, cancel: cancel}
	reg := mustReg(t)
	r := NewRunner(st, reg, obs.Nop(), slog.Default())

	mustMessage(t, base, "msg-q7")
	mustChannel(t, base, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s3", "type": "send", "with": {"channel": "ch1", "await": true}},
	    {"id": "m", "type": "merge", "with": {"k": 2}},
	    {"id": "x", "type": "transform", "with": {"expr": "'done'"}}
	  ],
	  "edges": [
	    {"from": "s1", "to": "m"}, {"from": "s2", "to": "m"}, {"from": "s3", "to": "m"},
	    {"from": "m", "to": "x"}
	  ]
	}`)
	run := mustStart(t, base, "msg-q7", spec, Input{})

	// 阶段一：merge 提前成功记录落账后 ctx 取消，Execute 返回中断错误。
	err := r.Execute(ctx, run)
	if err == nil {
		t.Fatal("中途取消应返回 error")
	}
	if !strings.Contains(err.Error(), "cancel") && err != context.Canceled {
		t.Fatalf("期望 context.Canceled，得到 %v", err)
	}
	// merge 记录已落：输出 succeeded=[s1,s2]（s3 在途，不算）。
	assertQuorumOut(t, nodeRec(t, base, run.ID, "m"), []string{"s1", "s2"}, nil, 2, 3)
	assertNodeStatus(t, base, run.ID, "s3", core.NodeStatusWaiting)
	assertNodeStatus(t, base, run.ID, "x", core.NodeStatusPending)

	// 阶段二：s3 的投递完成，新 Runner 续跑 —— merge 不重算（s3 成功不并入）。
	s3out := outputMap(t, nodeRec(t, base, run.ID, "s3"))
	deliveryID, _ := s3out["delivery_id"].(string)
	if err := base.Complete(context.Background(), deliveryID, "ext-q7", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := NewRunner(base, reg, nil, nil).Execute(context.Background(), fetchRun(t, base, run.ID)); err != nil {
		t.Fatalf("续跑 Execute: %v", err)
	}
	if got := fetchRun(t, base, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, base, run.ID).Error)
	}
	assertNodeStatus(t, base, run.ID, "s3", core.NodeStatusSucceeded)
	assertNodeStatus(t, base, run.ID, "x", core.NodeStatusSucceeded)
	// 不重算的可观测证据：s3 后来成功，但 merge 输出仍是提前放行时的 [s1,s2]。
	assertQuorumOut(t, nodeRec(t, base, run.ID, "m"), []string{"s1", "s2"}, nil, 2, 3)
}

// ⑧ 共享下游节点不误跳：分支节点还有其他下游（不止汇入本 merge）时不跳，
// 提前放行后照常执行（保守边界：只跳"无其他下游"的纯分支节点）。
func TestQuorum_共享下游节点不误跳(t *testing.T) {
	st, reg, r := newTestEnv(t)
	mustMessage(t, st, "msg-q8")
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "d3", "type": "delay", "with": {"duration": "300ms"}},
	    {"id": "s3", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "x", "type": "transform", "with": {"expr": "nodes.s3.delivery_id"}},
	    {"id": "m", "type": "merge", "with": {"k": 2}}
	  ],
	  "edges": [
	    {"from": "s1", "to": "m"}, {"from": "s2", "to": "m"},
	    {"from": "d3", "to": "s3"},
	    {"from": "s3", "to": "m"}, {"from": "s3", "to": "x"}
	  ]
	}`)
	run := mustStart(t, st, "msg-q8", spec, Input{})

	// 阶段一：s1/s2 达标提前放行，但 s3 有其他下游 x → 不跳（未启动保持 pending）。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	assertNodeStatus(t, st, run.ID, "m", core.NodeStatusSucceeded)
	assertQuorumOut(t, nodeRec(t, st, run.ID, "m"), []string{"s1", "s2"}, nil, 2, 3)
	assertNodeStatus(t, st, run.ID, "s3", core.NodeStatusPending) // 不误跳

	// 阶段二：d3 唤醒后 s3 照常执行（第 3 发真实投递），x 照常消费其输出。
	woken := waitClaimed(t, st, run.ID)
	if err := NewRunner(st, reg, nil, nil).Execute(context.Background(), woken); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（%s）", got, fetchRun(t, st, run.ID).Error)
	}
	assertNodeStatus(t, st, run.ID, "s3", core.NodeStatusSucceeded) // 共享节点照常跑
	assertNodeStatus(t, st, run.ID, "x", core.NodeStatusSucceeded)
	if n := len(deliveries(t, st, "msg-q8")); n != 3 {
		t.Fatalf("投递 = %d，期望 3（s3 未被跳过）", n)
	}
	if v := outputAny(t, nodeRec(t, st, run.ID, "x")); v == nil {
		t.Fatalf("x 应消费 s3 的输出，实际 %v", v)
	}
}

// ⑨ k 的静态校验：负数拒绝、超过入边分支数拒绝、类型错误拒绝、k=0/缺省放行。
func TestQuorum_校验(t *testing.T) {
	cases := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "k合法",
			spec: `{"trigger": {"type": "api"},
			  "nodes": [
			    {"id": "a", "type": "transform", "with": {"expr": "1"}},
			    {"id": "b", "type": "transform", "with": {"expr": "2"}},
			    {"id": "m", "type": "merge", "with": {"k": 2}}
			  ],
			  "edges": [{"from": "a", "to": "m"}, {"from": "b", "to": "m"}]}`,
		},
		{
			name: "缺省与k0放行",
			spec: `{"trigger": {"type": "api"},
			  "nodes": [
			    {"id": "a", "type": "transform", "with": {"expr": "1"}},
			    {"id": "m", "type": "merge"},
			    {"id": "m2", "type": "merge", "with": {"k": 0}}
			  ],
			  "edges": [{"from": "a", "to": "m"}, {"from": "m", "to": "m2"}]}`,
		},
		{
			name: "k为负拒绝",
			spec: `{"trigger": {"type": "api"},
			  "nodes": [
			    {"id": "a", "type": "transform", "with": {"expr": "1"}},
			    {"id": "m", "type": "merge", "with": {"k": -1}}
			  ],
			  "edges": [{"from": "a", "to": "m"}]}`,
			wantErr: "with.k 不能为负",
		},
		{
			name: "k超过分支数拒绝",
			spec: `{"trigger": {"type": "api"},
			  "nodes": [
			    {"id": "a", "type": "transform", "with": {"expr": "1"}},
			    {"id": "b", "type": "transform", "with": {"expr": "2"}},
			    {"id": "m", "type": "merge", "with": {"k": 3}}
			  ],
			  "edges": [{"from": "a", "to": "m"}, {"from": "b", "to": "m"}]}`,
			wantErr: "超过入边分支数",
		},
		{
			name: "k非整数拒绝",
			spec: `{"trigger": {"type": "api"},
			  "nodes": [
			    {"id": "a", "type": "transform", "with": {"expr": "1"}},
			    {"id": "m", "type": "merge", "with": {"k": "3"}}
			  ],
			  "edges": [{"from": "a", "to": "m"}]}`,
			wantErr: "不是合法 JSON",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(mustSpec(t, tc.spec))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("期望通过，实际 %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("期望报错含 %q，实际通过", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("报错 %v 应含 %q", err, tc.wantErr)
			}
		})
	}
}
