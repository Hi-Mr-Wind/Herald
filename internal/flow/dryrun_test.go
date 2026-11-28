package flow

import (
	"context"
	"strings"
	"testing"
)

// ⑧ DryRun 输出预览含 WouldSend；不落库、不真实投递。
func TestDryRun_预览与WouldSend(t *testing.T) {
	st, reg, _ := newTestEnv(t)
	mustChannel(t, st, "ch1", "test-provider")
	mustChannel(t, st, "ch2", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "c1", "type": "condition", "with": {"expr": "payload.on == true"}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch2"}},
	    {"id": "tpl", "type": "template", "with": {"template": "hi {{ payload.name }}"}}
	  ],
	  "edges": [
	    {"from": "c1", "to": "s1", "when": "true"},
	    {"from": "c1", "to": "s2", "when": "false"},
	    {"from": "s1", "to": "tpl"}
	  ]
	}`)

	preview, err := DryRun(context.Background(), st, reg, spec, Input{
		Payload: map[string]any{"on": true, "name": "世界"},
	})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	if len(preview.Nodes) != 4 {
		t.Fatalf("预览节点数 = %d，期望 4", len(preview.Nodes))
	}
	byID := map[string]NodePreview{}
	for _, np := range preview.Nodes {
		byID[np.ID] = np
	}

	// condition 真分支。
	if np := byID["c1"]; np.Type != "condition" || np.Status != "succeeded" {
		t.Fatalf("c1 预览 = %+v", np)
	} else if !strings.Contains(np.OutputPreview, "result") {
		t.Fatalf("c1 OutputPreview = %q", np.OutputPreview)
	}

	// s1 将投递 ch1；s2 跳过、无 WouldSend。
	if np := byID["s1"]; np.Status != "succeeded" || len(np.WouldSend) != 1 || np.WouldSend[0] != "ch1" {
		t.Fatalf("s1 预览 = %+v", np)
	}
	if np := byID["s2"]; np.Status != "skipped" || len(np.WouldSend) != 0 {
		t.Fatalf("s2 预览 = %+v", np)
	}

	// template 渲染进预览。
	if np := byID["tpl"]; np.Status != "succeeded" || !strings.Contains(np.OutputPreview, "世界") {
		t.Fatalf("tpl 预览 = %+v", np)
	}

	// 不落库：无运行、无投递。
	if runs, err := st.ListRuns(context.Background(), "", 10); err != nil || len(runs) != 0 {
		t.Fatalf("干跑不应落库: %v %v", runs, err)
	}
}

// DryRun 的 loop/maxIterations 失败以预览呈现，不返回 error。
func TestDryRun_loop超限预览(t *testing.T) {
	st, reg, _ := newTestEnv(t)
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"over": "payload.items", "body": ["b1"], "maxIterations": 1}},
	    {"id": "b1", "type": "transform", "with": {"expr": "item"}}
	  ],
	  "edges": []
	}`)
	preview, err := DryRun(context.Background(), st, reg, spec, Input{
		Payload: map[string]any{"items": []any{"a", "b"}},
	})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	var l1 NodePreview
	for _, np := range preview.Nodes {
		if np.ID == "l1" {
			l1 = np
		}
	}
	if l1.Status != "failed" || !strings.Contains(l1.Error, "超过最大迭代次数") {
		t.Fatalf("l1 预览 = %+v", l1)
	}
}

