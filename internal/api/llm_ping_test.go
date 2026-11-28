package api

// POST /v1/admin/llm/test（LLM 连通性测试）：httptest 假后端正常 / 超时 / 401 /
// 未配置 400 / 请求体覆盖（未保存配置可测）/ settings 卡键写回断言
// （llm_api_key 打码回传不覆盖、空值=保持已保存 Key）。
//
// 本文件是包内白盒测试：超时用例需缩短 llmTestTimeout，避免真实等 10s。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// llmTestHarness 是最小服务端（Store 即可跑设置读写与连通测试）。
type llmTestHarness struct {
	ts *httptest.Server
	st *memstore.MemStore
}

func newLLMTestHarness(t *testing.T) *llmTestHarness {
	t.Helper()
	st := memstore.New()
	ts := httptest.NewServer((&Server{Store: st}).Handler())
	t.Cleanup(ts.Close)
	return &llmTestHarness{ts: ts, st: st}
}

func (h *llmTestHarness) do(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, h.ts.URL+path, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// putSettings 写全局设置键（任一失败即用例失败）。
func (h *llmTestHarness) putSettings(t *testing.T, kvs map[string]string) {
	t.Helper()
	entries := make([]any, 0, len(kvs))
	for k, v := range kvs {
		entries = append(entries, map[string]any{"key": k, "value": v})
	}
	code, out := h.do(t, "PUT", "/v1/admin/settings", map[string]any{"settings": entries})
	if code != http.StatusOK {
		t.Fatalf("设置 %v: %d %v", kvs, code, out)
	}
}

// fakePing 是 OpenAI 兼容假后端：固定回放状态码，记录收到的请求。
type fakePing struct {
	mu     sync.Mutex
	auths  []string
	bodies []map[string]any
	paths  []string
	status int
	ts     *httptest.Server
}

func newFakePing(t *testing.T, status int) *fakePing {
	t.Helper()
	f := &fakePing{status: status}
	f.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.bodies = append(f.bodies, body)
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		if f.status >= 200 && f.status < 300 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "pong"}}},
			})
			return
		}
		_, _ = w.Write([]byte(`{"error":"denied"}`))
	}))
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakePing) lastAuth() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.auths) == 0 {
		return ""
	}
	return f.auths[len(f.auths)-1]
}

func (f *fakePing) lastBody() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) == 0 {
		return nil
	}
	return f.bodies[len(f.bodies)-1]
}

func (f *fakePing) lastPath() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) == 0 {
		return ""
	}
	return f.paths[len(f.paths)-1]
}

func TestLLMTest_假后端正常(t *testing.T) {
	h := newLLMTestHarness(t)
	fake := newFakePing(t, http.StatusOK)
	h.putSettings(t, map[string]string{
		SettingLLMBaseURL: fake.ts.URL + "/v1",
		SettingLLMAPIKey:  "sk-secret-12345678",
		SettingLLMModel:   "fake-model",
	})

	code, out := h.do(t, "POST", "/v1/admin/llm/test", nil)
	if code != http.StatusOK {
		t.Fatalf("连通测试应 200，实际 %d %v", code, out)
	}
	if out["ok"] != true {
		t.Fatalf("正常后端应 ok=true: %v", out)
	}
	if out["model"] != "fake-model" {
		t.Fatalf("model = %v, want fake-model", out["model"])
	}
	if ms, _ := out["latency_ms"].(float64); ms < 0 {
		t.Fatalf("latency_ms 应为非负数: %v", out)
	}
	if fake.lastPath() != "/v1/chat/completions" {
		t.Fatalf("应请求 /v1/chat/completions，实际 %q", fake.lastPath())
	}
	if fake.lastAuth() != "Bearer sk-secret-12345678" {
		t.Fatalf("鉴权头 = %q", fake.lastAuth())
	}
	// 最小 chat 请求：{model, messages:[{role:"user","content":"ping"}], max_tokens:1}。
	body := fake.lastBody()
	if body["model"] != "fake-model" {
		t.Fatalf("请求体 model = %v", body["model"])
	}
	if body["max_tokens"] != float64(1) {
		t.Fatalf("max_tokens 应为 1: %v", body["max_tokens"])
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("messages 应只有 1 条: %v", body["messages"])
	}
	if m := msgs[0].(map[string]any); m["role"] != "user" || m["content"] != "ping" {
		t.Fatalf("messages[0] = %v, want user/ping", m)
	}
}

func TestLLMTest_超时(t *testing.T) {
	// 慢后端：超过客户端超时（缩短 llmTestTimeout 避免真实等 10s）。
	old := llmTestTimeout
	llmTestTimeout = 150 * time.Millisecond
	defer func() { llmTestTimeout = old }()

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	t.Cleanup(slow.Close)

	h := newLLMTestHarness(t)
	h.putSettings(t, map[string]string{
		SettingLLMBaseURL: slow.URL + "/v1",
		SettingLLMModel:   "fake-model",
	})

	code, out := h.do(t, "POST", "/v1/admin/llm/test", nil)
	if code != http.StatusOK {
		t.Fatalf("超时应 200 + ok=false，实际 %d %v", code, out)
	}
	if out["ok"] != false {
		t.Fatalf("超时应 ok=false: %v", out)
	}
	errText, _ := out["error"].(string)
	if !strings.Contains(errText, "超时") {
		t.Fatalf("error 应说明超时: %q", errText)
	}
	if ms, _ := out["latency_ms"].(float64); ms < 100 {
		t.Fatalf("latency_ms 应记录到超时耗时: %v", out)
	}
}

