package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// AI 生成工作流端点（POST /v1/admin/workflows/generate）：
// 400（空描述）/ 规则引擎生成 / use_llm 未配置降级 / 路由绑定渠道槽位 /
// LLM 正常 / LLM 产出坏 DSL → 502 / llm_api_key 打码与回传保护。

const apiGoodDSL = `{"apiVersion":"herald/v1alpha1","kind":"Pipeline","metadata":{"name":"LLM"},"spec":{"trigger":{"type":"api"},"nodes":[{"id":"s1","type":"send","name":"发送","with":{"channel":"ch-1","await":false}}],"edges":[]}}`

const apiBadDSL = `{"apiVersion":"herald/v1alpha1","kind":"Pipeline","metadata":{"name":"坏"},"spec":{"trigger":{"type":"api"},"nodes":[],"edges":[]}}`

// fakeChat 是 OpenAI 兼容假后端：回放 content 序列并记录收到的鉴权头。
type fakeChat struct {
	mu     sync.Mutex
	auths  []string
	script []string
	ts     *httptest.Server
}

func newFakeChat(t *testing.T, script ...string) *fakeChat {
	t.Helper()
	f := &fakeChat{script: script}
	f.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		idx := len(f.auths) - 1
		f.mu.Unlock()
		content := script[len(script)-1]
		if idx < len(script) {
			content = script[idx]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": content}}},
		})
	}))
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakeChat) lastAuth() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.auths) == 0 {
		return ""
	}
	return f.auths[len(f.auths)-1]
}

func TestGenerateWorkflow_描述为空400(t *testing.T) {
	h := newHarness(t, "")
	for _, body := range []map[string]any{
		{"description": ""},
		{"description": "   "},
		{},
	} {
		resp, out := h.do(t, "POST", "/v1/admin/workflows/generate", body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("空描述应 400，实际 %d %v", resp.StatusCode, out)
		}
	}
}