// DryRun 对未实现/坏表达式照 Validate 拒绝。
func TestDryRun_校验拒绝(t *testing.T) {
	st, reg, _ := newTestEnv(t)
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "x", "type": "ai.summarize", "with": {"input": "x"}}],
	  "edges": []
	}`)
	if _, err := DryRun(context.Background(), st, reg, spec, Input{}); err == nil {
		t.Fatal("未实现节点应拒绝")
	}
}

// run.Spec 兼容 DSL 顶层文档包裹（{"apiVersion":...,"spec":{...}}）。
func TestDecodeSpec_包裹兼容(t *testing.T) {
	wrapped := []byte(`{"apiVersion":"herald/v1alpha1","kind":"Pipeline","spec":{
	  "trigger":{"type":"api"},
	  "nodes":[{"id":"t1","type":"transform","with":{"expr":"1"}}],
	  "edges":[]}}`)
	spec, err := decodeSpec(wrapped)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Nodes) != 1 || spec.Nodes[0].ID != "t1" {
		t.Fatalf("包裹解出 spec = %+v", spec)
	}

	bare := []byte(`{"trigger":{"type":"api"},"nodes":[{"id":"t1","type":"transform","with":{"expr":"1"}}],"edges":[]}`)
	spec, err = decodeSpec(bare)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Nodes) != 1 {
		t.Fatalf("裸 spec 解析 = %+v", spec)
	}
}

// DryRunWith：把 send 模拟成失败，error 边与兜底链应按真实语义推演。
func TestDryRunWith_模拟失败走error分支(t *testing.T) {
	st, reg, _ := newTestEnv(t)
	mustChannel(t, st, "ch1", "test-provider")
	mustChannel(t, st, "ch2", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "send", "with": {"channel": "ch1", "await": true}},
	    {"id": "eh", "type": "error-handler"},
	    {"id": "s2", "type": "send", "with": {"channel": "ch2"}}
	  ],
	  "edges": [
	    {"from": "s1", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "s2"}
	  ]
	}`)

	preview, err := DryRunWith(context.Background(), st, reg, spec, DryRunOptions{
		Overrides: map[string]NodeOverride{
			"s1": {Mode: "fail", Error: "模拟渠道不可用"},
		},
	})
	if err != nil {
		t.Fatalf("DryRunWith: %v", err)
	}
	byID := map[string]NodePreview{}
	for _, np := range preview.Nodes {
		byID[np.ID] = np
	}
	if np := byID["s1"]; np.Status != "failed" || !strings.Contains(np.Error, "模拟渠道不可用") || np.Simulated != "fail" {
		t.Fatalf("s1 应失败且标记模拟: %+v", np)
	}
	if len(byID["s1"].WouldSend) != 0 {
		t.Fatalf("模拟失败不应登记 WouldSend: %+v", byID["s1"])
	}
	if np := byID["eh"]; np.Status != "succeeded" {
		t.Fatalf("兜底接线点应执行: %+v", np)
	}
	if np := byID["s2"]; np.Status != "succeeded" || len(np.WouldSend) != 1 || np.WouldSend[0] != "ch2" {
		t.Fatalf("兜底渠道应推演投递: %+v", np)
	}
}

// DryRunWith：模拟成功 + 自定义输出可驱动 condition 分支（true/false 都能验）。
func TestDryRunWith_模拟输出驱动条件分支(t *testing.T) {
	st, reg, _ := newTestEnv(t)
	mustChannel(t, st, "ch1", "test-provider")
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "c1", "type": "condition", "with": {"expr": "payload.on == true"}},
	    {"id": "s1", "type": "send", "with": {"channel": "ch1"}},
	    {"id": "s2", "type": "send", "with": {"channel": "ch1"}}
	  ],
	  "edges": [
	    {"from": "c1", "to": "s1", "when": "true"},
	    {"from": "c1", "to": "s2", "when": "false"}
	  ]
	}`)

	preview, err := DryRunWith(context.Background(), st, reg, spec, DryRunOptions{
		Input: Input{Payload: map[string]any{"on": true}},
		Overrides: map[string]NodeOverride{
			"c1": {Mode: "success", Output: []byte(`{"result": false}`)},
		},
	})
	if err != nil {
		t.Fatalf("DryRunWith: %v", err)
	}
	byID := map[string]NodePreview{}
	for _, np := range preview.Nodes {
		byID[np.ID] = np
	}
	if np := byID["c1"]; np.Status != "succeeded" || np.Simulated != "success" {
		t.Fatalf("c1 应模拟成功: %+v", np)
	}
	if np := byID["s1"]; np.Status != "skipped" {
		t.Fatalf("true 分支应跳过: %+v", np)
	}
	if np := byID["s2"]; np.Status != "succeeded" {
		t.Fatalf("false 分支应执行: %+v", np)
	}
}

// 模拟注入的节点必须存在、模式必须合法。
func TestDryRunWith_模拟注入校验(t *testing.T) {
	st, reg, _ := newTestEnv(t)
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "t1", "type": "transform", "with": {"expr": "1"}}],
	  "edges": []
	}`)
	if _, err := DryRunWith(context.Background(), st, reg, spec, DryRunOptions{
		Overrides: map[string]NodeOverride{"nope": {Mode: "fail"}},
	}); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("未知节点应报错: %v", err)
	}
	if _, err := DryRunWith(context.Background(), st, reg, spec, DryRunOptions{
		Overrides: map[string]NodeOverride{"t1": {Mode: "explode"}},
	}); err == nil || !strings.Contains(err.Error(), "非法") {
		t.Fatalf("非法模式应报错: %v", err)
	}
}
