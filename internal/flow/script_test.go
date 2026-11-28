package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// —— 脚本节点（DSL §3「script 节点」）：沙箱执行、超时/输出护栏、编译缓存 ——

// scriptWithJSON 组装 script 节点的 with JSON（source 自动转义）。
func scriptWithJSON(source string, timeoutMs int) string {
	raw, err := json.Marshal(map[string]any{"source": source, "timeout_ms": timeoutMs})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// execSingleScript 走完整执行链（StartRun → Execute）跑只含一个 script
// 节点的工作流，返回 store 与运行记录（节点记录用 nodeRec 读取）。
func execSingleScript(t *testing.T, withJSON, limitsJSON string, input Input) (store.Store, store.RunRecord) {
	t.Helper()
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	if limitsJSON == "" {
		limitsJSON = "{}"
	}
	spec := mustSpec(t, `{"trigger":{"type":"api"},"limits":`+limitsJSON+`,
	  "nodes":[{"id":"s1","type":"script","with":`+withJSON+`}],"edges":[]}`)
	run := mustStart(t, st, "msg-1", spec, input)
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return st, run
}

// bodyRec 读取 loop body 节点指定迭代的记录。
func bodyRec(t *testing.T, st store.Store, runID, nodeID string, iteration int) store.NodeRunRecord {
	t.Helper()
	recs, err := st.ListNodeRuns(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListNodeRuns: %v", err)
	}
	for _, r := range recs {
		if r.NodeID == nodeID && r.Iteration == iteration {
			return r
		}
	}
	t.Fatalf("节点 %s 无第 %d 次迭代记录", nodeID, iteration)
	return store.NodeRunRecord{}
}

// ① 基本执行：返回值即节点输出，下游 nodes.<id>.<字段> / nodes.<id>.output.<字段> 照常。
func TestScript_基本执行与输出引用(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "script", "with": {"source": "const total = payload.items.length; return { total, first: payload.items[0] };"}},
	    {"id": "via", "type": "transform", "with": {"expr": "nodes.s1.total + nodes.s1.output.total"}}
	  ],
	  "edges": [{"from": "s1", "to": "via"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload: map[string]any{"items": []any{"a", "b", "c"}},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s）", got, fetchRun(t, st, run.ID).Error)
	}
	out := outputMap(t, nodeRec(t, st, run.ID, "s1"))
	if out["total"] != float64(3) || out["first"] != "a" {
		t.Fatalf("s1 输出 = %v，期望 {total:3 first:a}", out)
	}
	if v := outputAny(t, nodeRec(t, st, run.ID, "via")); v != float64(6) {
		t.Fatalf("via 输出 = %v，期望 6（nodes.s1.total + nodes.s1.output.total）", v)
	}
}

// ② 返回值序列化：对象/数组/标量/undefined/null 的输出语义，不可序列化 → 失败。
func TestScript_返回值序列化(t *testing.T) {
	env := map[string]any{"payload": map[string]any{}, "variables": map[string]string{},
		"params": map[string]any{}, "priority": "", "target": []core.Target{},
		"item": nil, "index": 0, "nodes": map[string]any{}}
	cases := []struct {
		name    string
		src     string
		want    any    // 期望输出（json.Marshal 后比较）
		wantErr string // 非空：期望失败且错误包含该文案
	}{
		{"对象", `return {a: 1, b: 'x', c: [1, 2]};`, map[string]any{"a": int64(1), "b": "x", "c": []any{int64(1), int64(2)}}, ""},
		{"数组", `return [1, 'a', true];`, []any{int64(1), "a", true}, ""},
		{"数字标量", `return 42;`, int64(42), ""},
		{"字符串标量", `return 'hi';`, "hi", ""},
		{"undefined → {}", `return undefined;`, map[string]any{}, ""},
		{"无 return → {}", `var x = 1;`, map[string]any{}, ""},
		{"null → {}", `return null;`, map[string]any{}, ""},
		{"循环引用 → 失败", `const a = {}; a.self = a; return a;`, nil, "不可 JSON 序列化"},
		{"函数 → 失败", `return {f: function () {}};`, nil, "不可 JSON 序列化"},
		{"NaN → 失败", `return NaN;`, nil, "不可 JSON 序列化"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog, err := compileScript(tc.src)
			if err != nil {
				t.Fatalf("compileScript: %v", err)
			}
			out, err := runScript(context.Background(), prog, env, time.Second)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("期望失败含 %q，实际 out=%v err=%v", tc.wantErr, out, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("runScript: %v", err)
			}
			got, _ := json.Marshal(out)
			want, _ := json.Marshal(tc.want)
			if string(got) != string(want) {
				t.Fatalf("输出 = %s，期望 %s", got, want)
			}
		})
	}
}

