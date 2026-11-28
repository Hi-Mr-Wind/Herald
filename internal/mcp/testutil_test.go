package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// —— httptest 假 herald API ——

// apiCall 记录一次对假 herald API 的调用（工具→REST 映射断言用）。
type apiCall struct {
	Method string
	Path   string
	Query  url.Values
	Body   json.RawMessage
}

// jsonBody 把记录的请求体解到 v。
func (c apiCall) jsonBody(t *testing.T, v any) {
	t.Helper()
	if len(c.Body) == 0 {
		return
	}
	if err := json.Unmarshal(c.Body, v); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v\n%s", err, c.Body)
	}
}

// fakeAPI 是假 herald 管理面 API：记录全部调用并按 respond 返回。
type fakeAPI struct {
	mu      sync.Mutex
	calls   []apiCall
	respond func(call apiCall) (status int, body any)
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	call := apiCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: json.RawMessage(data)}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	status, body := f.respond(call)
	if body == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// recorded 返回已记录的调用序列。
func (f *fakeAPI) recorded() []apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]apiCall, len(f.calls))
	copy(out, f.calls)
	return out
}

// wantCall 是映射断言里的一次期望调用。
type wantCall struct {
	Method     string
	Path       string
	Query      map[string]string // 只断言列出的键
	BodyExact  string            // 期望请求体（JSON 等价比较）
	BodyDryRun any               // 便捷：断言请求体 dry_run 字段
}

// assertCalls 逐条断言调用序列与期望一致（数量、方法、路径、查询、请求体）。
func assertCalls(t *testing.T, got []apiCall, want []wantCall) {
	t.Helper()
	if len(got) != len(want) {
		for i, c := range got {
			t.Logf("实际调用[%d]: %s %s body=%s", i, c.Method, c.Path, c.Body)
		}
		t.Fatalf("调用次数 = %d，期望 %d", len(got), len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Method != w.Method || g.Path != w.Path {
			t.Fatalf("调用[%d] = %s %s，期望 %s %s", i, g.Method, g.Path, w.Method, w.Path)
		}
		for k, v := range w.Query {
			if gotv := g.Query.Get(k); gotv != v {
				t.Fatalf("调用[%d] %s %s 查询 %s = %q，期望 %q", i, g.Method, g.Path, k, gotv, v)
			}
		}
		if w.BodyExact != "" {
			assertJSONEq(t, w.BodyExact, g.Body)
		}
		if w.BodyDryRun != nil {
			var body map[string]any
			g.jsonBody(t, &body)
			if body["dry_run"] != w.BodyDryRun {
				t.Fatalf("调用[%d] 请求体 dry_run = %v，期望 %v", i, body["dry_run"], w.BodyDryRun)
			}
		}
	}
}

// assertJSONEq 做 JSON 等价比较（忽略键序与空白）。
func assertJSONEq(t *testing.T, want string, got json.RawMessage) {
	t.Helper()
	var w, g any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("期望 JSON 不合法: %v", err)
	}
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("实际 JSON 不合法: %v\n%s", err, got)
	}
	if !reflect.DeepEqual(w, g) {
		t.Fatalf("请求体不匹配:\n期望: %s\n实际: %s", want, got)
	}
}

// respondMap 按 "METHOD /path" 返回固定响应；未列出的返回 200 {}。
func respondMap(m map[string]struct {
	status int
	body   any
}) func(apiCall) (int, any) {
	return func(call apiCall) (int, any) {
		if r, ok := m[call.Method+" "+call.Path]; ok {
			return r.status, r.body
		}
		return http.StatusOK, map[string]any{}
	}
}

// —— MCP 会话测试架（in-memory 传输，走完整 initialize 握手）——

// harness 把 NewServer 与一个已握手的内存客户端连到假 API 上。
type harness struct {
	t   *testing.T
	api *fakeAPI
	ts  *httptest.Server
	cs  *mcpsdk.ClientSession
}

func newHarness(t *testing.T, respond func(apiCall) (int, any)) *harness {
	t.Helper()
	fake := &fakeAPI{respond: respond}
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)

	client := NewClient(Config{BaseURL: ts.URL, APIKey: "test-key-never-echo"})
	srv := NewServer(client)
	st, ct := mcpsdk.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatalf("服务端 Connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	cli := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client", Version: "0.0.0"}, nil)
	cs, err := cli.Connect(context.Background(), ct, nil) // 内部完成 initialize 握手
	if err != nil {
		t.Fatalf("客户端 Connect（initialize 握手）: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &harness{t: t, api: fake, ts: ts, cs: cs}
}

// call 以 JSON 字符串入参调用工具，返回工具结果。
func (h *harness) call(name, argsJSON string) *mcpsdk.CallToolResult {
	h.t.Helper()
	args := json.RawMessage(argsJSON)
	if argsJSON == "" {
		args = json.RawMessage("{}")
	}
	res, err := h.cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		h.t.Fatalf("CallTool(%s) 协议错误: %v", name, err)
	}
	return res
}

// text 取工具结果的明文内容。
func text(t *testing.T, res *mcpsdk.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("工具结果没有内容")
	}
	tc, ok := res.Content[0].(*mcpsdk.TextContent)
	if !ok {
		t.Fatalf("工具结果不是 TextContent: %T", res.Content[0])
	}
	return tc.Text
}

// decodeResult 把工具结果明文（JSON）解到 v。
func decodeResult(t *testing.T, res *mcpsdk.CallToolResult, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text(t, res)), v); err != nil {
		t.Fatalf("工具结果不是合法 JSON: %v\n%s", err, text(t, res))
	}
}

// mustNoError 断言工具结果不是错误。
func mustNoError(t *testing.T, res *mcpsdk.CallToolResult) {
	t.Helper()
	if res.IsError {
		t.Fatalf("工具返回 isError: %s", text(t, res))
	}
}

// mustError 断言工具结果是 isError，且明文等于 want（原文透传断言）。
func mustError(t *testing.T, res *mcpsdk.CallToolResult, want string) {
	t.Helper()
	if !res.IsError {
		t.Fatalf("工具应返回 isError，实际成功: %s", text(t, res))
	}
	if got := text(t, res); got != want {
		t.Fatalf("错误明文 = %q，期望 %q", got, want)
	}
}

// lastBody 汇总调试输出用。
func bodyString(b []byte) string { return string(bytes.TrimSpace(b)) }
