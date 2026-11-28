package gen

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// LLM 分支测试：httptest 假后端覆盖 正常 / 坏 DSL 重试 / 重试仍坏 / 超时。
// AI 不是信任源 —— 产出必过 Check，坏产出把错误回给模型重试一次后仍拒收。

const goodDSL = `{"apiVersion":"herald/v1alpha1","kind":"Pipeline","metadata":{"name":"LLM 测试"},"spec":{"trigger":{"type":"api"},"nodes":[{"id":"s1","type":"send","name":"发送","with":{"channel":"ch-1","await":false}}],"edges":[]}}`

// badDSL 结构非法（nodes 为空）：必过校验拦下。
const badDSL = `{"apiVersion":"herald/v1alpha1","kind":"Pipeline","metadata":{"name":"坏"},"spec":{"trigger":{"type":"api"},"nodes":[],"edges":[]}}`

// fakeLLM 是脚本化假 chat/completions 后端：按序回放响应，记录请求体。
type fakeLLM struct {
	mu       sync.Mutex
	script   []string // 每次请求的 content 回放（用完重复最后一条）
	requests []chatRequest
	ts       *httptest.Server
}

func newFakeLLM(t *testing.T, script ...string) *fakeLLM {
	t.Helper()
	f := &fakeLLM{script: script}
	f.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.requests = append(f.requests, req)
		idx := len(f.requests) - 1
		f.mu.Unlock()
		content := script[len(script)-1]
		if idx < len(script) {
			content = script[idx]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": content}}},
		})
	}))
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakeLLM) config() *LLMConfig {
	return &LLMConfig{BaseURL: f.ts.URL + "/v1", APIKey: "sk-test", Model: "fake-model"}
}

func (f *fakeLLM) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeLLM) last() chatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return chatRequest{}
	}
	return f.requests[len(f.requests)-1]
}

func TestLLM_正常生成(t *testing.T) {
	fake := newFakeLLM(t, goodDSL)
	res, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: fake.config()})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.Source != "llm" {
		t.Fatalf("source = %q, want llm", res.Source)
	}
	if res.Workflow.Spec.Nodes[0].ID != "s1" {
		t.Fatalf("workflow 节点 = %+v", res.Workflow.Spec.Nodes)
	}
	if fake.count() != 1 {
		t.Fatalf("请求数 = %d, want 1", fake.count())
	}
	if len(res.Notes) == 0 || !strings.Contains(strings.Join(res.Notes, "\n"), "LLM") {
		t.Fatalf("notes 应标注 LLM 生成: %v", res.Notes)
	}
	// 请求体：model / system+user 消息 / Bearer 鉴权。
	last := fake.last()
	if last.Model != "fake-model" || len(last.Messages) != 2 {
		t.Fatalf("请求体 = %+v", last)
	}
	if last.Messages[0].Role != "system" || !strings.Contains(last.Messages[0].Content, "示例 1") {
		t.Fatalf("system prompt 应含 DSL 规范与 few-shot: %q", last.Messages[0].Content[:60])
	}
	if !strings.Contains(last.Messages[1].Content, "发个通知") {
		t.Fatalf("user prompt 应含描述: %q", last.Messages[1].Content)
	}
}

func TestLLM_坏DSL重试一次成功(t *testing.T) {
	fake := newFakeLLM(t, "这不是 JSON", goodDSL)
	res, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: fake.config()})
	if err != nil {
		t.Fatalf("重试成功后不应报错: %v", err)
	}
	if res.Source != "llm" {
		t.Fatalf("source = %q, want llm", res.Source)
	}
	if fake.count() != 2 {
		t.Fatalf("坏 DSL 应重试一次（共 2 次请求），实际 %d", fake.count())
	}
	// 重试请求应把校验错误回给模型。
	retryMsg := fake.last().Messages[len(fake.last().Messages)-1].Content
	if !strings.Contains(retryMsg, "没有通过校验") || !strings.Contains(retryMsg, "这不是 JSON") {
		t.Fatalf("重试请求应回传校验错误与上次输出: %q", retryMsg)
	}
}

func TestLLM_坏DSL结构非法也走重试(t *testing.T) {
	// 结构非法（nodes 为空）→ flow.Validate 拦下 → 重试给好 DSL。
	fake := newFakeLLM(t, badDSL, goodDSL)
	res, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: fake.config()})
	if err != nil {
		t.Fatalf("重试成功后不应报错: %v", err)
	}
	if res.Source != "llm" || fake.count() != 2 {
		t.Fatalf("source=%s requests=%d", res.Source, fake.count())
	}
	if !strings.Contains(fake.last().Messages[len(fake.last().Messages)-1].Content, "nodes 不能为空") {
		t.Fatalf("重试请求应回传 flow.Validate 错误: %q", fake.last().Messages[len(fake.last().Messages)-1].Content)
	}
}