// ②' 不可序列化返回值走完整执行链 → 节点失败（run failed）。
func TestScript_不可序列化返回值节点失败(t *testing.T) {
	st, run := execSingleScript(t, scriptWithJSON("const a = {}; a.self = a; return a;", 2000), "", Input{})
	rec := nodeRec(t, st, run.ID, "s1")
	if rec.Status != core.NodeStatusFailed || !strings.Contains(rec.Error, "不可 JSON 序列化") {
		t.Fatalf("s1 = %s/%s，期望 failed/不可 JSON 序列化", rec.Status, rec.Error)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusFailed {
		t.Fatalf("run 状态 = %s，期望 failed", got)
	}
}

// ③ 超时：死循环被 goja Interrupt 中断，节点失败。
func TestScript_超时死循环(t *testing.T) {
	start := time.Now()
	st, run := execSingleScript(t, scriptWithJSON("while (true) {}", 50), "", Input{})
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("超时中断耗时 %v，应远小于缺省 2s 之外的兜底", elapsed)
	}
	rec := nodeRec(t, st, run.ID, "s1")
	if rec.Status != core.NodeStatusFailed || !strings.Contains(rec.Error, "超时") {
		t.Fatalf("s1 = %s/%s，期望 failed/超时", rec.Status, rec.Error)
	}
}

// ③' limits.maxScriptMs 收紧超时：节点 timeout_ms=25s 被 pipeline 级护栏压到 50ms。
func TestScript_limits收紧超时(t *testing.T) {
	start := time.Now()
	st, run := execSingleScript(t,
		scriptWithJSON("while (true) {}", 25000), `{"maxScriptMs": 50}`, Input{})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("limits.maxScriptMs 未收紧超时：耗时 %v", elapsed)
	}
	rec := nodeRec(t, st, run.ID, "s1")
	if rec.Status != core.NodeStatusFailed || !strings.Contains(rec.Error, "超时") {
		t.Fatalf("s1 = %s/%s，期望 failed/超时", rec.Status, rec.Error)
	}
}

// ④ 无限递归 → 调用栈溢出转节点失败（不打崩进程）。
func TestScript_无限递归栈溢出转失败(t *testing.T) {
	st, run := execSingleScript(t, scriptWithJSON("function f() { return f(); } return f();", 5000), "", Input{})
	rec := nodeRec(t, st, run.ID, "s1")
	if rec.Status != core.NodeStatusFailed || !strings.Contains(rec.Error, "栈溢出") {
		t.Fatalf("s1 = %s/%s，期望 failed/栈溢出", rec.Status, rec.Error)
	}
}

// ⑤ 输出大小护栏：序列化后 >64KB → 节点失败"输出过大"；接近上限放行。
func TestScript_输出超64KB拒绝(t *testing.T) {
	st, run := execSingleScript(t, scriptWithJSON(`return {s: 'x'.repeat(70000)};`, 5000), "", Input{})
	rec := nodeRec(t, st, run.ID, "s1")
	if rec.Status != core.NodeStatusFailed || !strings.Contains(rec.Error, "输出过大") {
		t.Fatalf("s1 = %s/%s，期望 failed/输出过大", rec.Status, rec.Error)
	}

	// 60KB 字符串（序列化后 <64KB）应成功。
	st2, run2 := execSingleScript(t, scriptWithJSON(`return {s: 'x'.repeat(60000)};`, 5000), "", Input{})
	rec2 := nodeRec(t, st2, run2.ID, "s1")
	if rec2.Status != core.NodeStatusSucceeded {
		t.Fatalf("60KB 输出应成功，实际 %s/%s", rec2.Status, rec2.Error)
	}
}

