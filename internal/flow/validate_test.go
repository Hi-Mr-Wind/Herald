package flow

import (
	"strconv"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/core"
)

// validSpecs 覆盖各已实现类型的正样本。
func TestValidate_合法规格(t *testing.T) {
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "params": [{"name": "severity", "type": "string", "default": "P2"}],
	  "nodes": [
	    {"id": "c1", "type": "condition", "with": {"expr": "params.severity == 'P1'"}},
	    {"id": "sw", "type": "switch", "with": {"expr": "payload.kind"}},
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["b1", "b2"], "as": "item"}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}},
	    {"id": "b2", "type": "template", "with": {"template": "hi {{ item }} {{ index }}"}},
	    {"id": "t1", "type": "transform", "with": {"expr": "payload.x"}},
	    {"id": "tpl", "type": "template", "with": {"template": "hello {{ payload.name | upper }}"}},
	    {"id": "d1", "type": "delay", "with": {"duration": "5m"}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "fo", "type": "fanout"},
	    {"id": "mg", "type": "merge"},
	    {"id": "eh", "type": "error-handler"}
	  ],
	  "edges": [
	    {"from": "c1", "to": "sw", "when": "true"},
	    {"from": "c1", "to": "eh", "when": "error"},
	    {"from": "sw", "to": "l1", "when": "a"},
	    {"from": "sw", "to": "t1", "when": "default"},
	    {"from": "l1", "to": "tpl", "when": "done"},
	    {"from": "tpl", "to": "d1"},
	    {"from": "d1", "to": "s1"},
	    {"from": "s1", "to": "fo"},
	    {"from": "fo", "to": "mg"},
	    {"from": "eh", "to": "mg"}
	  ],
	  "limits": {"maxLoopIterations": 50, "deadline": "10m"}
	}`)
	if err := Validate(spec); err != nil {
		t.Fatalf("合法规格被拒: %v", err)
	}
}

// TestValidate_未实现节点类型：ai.*、script、subflow、wait-ack 明确报"未实现"。
func TestValidate_未实现节点类型(t *testing.T) {
	// script 已实现（见 script_test.go / DSL §3「script 节点」），不再属于未实现类型。
	cases := []string{"ai.summarize", "ai.translate", "ai.classify", "ai.generate", "subflow", "wait-ack", "frobnicate"}
	for _, tp := range cases {
		spec := mustSpec(t, `{"trigger":{"type":"api"},"nodes":[{"id":"x","type":"`+tp+`"}],"edges":[]}`)
		err := Validate(spec)
		if err == nil {
			t.Fatalf("节点类型 %s 应被拒绝", tp)
		}
		if !strings.Contains(err.Error(), "未实现") {
			t.Fatalf("节点类型 %s 错误应含\"未实现\"，得到: %v", tp, err)
		}
	}
}

// TestValidate_表达式错误：坏表达式必须在编译期报错。
func TestValidate_坏表达式(t *testing.T) {
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "c1", "type": "condition", "with": {"expr": "payload.["}}],
	  "edges": []
	}`)
	err := Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "编译失败") {
		t.Fatalf("坏表达式应报编译失败，得到: %v", err)
	}
}

// TestValidate_动态类型语义：编译期放行一切变量引用（payload/item/自定义绑定名
// 都是动态 JSON 值，静态类型检查只会误伤 —— 如 item > 1 曾被当"未知类型"拒绝）；
// 语法错误仍被拦截（上一用例）。拼错的变量名在运行期报错。
func TestValidate_未知变量(t *testing.T) {
	for _, exprSrc := range []string{
		"no_such_var + 1",  // 未知名字放行（运行期才有值语义）
		"item > 1",         // 循环变量比较（曾被类型检查误拒）
		`item.name == "x"`, // 循环变量字段访问
		`item.a.b[0] > 0`,  // 深层访问
	} {
		spec := mustSpec(t, `{
		  "trigger": {"type": "api"},
		  "nodes": [
		    {"id": "l1", "type": "loop", "with": {"over": "[1]", "body": ["t1"]}},
		    {"id": "t1", "type": "transform", "with": {"expr": `+strconv.Quote(exprSrc)+`}}
		  ],
		  "edges": [
		    {"from": "l1", "to": "t1", "when": "body"},
		    {"from": "t1", "to": "l1", "when": "body"}
		  ]
		}`)
		if err := Validate(spec); err != nil {
			t.Fatalf("表达式 %q 应放行编译（动态类型），得到: %v", exprSrc, err)
		}
	}
}

