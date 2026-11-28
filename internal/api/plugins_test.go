package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/plugin/scriptjs"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// makePluginZip 构造一个 declarative 测试插件包。
func makePluginZip(t *testing.T, id, version string, files map[string]string) []byte {
	t.Helper()
	if files == nil {
		files = map[string]string{}
	}
	buf := new(bytes.Buffer)
	zw := zip.NewWriter(buf)
	add := func(name, content string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := files["plugin.yaml"]; !ok {
		files["plugin.yaml"] = "id: " + id + "\nname: 测试插件\nversion: " + version +
			"\nruntime: declarative\nentry: declarative.yaml\nmode: outbound\n"
	}
	if _, ok := files["declarative.yaml"]; !ok {
		files["declarative.yaml"] = `request:
  method: "{{ .config.method }}"
  url: "{{ .config.endpoint }}"
  body_template: '{"title": {{ json .msg.payload.title }}}'
response:
  success_when: "status >= 200 && status < 300"
  retryable_when: "status >= 500"
`
	}
	for name, content := range files {
		add(name, content)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// newPluginHarness 带 Manager 的测试环境（rootDir 用 t.TempDir()）。
func newPluginHarness(t *testing.T) (*harness, *httptest.Server) {
	t.Helper()
	received := make(chan string, 8)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(body)
		received <- string(body)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(receiver.Close)

	st := memstore.New()
	reg := plugin.NewRegistry()
	runtimes := map[string]plugin.Runtime{"script-js": scriptjs.New()}
	mgr, err := plugin.NewManager(t.TempDir(), reg, runtimes)
	if err != nil {
		t.Fatal(err)
	}
	srv := &api.Server{
		Store:    st,
		Plugins:  reg,
		Manager:  mgr,
		Enqueuer: &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3},
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 启动 worker 使 notify 真正投递到接收端。
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := &engine.Worker{
		Store: st, Plugins: reg,
		Policy:  engine.RetryPolicy{MaxAttempts: 3, BaseBackoff: time.Millisecond, MaxBackoff: 10 * time.Millisecond},
		Workers: 2, Poll: 5 * time.Millisecond, Lease: 2 * time.Second, Timeout: 3 * time.Second,
	}
	go func() { _ = w.Run(ctx) }()

	return &harness{ts: ts, st: st, reg: reg, received: received}, receiver
}

func installZip(t *testing.T, h *harness, zipBytes []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest("POST", h.ts.URL+"/v1/admin/plugins", bytes.NewReader(zipBytes))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp
}

func TestPlugin_安装禁用启用热生效(t *testing.T) {
	h, receiver := newPluginHarness(t)

	// 安装
	resp := installZip(t, h, makePluginZip(t, "demo-push", "1.0.0", map[string]string{
		"config.schema.json": `{"type":"object","required":["endpoint"],"properties":{"endpoint":{"type":"string"},"method":{"type":"string"}}}`,
	}))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("安装应 201: %d", resp.StatusCode)
	}
	// 渠道 + 路由 + notify 全链路（走管理面）
	post := func(path string, body any) (int, map[string]any) {
		buf, _ := json.Marshal(body)
		r, err := h.ts.Client().Post(h.ts.URL+path, "application/json", bytes.NewReader(buf))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out
	}
	if code, _ := post("/v1/admin/channels", map[string]any{
		"id": "ch-demo", "provider_id": "demo-push", "name": "演示",
		"config": map[string]any{"endpoint": receiver.URL, "method": "POST"},
	}); code != http.StatusCreated {
		t.Fatalf("建渠道: %d", code)
	}
	if code, _ := post("/v1/admin/routes", map[string]any{
		"id": "r-demo", "name": "演示", "channel_ids": []string{"ch-demo"},
	}); code != http.StatusCreated {
		t.Fatalf("建路由: %d", code)
	}

	// 禁用插件 → 热生效：notify 立即 400
	req, _ := http.NewRequest("POST", h.ts.URL+"/v1/admin/plugins/demo-push/disable", nil)
	r1, _ := h.ts.Client().Do(req)
	r1.Body.Close()
	if r1.StatusCode != http.StatusNoContent {
		t.Fatalf("禁用应 204: %d", r1.StatusCode)
	}
	if code, out := post("/v1/notify", map[string]any{"route_id": "r-demo", "payload": map[string]any{"title": "x"}}); code != http.StatusBadRequest {
		t.Fatalf("禁用后 notify 应 400: %d %v", code, out)
	}

	// 启用 → 恢复
	req2, _ := http.NewRequest("POST", h.ts.URL+"/v1/admin/plugins/demo-push/enable", nil)
	r2, _ := h.ts.Client().Do(req2)
	r2.Body.Close()
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("启用应 200: %d", r2.StatusCode)
	}
	code, out := post("/v1/notify", map[string]any{"route_id": "r-demo", "payload": map[string]any{"title": "x"}})
	if code != http.StatusAccepted {
		t.Fatalf("启用后 notify 应 202: %d %v", code, out)
	}
	select {
	case body := <-h.received:
		if !strings.Contains(body, `"title"`) {
			t.Fatalf("接收端 body 不含 title: %s", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("接收端未收到请求")
	}
}

func TestPlugin_版本与包校验(t *testing.T) {
	h, _ := newPluginHarness(t)

	if resp := installZip(t, h, makePluginZip(t, "demo-push", "1.0.0", nil)); resp.StatusCode != http.StatusCreated {
		t.Fatalf("首次安装: %d", resp.StatusCode)
	}
	// 同版本 → 409
	if resp := installZip(t, h, makePluginZip(t, "demo-push", "1.0.0", nil)); resp.StatusCode != http.StatusConflict {
		t.Fatalf("同版本应 409: %d", resp.StatusCode)
	}
	// 低版本 → 409
	if resp := installZip(t, h, makePluginZip(t, "demo-push", "0.9.0", nil)); resp.StatusCode != http.StatusConflict {
		t.Fatalf("低版本应 409: %d", resp.StatusCode)
	}
	// 高版本 → 201（升级）
	if resp := installZip(t, h, makePluginZip(t, "demo-push", "1.1.0", nil)); resp.StatusCode != http.StatusCreated {
		t.Fatalf("升级应 201: %d", resp.StatusCode)
	}
	// zip-slip → 400
	if resp := installZip(t, h, makePluginZip(t, "evil", "1.0.0", map[string]string{
		"../evil.yaml": "x",
	})); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("zip-slip 应 400: %d", resp.StatusCode)
	}
}

func TestPlugin_卸载与渠道试发(t *testing.T) {
	h, receiver := newPluginHarness(t)
	installZip(t, h, makePluginZip(t, "demo-push", "1.0.0", map[string]string{
		"config.schema.json": `{"type":"object","required":["endpoint"],"properties":{"endpoint":{"type":"string"},"method":{"type":"string"}}}`,
	}))
	post := func(path string, body any) (int, map[string]any) {
		buf, _ := json.Marshal(body)
		r, err := h.ts.Client().Post(h.ts.URL+path, "application/json", bytes.NewReader(buf))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out
	}
	post("/v1/admin/channels", map[string]any{
		"id": "ch-demo", "provider_id": "demo-push", "name": "演示",
		"config": map[string]any{"endpoint": receiver.URL, "method": "POST"},
	})

	// 渠道试发 → TestReport
	code, out := post("/v1/admin/channels/ch-demo/test", map[string]any{
		"payload": map[string]any{"title": "试发"},
	})
	if code != http.StatusOK {
		t.Fatalf("试发: %d %v", code, out)
	}
	if req, _ := out["request"].(string); !strings.Contains(req, receiver.URL) {
		t.Fatalf("试发报告应含请求 URL: %v", out)
	}

	// 被渠道引用的插件卸载 → 409
	req, _ := http.NewRequest("DELETE", h.ts.URL+"/v1/admin/plugins/demo-push", nil)
	r, _ := h.ts.Client().Do(req)
	r.Body.Close()
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("被引用卸载应 409: %d", r.StatusCode)
	}
	// 删渠道后卸载成功
	req2, _ := http.NewRequest("DELETE", h.ts.URL+"/v1/admin/channels/ch-demo", nil)
	r2, _ := h.ts.Client().Do(req2)
	r2.Body.Close()
	req3, _ := http.NewRequest("DELETE", h.ts.URL+"/v1/admin/plugins/demo-push", nil)
	r3, _ := h.ts.Client().Do(req3)
	r3.Body.Close()
	if r3.StatusCode != http.StatusNoContent {
		t.Fatalf("卸载应 204: %d", r3.StatusCode)
	}
}