// ⑥ 编译缓存：同 source 两次执行只编译一次（内部计数断言）。
func TestScript_编译缓存命中(t *testing.T) {
	src := fmt.Sprintf("return {v: payload.n}; // cache-%d", time.Now().UnixNano())
	env := map[string]any{"payload": map[string]any{"n": 1}, "variables": map[string]string{},
		"params": map[string]any{}, "priority": "", "target": []core.Target{},
		"item": nil, "index": 0, "nodes": map[string]any{}}
	before := scriptCompiledTotal.Load()
	for i := 0; i < 2; i++ {
		prog, err := compileScript(src) // 第二次应命中缓存
		if err != nil {
			t.Fatalf("compileScript: %v", err)
		}
		out, err := runScript(context.Background(), prog, env, time.Second)
		if err != nil {
			t.Fatalf("runScript 第 %d 次: %v", i+1, err)
		}
		if m := out.(map[string]any); m["v"] != int64(1) {
			t.Fatalf("第 %d 次输出 = %v", i+1, out)
		}
	}
	if got := scriptCompiledTotal.Load() - before; got != 1 {
		t.Fatalf("同 source 两次执行编译了 %d 次，期望 1 次", got)
	}
	// 不同 source 各编译一次（唯一后缀：-count≥2 时避开上轮全局缓存）。
	before2 := scriptCompiledTotal.Load()
	tag := fmt.Sprintf("// u-%d", time.Now().UnixNano())
	for _, s := range []string{"return 1; " + tag, "return 2; " + tag} {
		if _, err := compileScript(s); err != nil {
			t.Fatalf("compileScript(%s): %v", s, err)
		}
	}
	if got := scriptCompiledTotal.Load() - before2; got != 2 {
		t.Fatalf("两个新 source 编译了 %d 次，期望 2 次", got)
	}
}

// ⑦ env 只读绑定：8 个绑定与表达式环境同形、可读；改写绑定/宿主数据 → 失败。
func TestScript_env只读绑定(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "t1", "type": "transform", "with": {"expr": "1"}},
	    {"id": "t2", "type": "script", "with": {"source": "return {v: 2};"}},
	    {"id": "s1", "type": "script", "with": {"source": "return {p: payload.items[0], v: variables.k, par: params.q, pri: priority, tg: target[0].id, it: item, ix: index, nt: nodes.t1, nv: nodes.t2.v, no: nodes.t2.output.v};"}}
	  ],
	  "edges": [{"from": "t1", "to": "t2"}, {"from": "t2", "to": "s1"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"items": []any{"a"}},
		Variables: map[string]string{"k": "v1"},
		Params:    map[string]any{"q": 2},
		Priority:  "high",
		Targets:   []core.Target{{Kind: "user", ID: "u1"}},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	out := outputMap(t, nodeRec(t, st, run.ID, "s1"))
	// nodes.t1 是 transform 裸值输出；nodes.t2 支持 <字段> 与 .output.<字段> 两种引用。
	want := map[string]any{"p": "a", "v": "v1", "par": float64(2), "pri": "high",
		"tg": "u1", "it": nil, "ix": float64(0), "nt": float64(1), "nv": float64(2), "no": float64(2)}
	for k, w := range want {
		if out[k] != w {
			t.Fatalf("绑定 %s = %v，期望 %v（全部 %v）", k, out[k], w, out)
		}
	}

	// 只读性：改写冻结绑定（严格模式 TypeError）→ 节点失败。
	st2, run2 := execSingleScript(t,
		scriptWithJSON("payload.x = 1; return {x: payload.x};", 2000), "", Input{})
	rec2 := nodeRec(t, st2, run2.ID, "s1")
	if rec2.Status != core.NodeStatusFailed {
		t.Fatalf("改写只读绑定应失败，实际 %s（%s）", rec2.Status, rec2.Error)
	}
}

// ⑧ loop body 中 item/index 生效（脚本可在 loop body 内，也可在顶层）。
func TestScript_loop体中item与index(t *testing.T) {
	st, _, r := newTestEnv(t)
	mustMessage(t, st, "msg-1")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["b1"], "maxIterations": 10}},
	    {"id": "b1", "type": "script", "with": {"source": "return {got: item, i: index};"}}
	  ],
	  "edges": []
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload: map[string]any{"items": []any{"a", "b"}},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID).Status; got != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s）", got, fetchRun(t, st, run.ID).Error)
	}
	want := map[int]map[string]any{
		0: {"got": "a", "i": float64(0)},
		1: {"got": "b", "i": float64(1)},
	}
	for i, w := range want {
		rec := bodyRec(t, st, run.ID, "b1", i)
		if rec.Status != core.NodeStatusSucceeded {
			t.Fatalf("b1 第 %d 次迭代状态 = %s（%s）", i, rec.Status, rec.Error)
		}
		out := outputMap(t, rec)
		for k, v := range w {
			if out[k] != v {
				t.Fatalf("b1 第 %d 次迭代 %s = %v，期望 %v（%v）", i, k, out[k], v, out)
			}
		}
	}
}