// TestValidate_孤岛节点。
func TestValidate_孤岛节点(t *testing.T) {
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "a", "type": "transform", "with": {"expr": "1"}},
	    {"id": "b", "type": "transform", "with": {"expr": "2"}},
	    {"id": "c", "type": "transform", "with": {"expr": "3"}}
	  ],
	  "edges": [{"from": "a", "to": "b"}]
	}`)
	err := Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "孤岛") || !strings.Contains(err.Error(), "c") {
		t.Fatalf("孤岛节点 c 应被拒绝，得到: %v", err)
	}
}

// TestValidate_环。
func TestValidate_环(t *testing.T) {
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "a", "type": "transform", "with": {"expr": "1"}},
	    {"id": "b", "type": "transform", "with": {"expr": "2"}}
	  ],
	  "edges": [{"from": "a", "to": "b"}, {"from": "b", "to": "a"}]
	}`)
	err := Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "环") {
		t.Fatalf("环应被拒绝，得到: %v", err)
	}
}

// TestValidate_loop引用与闭包。
func TestValidate_loop引用错误(t *testing.T) {
	// body 引用不存在的节点。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["ghost"]}}
	  ],
	  "edges": []
	}`)
	err := Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "引用不存在") {
		t.Fatalf("loop body 引用不存在节点应被拒绝，得到: %v", err)
	}

	// body 未闭合：body 成员有来自 body 外节点的入边。
	spec = mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "x", "type": "transform", "with": {"expr": "1"}},
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["b1"]}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}}
	  ],
	  "edges": [{"from": "x", "to": "b1"}]
	}`)
	err = Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "未闭合") {
		t.Fatalf("loop body 跨界入边应被拒绝，得到: %v", err)
	}

	// 嵌套 loop 未实现。
	spec = mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["l2"]}},
	    {"id": "l2", "type": "loop", "with": {"over": "payload.items", "body": ["b1"]}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}}
	  ],
	  "edges": []
	}`)
	err = Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "嵌套 loop") {
		t.Fatalf("嵌套 loop 应报未实现，得到: %v", err)
	}
}

// TestValidate_边标签。
func TestValidate_边标签(t *testing.T) {
	// condition 出边必须标注 true/false。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "c1", "type": "condition", "with": {"expr": "true"}},
	    {"id": "t1", "type": "transform", "with": {"expr": "1"}}
	  ],
	  "edges": [{"from": "c1", "to": "t1"}]
	}`)
	err := Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "标签") {
		t.Fatalf("condition 空标签应被拒绝，得到: %v", err)
	}

	// error 边必须指向 error-handler。
	spec = mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "t1", "type": "transform", "with": {"expr": "1"}},
	    {"id": "t2", "type": "transform", "with": {"expr": "2"}}
	  ],
	  "edges": [{"from": "t1", "to": "t2", "when": "error"}]
	}`)
	err = Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "error-handler") {
		t.Fatalf("error 边指向非 error-handler 应被拒绝，得到: %v", err)
	}

	// 端点不存在。
	spec = mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "t1", "type": "transform", "with": {"expr": "1"}}],
	  "edges": [{"from": "t1", "to": "nope"}]
	}`)
	err = Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("边端点不存在应被拒绝，得到: %v", err)
	}
}

// TestValidate_send与limits。
func TestValidate_send与limits(t *testing.T) {
	// send 缺 channel。
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "s1", "type": "send", "with": {}}],
	  "edges": []
	}`)
	err := Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "channel") {
		t.Fatalf("send 缺 channel 应被拒绝，得到: %v", err)
	}

	// limits.deadline 不可解析。
	spec = mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "s1", "type": "send", "with": {"channel": "ch1"}}],
	  "edges": [],
	  "limits": {"deadline": "nope"}
	}`)
	err = Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("坏 deadline 应被拒绝，得到: %v", err)
	}

	// limits.maxLoopIterations 为负。
	spec = mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "s1", "type": "send", "with": {"channel": "ch1"}}],
	  "edges": [],
	  "limits": {"maxLoopIterations": -1}
	}`)
	if err := Validate(spec); err == nil {
		t.Fatal("负 maxLoopIterations 应被拒绝")
	}

	// nodes 不能为空。
	spec = core.PipelineSpec{Trigger: core.TriggerSpec{Type: "api"}}
	if err := Validate(spec); err == nil {
		t.Fatal("空 nodes 应被拒绝")
	}

	// 节点 id 重复。
	spec = mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "a", "type": "transform", "with": {"expr": "1"}},
	    {"id": "a", "type": "transform", "with": {"expr": "2"}}
	  ],
	  "edges": []
	}`)
	err = Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("重复节点 id 应被拒绝，得到: %v", err)
	}

	// 触发器类型非法。
	spec = mustSpec(t, `{
	  "trigger": {"type": "bogus"},
	  "nodes": [{"id": "a", "type": "transform", "with": {"expr": "1"}}],
	  "edges": []
	}`)
	err = Validate(spec)
	if err == nil || !strings.Contains(err.Error(), "触发器") {
		t.Fatalf("非法触发器类型应被拒绝，得到: %v", err)
	}
}