func TestLLMTest_401鉴权失败(t *testing.T) {
	h := newLLMTestHarness(t)
	fake := newFakePing(t, http.StatusUnauthorized)
	h.putSettings(t, map[string]string{
		SettingLLMBaseURL: fake.ts.URL + "/v1",
		SettingLLMAPIKey:  "sk-bad-key",
		SettingLLMModel:   "fake-model",
	})

	code, out := h.do(t, "POST", "/v1/admin/llm/test", nil)
	if code != http.StatusOK {
		t.Fatalf("401 应 200 + ok=false，实际 %d %v", code, out)
	}
	if out["ok"] != false {
		t.Fatalf("401 应 ok=false: %v", out)
	}
	errText, _ := out["error"].(string)
	if !strings.Contains(errText, "HTTP 401") {
		t.Fatalf("error 应带状态码: %q", errText)
	}
	if out["model"] != "fake-model" {
		t.Fatalf("失败也应回传 model: %v", out)
	}
}

func TestLLMTest_未配置400(t *testing.T) {
	h := newLLMTestHarness(t)
	// 完全未配置 → 400。
	if code, out := h.do(t, "POST", "/v1/admin/llm/test", nil); code != http.StatusBadRequest {
		t.Fatalf("未配置应 400，实际 %d %v", code, out)
	}
	// 只配 base 不配 model 也算未配置。
	h.putSettings(t, map[string]string{SettingLLMBaseURL: "http://127.0.0.1:9/v1"})
	if code, out := h.do(t, "POST", "/v1/admin/llm/test", nil); code != http.StatusBadRequest {
		t.Fatalf("缺 model 应 400，实际 %d %v", code, out)
	}
	// 请求体覆盖 URL 非法 → 400。
	if code, out := h.do(t, "POST", "/v1/admin/llm/test", map[string]any{
		"base_url": "not-a-url", "model": "m",
	}); code != http.StatusBadRequest {
		t.Fatalf("非法 base_url 应 400，实际 %d %v", code, out)
	}
}

func TestLLMTest_请求体覆盖未保存配置(t *testing.T) {
	h := newLLMTestHarness(t) // 不配任何设置：纯靠请求体（未保存的表单值）。
	fake := newFakePing(t, http.StatusOK)
	code, out := h.do(t, "POST", "/v1/admin/llm/test", map[string]any{
		"base_url": fake.ts.URL + "/v1",
		"api_key":  "sk-override-9999",
		"model":    "m-override",
	})
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("请求体覆盖应可测: %d %v", code, out)
	}
	if out["model"] != "m-override" {
		t.Fatalf("model 应为覆盖值: %v", out)
	}
	if fake.lastAuth() != "Bearer sk-override-9999" {
		t.Fatalf("鉴权头应为覆盖 Key: %q", fake.lastAuth())
	}
}

func TestLLMTest_打码Key写回不覆盖与空值保持(t *testing.T) {
	// settings 卡键写回断言（llm_api_key 打码回传不覆盖）：GET 打码 → 打码值原样
	// 写回不覆盖真实 Key（哨兵）；空值=保持已保存 Key（前端 x-secret 语义同口径）。
	h := newLLMTestHarness(t)
	fake := newFakePing(t, http.StatusOK)
	h.putSettings(t, map[string]string{
		SettingLLMBaseURL: fake.ts.URL + "/v1",
		SettingLLMAPIKey:  "sk-secret-12345678",
		SettingLLMModel:   "fake-model",
	})

	settings := func() map[string]string {
		code, out := h.do(t, "GET", "/v1/admin/settings", nil)
		if code != http.StatusOK {
			t.Fatalf("查设置 = %d", code)
		}
		got := map[string]string{}
		for _, e := range out["settings"].([]any) {
			m := e.(map[string]any)
			got[m["key"].(string)] = m["value"].(string)
		}
		return got
	}
	if v := settings()[SettingLLMAPIKey]; v != "****5678" {
		t.Fatalf("GET 应打码为 ****5678，实际 %q", v)
	}

	// 打码值原样写回 → 不覆盖真实 Key。
	h.putSettings(t, map[string]string{SettingLLMAPIKey: "****5678"})
	if v := settings()[SettingLLMAPIKey]; v != "****5678" {
		t.Fatalf("打码写回后显示应不变: %q", v)
	}

	// 行为级验证：打码值/空值作为请求体 api_key 时都回退到已保存的真实 Key。
	for _, key := range []string{"****5678", ""} {
		code, out := h.do(t, "POST", "/v1/admin/llm/test", map[string]any{"api_key": key})
		if code != http.StatusOK || out["ok"] != true {
			t.Fatalf("api_key=%q 应回退已保存 Key: %d %v", key, code, out)
		}
		if fake.lastAuth() != "Bearer sk-secret-12345678" {
			t.Fatalf("api_key=%q 应保持真实 Key，实际鉴权头 %q", key, fake.lastAuth())
		}
	}
}