func TestGenerateWorkflow_规则引擎生成(t *testing.T) {
	h := newHarness(t, "")
	resp, out := h.do(t, "POST", "/v1/admin/workflows/generate", map[string]any{
		"description": "钉钉发送失败就重发邮件并告警",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("生成应 200，实际 %d %v", resp.StatusCode, out)
	}
	if out["source"] != "rules" {
		t.Fatalf("source = %v, want rules", out["source"])
	}
	wf, _ := out["workflow"].(map[string]any)
	spec, _ := wf["spec"].(map[string]any)
	nodes, _ := spec["nodes"].([]any)
	if len(nodes) < 3 {
		t.Fatalf("失败兜底应 ≥3 节点，实际 %v", spec["nodes"])
	}
	notes, _ := out["notes"].([]any)
	if len(notes) == 0 {
		t.Fatal("notes 不能为空")
	}

	// 生成的 DSL 应过官方校验端点（交叉验证）。
	resp2, out2 := h.do(t, "POST", "/v1/admin/workflow/validate", map[string]any{"workflow": wf})
	if resp2.StatusCode != http.StatusOK || out2["valid"] != true {
		t.Fatalf("生成 DSL 应过 validate 端点: %d %v", resp2.StatusCode, out2)
	}
}

func TestGenerateWorkflow_useLLM未配置降级(t *testing.T) {
	h := newHarness(t, "")
	resp, out := h.do(t, "POST", "/v1/admin/workflows/generate", map[string]any{
		"description": "把消息广播到所有渠道",
		"use_llm":     true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("未配置 LLM 应 200 降级，实际 %d %v", resp.StatusCode, out)
	}
	if out["source"] != "rules" {
		t.Fatalf("降级应 source=rules，实际 %v", out["source"])
	}
	notes, _ := out["notes"].([]any)
	joined := ""
	for _, n := range notes {
		joined += n.(string) + "\n"
	}
	if !strings.Contains(joined, "LLM 未配置") || !strings.Contains(joined, "降级") {
		t.Fatalf("notes 应说明降级: %s", joined)
	}
}

func TestGenerateWorkflow_路由绑定渠道槽位(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t) // ch-main + r-main（绑定 ch-main）
	for _, id := range []string{"ch-b"} {
		if resp, _ := h.do(t, "POST", "/v1/admin/channels", map[string]any{
			"id": id, "provider_id": "webhook-test", "name": id,
			"config": map[string]any{"endpoint": "http://example.invalid"},
		}); resp.StatusCode != http.StatusCreated {
			t.Fatalf("建渠道 %s", id)
		}
	}
	if resp, _ := h.do(t, "POST", "/v1/admin/routes", map[string]any{
		"id": "r-gen", "name": "生成路由", "channel_ids": []string{"ch-main", "ch-b"},
	}); resp.StatusCode != http.StatusCreated {
		t.Fatal("建路由")
	}

	resp, out := h.do(t, "POST", "/v1/admin/workflows/generate", map[string]any{
		"description": "广播到所有渠道",
		"route_id":    "r-gen",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("绑定路由生成应 200，实际 %d %v", resp.StatusCode, out)
	}
	wf := out["workflow"].(map[string]any)
	spec := wf["spec"].(map[string]any)
	found := map[string]bool{}
	for _, raw := range spec["nodes"].([]any) {
		n := raw.(map[string]any)
		if n["type"] != "send" {
			continue
		}
		w, _ := n["with"].(map[string]any)
		found[w["channel"].(string)] = true
	}
	if !found["ch-main"] || !found["ch-b"] {
		t.Fatalf("路由绑定渠道应填充进 send 节点: %v", found)
	}

	// 未知路由 → 404。
	resp2, _ := h.do(t, "POST", "/v1/admin/workflows/generate", map[string]any{
		"description": "广播", "route_id": "r-不存在",
	})
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("未知路由应 404，实际 %d", resp2.StatusCode)
	}
}

// setLLMSettings 配置 LLM 设置键（base_url 指向假后端）。
func setLLMSettings(t *testing.T, h *harness, baseURL, key, model string) {
	t.Helper()
	resp, out := h.do(t, "PUT", "/v1/admin/settings", map[string]any{"settings": []any{
		map[string]any{"key": "llm_base_url", "value": baseURL},
		map[string]any{"key": "llm_api_key", "value": key},
		map[string]any{"key": "llm_model", "value": model},
	}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("设置 LLM 键: %d %v", resp.StatusCode, out)
	}
}

func TestGenerateWorkflow_LLM正常(t *testing.T) {
	h := newHarness(t, "")
	fake := newFakeChat(t, apiGoodDSL)
	setLLMSettings(t, h, fake.ts.URL+"/v1", "sk-secret-12345678", "fake-model")

	resp, out := h.do(t, "POST", "/v1/admin/workflows/generate", map[string]any{
		"description": "发个通知",
		"use_llm":     true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("LLM 生成应 200，实际 %d %v", resp.StatusCode, out)
	}
	if out["source"] != "llm" {
		t.Fatalf("source = %v, want llm", out["source"])
	}
	wf := out["workflow"].(map[string]any)
	if wf["spec"] == nil {
		t.Fatalf("workflow 应含 spec: %v", wf)
	}
	if fake.lastAuth() != "Bearer sk-secret-12345678" {
		t.Fatalf("LLM 请求鉴权头 = %q", fake.lastAuth())
	}
}

func TestGenerateWorkflow_LLM坏DSL两次502(t *testing.T) {
	h := newHarness(t, "")
	fake := newFakeChat(t, apiBadDSL, apiBadDSL)
	setLLMSettings(t, h, fake.ts.URL+"/v1", "", "fake-model")

	resp, out := h.do(t, "POST", "/v1/admin/workflows/generate", map[string]any{
		"description": "发个通知",
		"use_llm":     true,
	})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("LLM 两次坏 DSL 应 502，实际 %d %v", resp.StatusCode, out)
	}
	errText, _ := out["error"].(string)
	if !strings.Contains(errText, "未通过校验") {
		t.Fatalf("错误应回传校验失败原因: %s", errText)
	}
}

// 生成过程 SSE：progress 事件覆盖意图/构建/校验，最后 result 收尾。
func TestGenerateWorkflowStream_过程事件(t *testing.T) {
	h := newHarness(t, "")
	body, _ := json.Marshal(map[string]any{
		"description": "钉钉发送失败就重发邮件并告警",
	})
	req, err := http.NewRequest("POST", h.ts.URL+"/v1/admin/workflows/generate/stream", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("流式生成应 200，实际 %d %s", resp.StatusCode, raw)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		"event: progress",
		"event: result", "\"source\":\"rules\"",
		"命中意图规则", "校验通过",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("SSE 应包含 %q:\n%s", want, text)
		}
	}
}

// 干跑 node_overrides：把 send 模拟成失败，验证 error 边与兜底链被真实推演。
func TestDryRun_节点模拟失败走兜底(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t)
	workflow := json.RawMessage(`{
	  "apiVersion":"herald/v1alpha1","kind":"Pipeline",
	  "spec":{"trigger":{"type":"api"},
	    "nodes":[
	      {"id":"s1","type":"send","with":{"channel":"ch-main","await":true}},
	      {"id":"eh","type":"error-handler"},
	      {"id":"s2","type":"send","with":{"channel":"ch-main"}}
	    ],
	    "edges":[{"from":"s1","to":"eh","when":"error"},{"from":"eh","to":"s2"}]
	  }
	}`)
	if resp, out := h.do(t, "POST", "/v1/admin/routes", map[string]any{
		"id": "r-over", "name": "模拟干跑", "workflow": workflow,
	}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("建路由: %d %v", resp.StatusCode, out)
	}

	resp, out := h.do(t, "POST", "/v1/admin/routes/r-over/dry-run", map[string]any{
		"node_overrides": map[string]any{
			"s1": map[string]any{"mode": "fail", "error": "模拟故障"},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("模拟干跑应 200: %d %v", resp.StatusCode, out)
	}
	byID := map[string]map[string]any{}
	for _, raw := range out["nodes"].([]any) {
		n := raw.(map[string]any)
		byID[n["id"].(string)] = n
	}
	if n := byID["s1"]; n["status"] != "failed" || n["simulated"] != "fail" || !strings.Contains(n["error"].(string), "模拟故障") {
		t.Fatalf("s1 应标记模拟失败: %v", n)
	}
	if n := byID["eh"]; n["status"] != "succeeded" {
		t.Fatalf("error-handler 应执行: %v", n)
	}
	if n := byID["s2"]; n["status"] != "succeeded" {
		t.Fatalf("兜底渠道应执行: %v", n)
	}

	// 未知节点 → 400。
	resp, _ = h.do(t, "POST", "/v1/admin/routes/r-over/dry-run", map[string]any{
		"node_overrides": map[string]any{"nope": map[string]any{"mode": "fail"}},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("未知模拟节点应 400，实际 %d", resp.StatusCode)
	}
}

func TestSettings_LLMAPIKey打码与回传保护(t *testing.T) {
	h := newHarness(t, "")
	fake := newFakeChat(t, apiGoodDSL)
	setLLMSettings(t, h, fake.ts.URL+"/v1", "sk-secret-12345678", "fake-model")

	// GET 打码显示：不泄露明文，保留末 4 位。
	settings := func() map[string]string {
		resp, out := h.do(t, "GET", "/v1/admin/settings", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("查设置 = %d", resp.StatusCode)
		}
		got := map[string]string{}
		for _, e := range out["settings"].([]any) {
			m := e.(map[string]any)
			got[m["key"].(string)] = m["value"].(string)
		}
		return got
	}
	got := settings()
	if v := got["llm_api_key"]; v != "****5678" {
		t.Fatalf("llm_api_key 应打码为 ****5678，实际 %q", v)
	}
	if strings.Contains(got["llm_api_key"], "secret") {
		t.Fatalf("打码值不应含明文: %q", got["llm_api_key"])
	}
	if got["llm_base_url"] == "" || got["llm_model"] != "fake-model" {
		t.Fatalf("llm_base_url/llm_model 应原样可见: %v", got)
	}

	// 打码回传保护：前端把打码值原样 PUT 回来不应覆盖真实 Key。
	if resp, out := h.do(t, "PUT", "/v1/admin/settings", map[string]any{"settings": []any{
		map[string]any{"key": "llm_api_key", "value": "****5678"},
	}}); resp.StatusCode != http.StatusOK {
		t.Fatalf("打码值回传应 200: %v", out)
	}
	if v := settings()["llm_api_key"]; v != "****5678" {
		t.Fatalf("打码回传后显示应不变: %q", v)
	}
	// 行为级验证：真实 Key 未被覆盖（LLM 请求仍带原 Key）。
	resp, out := h.do(t, "POST", "/v1/admin/workflows/generate", map[string]any{
		"description": "发个通知", "use_llm": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("生成应 200: %d %v", resp.StatusCode, out)
	}
	if fake.lastAuth() != "Bearer sk-secret-12345678" {
		t.Fatalf("打码回传不应覆盖真实 Key，实际鉴权头 %q", fake.lastAuth())
	}

	// 真实新值可以正常更新。
	setLLMSettings(t, h, fake.ts.URL+"/v1", "sk-new-key-87654321", "fake-model")
	if v := settings()["llm_api_key"]; v != "****4321" {
		t.Fatalf("新 Key 应打码为 ****4321: %q", v)
	}

	// llm_base_url 非法 → 400。
	resp, _ = h.do(t, "PUT", "/v1/admin/settings", map[string]any{"settings": []any{
		map[string]any{"key": "llm_base_url", "value": "not-a-url"},
	}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法 llm_base_url 应 400，实际 %d", resp.StatusCode)
	}
}
