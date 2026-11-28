package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// fakeProvider：验证 config 后恒成功，外部 ID 固定。
type fakeProvider struct{}

func (fakeProvider) ID() string      { return "webhook-test" }
func (fakeProvider) Version() string { return "1.0.0" }
func (fakeProvider) Mode() core.Mode { return core.ModeOutbound }
func (fakeProvider) Capabilities() core.Caps {
	return core.Caps{Modes: []core.Mode{core.ModeOutbound}}
}
func (fakeProvider) Validate(cfg json.RawMessage) error {
	var m map[string]any
	if err := json.Unmarshal(cfg, &m); err != nil {
		return err
	}
	if m["endpoint"] == nil {
		return errNeed("config.endpoint 必填")
	}
	return nil
}
func (fakeProvider) Send(_ context.Context, _ *core.Message, _ json.RawMessage) (*core.SendResult, error) {
	return &core.SendResult{OK: true, ExternalID: "ext-api"}, nil
}

type needErr string

func (e needErr) Error() string { return string(e) }
func errNeed(s string) error    { return needErr(s) }

type harness struct {
	ts       *httptest.Server
	st       *memstore.MemStore
	reg      *plugin.Registry
	received chan string // 插件测试的接收端通道（无接收端时为 nil）
}

func newHarness(t *testing.T, apiKey string) *harness {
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
	return &harness{ts: ts, st: st, reg: reg}
}

func (h *harness) do(t *testing.T, method, path string, body any) (*http.Response, map[string]any) {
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
	return resp, out
}

// bootstrap 建渠道 + 路由。
func (h *harness) bootstrap(t *testing.T) {
	t.Helper()
	if resp, _ := h.do(t, "POST", "/v1/admin/channels", map[string]any{
		"id": "ch-main", "provider_id": "webhook-test", "name": "主渠道",
		"config": map[string]any{"endpoint": "http://example.invalid"},
	}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("建渠道: %d", resp.StatusCode)
	}
	if resp, _ := h.do(t, "POST", "/v1/admin/routes", map[string]any{
		"id": "r-main", "name": "主路由", "channel_ids": []string{"ch-main"},
	}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("建路由: %d", resp.StatusCode)
	}
}

func TestNotify_入队与查询(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t)

	resp, out := h.do(t, "POST", "/v1/notify", map[string]any{
		"route_id": "r-main",
		"payload":  map[string]any{"title": "hello"},
	})
	if resp.StatusCode != http.StatusAccepted || out["created"] != true {
		t.Fatalf("notify: %d %v", resp.StatusCode, out)
	}
	msgID, _ := out["message_id"].(string)
	if msgID == "" {
		t.Fatal("缺少 message_id")
	}

	resp, out = h.do(t, "GET", "/v1/messages/"+msgID, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("查询: %d %v", resp.StatusCode, out)
	}
	if out["status"] != core.MessageStatusQueued {
		t.Fatalf("初始状态应为 queued: %v", out["status"])
	}
	deliveries, _ := out["deliveries"].([]any)
	if len(deliveries) != 1 {
		t.Fatalf("应有 1 个投递: %v", out)
	}
}

func TestNotify_幂等键(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t)
	body := map[string]any{
		"route_id": "r-main", "idempotency_key": "k-1",
		"payload": map[string]any{"n": 1},
	}
	_, out1 := h.do(t, "POST", "/v1/notify", body)
	resp2, out2 := h.do(t, "POST", "/v1/notify", body)
	if resp2.StatusCode != http.StatusOK || out2["created"] != false {
		t.Fatalf("第二次应 200/created=false: %d %v", resp2.StatusCode, out2)
	}
	if out1["message_id"] != out2["message_id"] {
		t.Fatalf("幂等键应返回同一消息: %v vs %v", out1, out2)
	}
}

func TestNotify_校验与鉴权(t *testing.T) {
	h := newHarness(t, "secret")

	// 无 key → 401
	resp, _ := h.do(t, "POST", "/v1/notify", map[string]any{"route_id": "r-main", "payload": map[string]any{}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无鉴权应 401: %d", resp.StatusCode)
	}
	// 带 key：route_id 空 → 400
	req, _ := http.NewRequest("POST", h.ts.URL+"/v1/notify", bytes.NewReader([]byte(`{"payload":{}}`)))
	req.Header.Set("Authorization", "Bearer secret")
	resp2, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺 route_id 应 400: %d", resp2.StatusCode)
	}
	// healthz 免鉴权
	resp3, _ := h.do(t, "GET", "/healthz", nil)
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("healthz 应放行: %d", resp3.StatusCode)
	}
}

func TestAdmin_渠道与路由校验(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t)

	// 未知插件 → 400
	resp, out := h.do(t, "POST", "/v1/admin/channels", map[string]any{
		"id": "ch-x", "provider_id": "ghost", "name": "x", "config": map[string]any{},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("未知插件应 400: %d %v", resp.StatusCode, out)
	}
	// config 校验失败 → 400
	resp, out = h.do(t, "POST", "/v1/admin/channels", map[string]any{
		"id": "ch-y", "provider_id": "webhook-test", "name": "y", "config": map[string]any{},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺 endpoint 应 400: %d %v", resp.StatusCode, out)
	}
	// 被路由引用的渠道删除 → 409
	resp, _ = h.do(t, "DELETE", "/v1/admin/channels/ch-main", nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("被引用渠道删除应 409: %d", resp.StatusCode)
	}
	// 路由引用不存在渠道 → 400
	resp, _ = h.do(t, "POST", "/v1/admin/routes", map[string]any{
		"id": "r-bad", "name": "bad", "channel_ids": []string{"ch-不存在"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("引用不存在渠道应 400: %d", resp.StatusCode)
	}
}

func TestNotify_全链路投递(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t)
	_, out := h.do(t, "POST", "/v1/notify", map[string]any{
		"route_id": "r-main", "payload": map[string]any{"title": "hi"},
	})
	msgID, _ := out["message_id"].(string)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &engine.Worker{
		Store: h.st, Plugins: h.reg,
		Policy:  engine.RetryPolicy{MaxAttempts: 3, BaseBackoff: time.Millisecond, MaxBackoff: 10 * time.Millisecond},
		Workers: 2, Poll: 5 * time.Millisecond, Lease: 2 * time.Second, Timeout: time.Second,
	}
	go func() { _ = w.Run(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, out := h.do(t, "GET", "/v1/messages/"+msgID, nil)
		if out["status"] == core.MessageStatusSent {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("全链路未在超时内送达: %v", out)
}