// ⑨ 并发执行不串：多 goroutine 同/异 source 并发执行，VM 与结果互不串扰（配合 -race）。
func TestScript_并发执行不串(t *testing.T) {
	const n = 8
	shared, err := compileScript(fmt.Sprintf("return {n: payload.n}; // conc-shared-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("compileScript: %v", err)
	}
	outs := make([]any, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			prog := shared
			if i%2 == 0 { // 一半走独立 source（并发编译 + 执行）
				p, cerr := compileScript(fmt.Sprintf("return {n: payload.n, s: payload.s}; // conc-%d-%d", i, time.Now().UnixNano()))
				if cerr != nil {
					errs[i] = cerr
					return
				}
				prog = p
			}
			env := map[string]any{"payload": map[string]any{"n": i, "s": strings.Repeat("x", i+1)},
				"variables": map[string]string{}, "params": map[string]any{}, "priority": "",
				"target": []core.Target{}, "item": nil, "index": 0, "nodes": map[string]any{}}
			outs[i], errs[i] = runScript(context.Background(), prog, env, 2*time.Second)
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d: %v", i, errs[i])
		}
		m, ok := outs[i].(map[string]any)
		if !ok || m["n"] != int64(i) {
			t.Fatalf("goroutine %d 输出 = %v，期望 n=%d", i, outs[i], i)
		}
	}
}

// ⑩ 超时解析表：缺省 2s、硬顶 30s、limits.maxScriptMs 只收紧不放宽。
func TestScript_timeout解析(t *testing.T) {
	cases := []struct {
		withMs, limitMs int
		want            time.Duration
	}{
		{0, 0, 2 * time.Second},             // 缺省 2s
		{500, 0, 500 * time.Millisecond},    // 节点自定义
		{0, 500, 500 * time.Millisecond},    // limits 收紧低于缺省
		{3000, 500, 500 * time.Millisecond}, // limits 收紧节点值
		{3000, 10000, 3 * time.Second},      // limits 不收紧
		{40000, 0, 30 * time.Second},        // 硬顶 30s
		{100, 60000, 100 * time.Millisecond},
	}
	for _, tc := range cases {
		if got := scriptTimeout(tc.withMs, tc.limitMs); got != tc.want {
			t.Fatalf("scriptTimeout(%d,%d) = %v，期望 %v", tc.withMs, tc.limitMs, got, tc.want)
		}
	}
}

// ⑪ Validate：编译检查提前到保存期；timeout_ms/maxScriptMs 非法 400；
// script 不在 loop body 也合法。
func TestValidate_脚本节点(t *testing.T) {
	build := func(withJSON, limitsJSON string) core.PipelineSpec {
		if limitsJSON == "" {
			limitsJSON = "{}"
		}
		return mustSpec(t, `{"trigger":{"type":"api"},"limits":`+limitsJSON+`,
		  "nodes":[{"id":"s1","type":"script","with":`+withJSON+`}],"edges":[]}`)
	}
	// 合法（不在 loop body）。
	if err := Validate(build(scriptWithJSON("return {a: 1};", 2000), "")); err != nil {
		t.Fatalf("合法脚本应通过: %v", err)
	}
	// 合法（loop body 内）。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["b1"]}},
	    {"id": "b1", "type": "script", "with": {"source": "return {it: item};"}}
	  ], "edges": []}`)
	if err := Validate(spec); err != nil {
		t.Fatalf("loop body 内脚本应通过: %v", err)
	}
	cases := []struct {
		name, withJSON, limitsJSON, wantErr string
	}{
		{"缺少 with.source", `{"timeout_ms": 100}`, "", "缺少 with.source"},
		{"source 空白", `{"source": "   "}`, "", "缺少 with.source"},
		{"语法错误提前拦截", scriptWithJSON("return {{{", 100), "", "编译失败"},
		{"timeout_ms 为负", scriptWithJSON("return 1;", -1), "", "timeout_ms 非法"},
		{"timeout_ms 超上限", scriptWithJSON("return 1;", maxScriptTimeoutMs+1), "", "timeout_ms 非法"},
		{"maxScriptMs 为负", scriptWithJSON("return 1;", 100), `{"maxScriptMs": -1}`, "limits.maxScriptMs"},
		{"maxScriptMs 超上限", scriptWithJSON("return 1;", 100), `{"maxScriptMs": 30001}`, "limits.maxScriptMs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(build(tc.withJSON, tc.limitsJSON))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("期望错误含 %q，实际 %v", tc.wantErr, err)
			}
		})
	}
}
