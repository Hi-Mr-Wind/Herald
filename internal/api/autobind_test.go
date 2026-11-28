package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// 工作流 send 节点引用的渠道自动绑定到路由 channel_ids（显示与运行一致）。
func TestRoute_工作流渠道自动绑定(t *testing.T) {
	h := newHarness(t, "")
	post := func(path string, body any) (int, map[string]any) { return postJSON(t, h, path, body) }

	for _, id := range []string{"ch-a", "ch-b"} {
		post("/v1/admin/channels", map[string]any{
			"id": id, "provider_id": "webhook-test", "name": id,
			"config": map[string]any{"endpoint": "http://example.invalid"},
		})
	}

	// channel_ids 只给 ch-a，但 send 节点引用 ch-b → 保存后应并入 ch-b。
	wf := map[string]any{
		"apiVersion": "herald/v1alpha1", "kind": "Pipeline",
		"spec": map[string]any{
			"trigger": map[string]any{"type": "api"},
			"nodes": []map[string]any{
				{"id": "f1", "type": "fanout"},
				{"id": "s1", "type": "send", "with": map[string]any{"channel": "ch-a", "await": false}},
				{"id": "s2", "type": "send", "with": map[string]any{"channel": "ch-b", "await": false}},
			},
			"edges": []map[string]any{
				{"from": "f1", "to": "s1"}, {"from": "f1", "to": "s2"},
			},
		},
	}
	code, out := post("/v1/admin/routes", map[string]any{
		"id": "r-bind", "name": "自动绑定", "channel_ids": []string{"ch-a"}, "workflow": wf,
	})
	if code != http.StatusCreated {
		t.Fatalf("建路由: %d %v", code, out)
	}
	ids := map[string]bool{}
	for _, v := range out["channel_ids"].([]any) {
		ids[v.(string)] = true
	}
	if !ids["ch-a"] || !ids["ch-b"] {
		t.Fatalf("channel_ids 应含 send 节点引用的 ch-a 与 ch-b: %v", out["channel_ids"])
	}

	// send 引用不存在的渠道 → 400（自动绑定后也过存在性校验）。
	wfBad := json.RawMessage(`{"apiVersion":"herald/v1alpha1","kind":"Pipeline","spec":{"trigger":{"type":"api"},"nodes":[{"id":"s1","type":"send","with":{"channel":"ch-不存在"}}],"edges":[]}}`)
	if code, _ := post("/v1/admin/routes", map[string]any{
		"id": "r-bind-bad", "name": "坏", "workflow": wfBad,
	}); code != http.StatusBadRequest {
		t.Fatalf("引用不存在渠道应 400")
	}

	// 回归：新建空工作流（无 send 节点、channel_ids 为空）应放行 ——
	// "提供 workflow"即允许编辑中间态（渠道自动绑定改动曾收紧误伤）。
	wfEmpty := json.RawMessage(`{"apiVersion":"herald/v1alpha1","kind":"Pipeline","metadata":{"id":"r-new"},"spec":{"trigger":{"type":"api"},"nodes":[{"id":"start","type":"transform","with":{"expr":"payload"}}],"edges":[]}}`)
	if code, out := post("/v1/admin/routes", map[string]any{
		"id": "r-new", "name": "新建空工作流", "strategy": "fanout",
		"workflow": wfEmpty, "channel_ids": []string{},
	}); code != http.StatusCreated {
		t.Fatalf("空工作流应 201，实际 %d %v", code, out)
	}
}