func TestLLM_重试仍坏返回错误(t *testing.T) {
	fake := newFakeLLM(t, badDSL, badDSL)
	_, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: fake.config()})
	if err == nil {
		t.Fatal("两次坏 DSL 应返回错误")
	}
	if !errors.Is(err, ErrLLM) {
		t.Fatalf("错误应为 ErrLLM 包装: %v", err)
	}
	if !strings.Contains(err.Error(), "已重试一次") {
		t.Fatalf("错误应说明已重试: %v", err)
	}
	if fake.count() != 2 {
		t.Fatalf("应恰好重试一次（共 2 次请求），实际 %d", fake.count())
	}
}

func TestLLM_超时返回错误(t *testing.T) {
	// 慢后端：超过客户端超时。
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	t.Cleanup(slow.Close)
	cfg := &LLMConfig{BaseURL: slow.URL + "/v1", Model: "fake-model"}
	_, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true},
		Options{LLM: cfg, Timeout: 150 * time.Millisecond})
	if err == nil {
		t.Fatal("超时应返回错误")
	}
	if !errors.Is(err, ErrLLM) {
		t.Fatalf("错误应为 ErrLLM 包装: %v", err)
	}
	if !strings.Contains(err.Error(), "模型请求超时") {
		t.Fatalf("超时错误应给出可操作提示: %v", err)
	}
}

// isTimeoutErr 覆盖 ctx deadline 与 http.Client.Timeout 两种形态。
func TestIsTimeoutErr(t *testing.T) {
	if !isTimeoutErr(context.DeadlineExceeded) {
		t.Fatal("ctx deadline 应判定为超时")
	}
	if !isTimeoutErr(&url.Error{Op: "Post", URL: "http://x", Err: timeoutErr{}}) {
		t.Fatal("url.Error Timeout 应判定为超时")
	}
	if isTimeoutErr(errors.New("connection refused")) {
		t.Fatal("普通错误不应判定为超时")
	}
}

// timeoutErr 是 net.Error 超时形态的最小实现。
type timeoutErr struct{}

func (timeoutErr) Error() string { return "i/o timeout" }
func (timeoutErr) Timeout() bool { return true }

func TestLLM_HTTP错误返回错误(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"quota exceeded"}`, http.StatusTooManyRequests)
	}))
	t.Cleanup(ts.Close)
	cfg := &LLMConfig{BaseURL: ts.URL, Model: "fake-model"}
	_, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: cfg})
	if err == nil || !errors.Is(err, ErrLLM) || !strings.Contains(err.Error(), "HTTP 429") {
		t.Fatalf("HTTP 错误应为 ErrLLM 且带状态码: %v", err)
	}
}

// —— 提取与解析 ——

func TestExtractJSON_多种响应形态(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantErr bool
	}{
		{"整段 JSON", goodDSL, false},
		{"```json 围栏", "好的，以下是生成结果：\n```json\n" + goodDSL + "\n```\n请查收。", false},
		{"叙述 + 花括号", "这是 DSL：\n" + goodDSL + "\n以上。", false},
		{"workflow 包裹", `{"workflow":` + goodDSL + `}`, false},
		{"无 JSON", "抱歉，我无法生成。", true},
		{"空响应", "   ", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := extractJSON(tc.content)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("应报错，得到 %s", raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("extractJSON: %v", err)
			}
			doc, err := parseDoc(raw)
			if err != nil {
				t.Fatalf("parseDoc: %v", err)
			}
			if err := Check(doc.Spec); err != nil {
				t.Fatalf("提取的 DSL 应过 Check: %v", err)
			}
		})
	}
}

func TestParseDoc_裸spec与完整文档(t *testing.T) {
	// 裸 spec（无 apiVersion/kind 包裹）。
	doc, err := parseDoc([]byte(`{"trigger":{"type":"api"},"nodes":[{"id":"s1","type":"send","with":{"channel":"ch-1"}}],"edges":[]}`))
	if err != nil {
		t.Fatalf("裸 spec 解析: %v", err)
	}
	if doc.APIVersion != APIVersion || doc.Kind != Kind || doc.Metadata["name"] == nil {
		t.Fatalf("裸 spec 应补默认包裹: %+v", doc)
	}
	// 完整文档保留 metadata。
	doc2, err := parseDoc([]byte(goodDSL))
	if err != nil {
		t.Fatalf("完整文档解析: %v", err)
	}
	if doc2.Metadata["name"] != "LLM 测试" {
		t.Fatalf("metadata.name = %v", doc2.Metadata["name"])
	}
}

func TestLLMClient_endpoint拼接(t *testing.T) {
	c := &llmClient{cfg: LLMConfig{BaseURL: "https://api.example.com/v1/"}}
	if got := c.endpoint(); got != "https://api.example.com/v1/chat/completions" {
		t.Fatalf("endpoint = %q", got)
	}
	c.cfg.BaseURL = "https://api.example.com/v1/chat/completions"
	if got := c.endpoint(); got != "https://api.example.com/v1/chat/completions" {
		t.Fatalf("已带后缀应原样: %q", got)
	}
}
