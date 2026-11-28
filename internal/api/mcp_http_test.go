package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// 内置 MCP HTTP 端点（POST /mcp，go-sdk StreamableHTTP）测试：
// 鉴权边界、mcp_enabled 开关（503 + 热生效）、tools/call 经 HTTP 往返。

// newMCPHarness 建一个带 MCP 端点的测试服务（可指定主密钥；空 = 开放模式）。
func newMCPHarness(t *testing.T, apiKey string) (*httptest.Server, *memstore.MemStore) {
	t.Helper()
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(fakeProvider{}); err != nil {
		t.Fatal(err)
	}
	srv := &api.Server{
		Store:    st,
		Plugins:  reg,
		Enqueuer: &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3},
		APIKey:   apiKey,
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st
}

// mcpPost 发一次 /mcp JSON-RPC 请求（body 为请求体原文），返回状态码与响应体。
func mcpPost(t *testing.T, ts *httptest.Server, bearer, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := new(bytes.Buffer)
	buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

// initBody 是最小 initialize JSON-RPC 请求（MCP 握手）。
const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

func TestMCPHTTP_鉴权边界(t *testing.T) {
	ts, _ := newMCPHarness(t, "secret")

	// 不带凭据 → 401。
	if code, body := mcpPost(t, ts, "", initBody); code != http.StatusUnauthorized {
		t.Fatalf("无凭据应 401, got %d %s", code, body)
	}
	// 错误凭据 → 401。
	if code, body := mcpPost(t, ts, "wrong-key", initBody); code != http.StatusUnauthorized {
		t.Fatalf("错误凭据应 401, got %d %s", code, body)
	}
	// 正确凭据 → 通过鉴权（initialize 200 + serverInfo）。
	code, body := mcpPost(t, ts, "secret", initBody)
	if code != http.StatusOK {
		t.Fatalf("正确凭据应 200, got %d %s", code, body)
	}
	if !strings.Contains(body, "herald-mcp") {
		t.Fatalf("initialize 应返回 serverInfo, got %s", body)
	}
}

func TestMCPHTTP_开关mcp_enabled(t *testing.T) {
	ts, st := newMCPHarness(t, "secret")
	ctx := context.Background()

	// 缺省启用（设置不存在）→ 可用。
	if code, body := mcpPost(t, ts, "secret", initBody); code != http.StatusOK {
		t.Fatalf("缺省应启用, got %d %s", code, body)
	}

	// 经设置 API 置 false（校验合法值 true/false）→ 立即 503（热生效，无重启）。
	putBody := `{"settings":[{"key":"mcp_enabled","value":"false"}]}`
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/v1/admin/settings", strings.NewReader(putBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT settings mcp_enabled=false: %d", resp.StatusCode)
	}

	code, body := mcpPost(t, ts, "secret", initBody)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("mcp_enabled=false 应 503, got %d %s", code, body)
	}
	if !strings.Contains(body, `"error":"MCP 端点已在设置中禁用"`) {
		t.Fatalf("503 应返回禁用文案, got %s", body)
	}
	// GET /mcp 子路径同样受开关约束（同一 handler）。
	req2, _ := http.NewRequest(http.MethodGet, ts.URL+"/mcp", nil)
	req2.Header.Set("Authorization", "Bearer secret")
	resp2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /mcp 在禁用态应 503, got %d", resp2.StatusCode)
	}

	// 非法值拒绝（400）。
	bad := `{"settings":[{"key":"mcp_enabled","value":"on"}]}`
	req3, _ := http.NewRequest(http.MethodPut, ts.URL+"/v1/admin/settings", strings.NewReader(bad))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Authorization", "Bearer secret")
	resp3, err := ts.Client().Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法值应 400, got %d", resp3.StatusCode)
	}

	// 置回 true → 热生效恢复。
	if err := st.SetSetting(ctx, store.Setting{Key: api.SettingMCPEnabled, Value: "true", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if code, body := mcpPost(t, ts, "secret", initBody); code != http.StatusOK {
		t.Fatalf("置回 true 应恢复, got %d %s", code, body)
	}
}

// bearerRoundTripper 给 MCP 客户端的 HTTP 请求加 Authorization 头。
type bearerRoundTripper struct{ token string }

func (b bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestMCPHTTP_ToolsCallHTTP往返(t *testing.T) {
	ts, st := newMCPHarness(t, "secret")

	// 建一个渠道（REST，带鉴权），供 channel_list 检索。
	chBody := `{"id":"ch-mcp","provider_id":"webhook-test","name":"MCP渠道","config":{"endpoint":"http://example.invalid"}}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/admin/channels", strings.NewReader(chBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("建渠道: %d", resp.StatusCode)
	}

	// MCP SDK 客户端走 Streamable HTTP：initialize → tools/call 全程 HTTP 往返。
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client", Version: "1.0"}, nil)
	transport := &mcpsdk.StreamableClientTransport{
		Endpoint:   ts.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerRoundTripper{token: "secret"}},
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("MCP HTTP Connect: %v", err)
	}
	defer session.Close()

	// tools/call → 工具执行（进程内回落 REST）→ 结果含刚建的渠道。
	res, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "channel_list"})
	if err != nil {
		t.Fatalf("tools/call 往返失败: %v", err)
	}
	if res.IsError {
		t.Fatalf("channel_list 不应报错: %+v", res.Content)
	}
	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	if !strings.Contains(text.String(), "ch-mcp") {
		t.Fatalf("channel_list 结果应含 ch-mcp, got %s", text.String())
	}

	// 身份继承：工具调用以调用方 Bearer 执行，审计留痕（channel.create + …）。
	_ = st // 存储参与全链路（渠道/审计落库）
	auditReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/admin/audit?limit=50", nil)
	auditReq.Header.Set("Authorization", "Bearer secret")
	aResp, err := ts.Client().Do(auditReq)
	if err != nil {
		t.Fatal(err)
	}
	var auditPage struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	_ = json.NewDecoder(aResp.Body).Decode(&auditPage)
	aResp.Body.Close()
	found := false
	for _, a := range auditPage.Items {
		if a["action"] == "channel.create" {
			found = true
		}
	}
	if !found || auditPage.Total == 0 {
		t.Fatalf("审计应含 channel.create 且 total>0, got %+v", auditPage)
	}
}
