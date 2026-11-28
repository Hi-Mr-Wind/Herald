package api_test

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// TestChannelTest_缺省用渠道default_target 试发接收方：显式 target 优先，
// 缺省回落到渠道配置的 default_target（docs/api.md）。
// 邮件/短信等按 target 定位收件人的渠道靠它把"渠道 = 固定接收方"跑通——
// 否则管理台试发只能拿到宿主层的 "opts.to 不能为空"。
func TestChannelTest_缺省用渠道default_target(t *testing.T) {
	h, receiver := newPluginHarness(t)
	installZip(t, h, makePluginZip(t, "demo-push", "1.0.0", map[string]string{
		// body 回显 msg.target，用来断言试发时实际注入的接收方。
		"declarative.yaml": `request:
  method: POST
  url: "{{ .config.endpoint }}"
  body_template: '{"target": {{ json .msg.target }}}'
response:
  success_when: "status >= 200 && status < 300"
`,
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
	if code, out := post("/v1/admin/channels", map[string]any{
		"id": "ch-mail", "provider_id": "demo-push", "name": "值班邮箱",
		"config": map[string]any{
			"endpoint":       receiver.URL,
			"default_target": "oncall@example.com",
		},
	}); code != http.StatusCreated {
		t.Fatalf("建渠道: %d %v", code, out)
	}

	// ① 不传 target → 用渠道 default_target。
	if code, out := post("/v1/admin/channels/ch-mail/test", map[string]any{
		"payload": map[string]any{"title": "试发"},
	}); code != http.StatusOK {
		t.Fatalf("试发: %d %v", code, out)
	}
	if body := awaitBody(t, h); !strings.Contains(body, `"oncall@example.com"`) {
		t.Fatalf("试发缺省应注入渠道 default_target，实际 body=%s", body)
	}

	// ② 显式 target 优先于 default_target。
	if code, out := post("/v1/admin/channels/ch-mail/test", map[string]any{
		"target":  "alice@example.com",
		"payload": map[string]any{"title": "试发"},
	}); code != http.StatusOK {
		t.Fatalf("试发: %d %v", code, out)
	}
	if body := awaitBody(t, h); !strings.Contains(body, `"alice@example.com"`) {
		t.Fatalf("显式 target 应优先，实际 body=%s", body)
	}
}

// awaitBody 等接收端收到一次请求体（2s 超时）。
func awaitBody(t *testing.T, h *harness) string {
	t.Helper()
	select {
	case body := <-h.received:
		return body
	case <-time.After(2 * time.Second):
		t.Fatal("接收端未收到请求")
		return ""
	}
}

// TestChannelTest_邮件插件端到端 走真实 SMTP 协议覆盖用户侧的「渠道试发」：
// ①渠道配了 default_target 时，试发不传 target 也能寄到该邮箱；
// ②显式 target 优先于 default_target；
// ③两者都没有时报告可操作的失败原因（而不是宿主层 "opts.to 不能为空"）。
func TestChannelTest_邮件插件端到端(t *testing.T) {
	h, _ := newPluginHarness(t)
	if resp := installZip(t, h, dirPluginZip(t, filepath.Join("..", "..", "plugins", "email"))); resp.StatusCode != http.StatusCreated {
		t.Fatalf("安装 email 插件应 201: %d", resp.StatusCode)
	}
	fs := startFakeSMTP(t)
	defer fs.close()
	host, port := fs.addr(t)

	do := func(method, path string, body any) (int, map[string]any) {
		buf, _ := json.Marshal(body)
		req, err := http.NewRequest(method, h.ts.URL+path, bytes.NewReader(buf))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		r, err := h.ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out
	}
	post := func(path string, body any) (int, map[string]any) {
		return do(http.MethodPost, path, body)
	}
	// smtpConfig 生成一份邮件渠道配置；defaultTarget 为空时不写该键。
	smtpConfig := func(defaultTarget string) map[string]any {
		cfg := map[string]any{
			"host": host, "port": port, "from": "bot@example.com", "tls": "none",
		}
		if defaultTarget != "" {
			cfg["default_target"] = defaultTarget
		}
		return cfg
	}
	if code, out := post("/v1/admin/channels", map[string]any{
		"id": "ch-mail", "provider_id": "email", "name": "值班邮箱",
		"config": smtpConfig("oncall@example.com"),
	}); code != http.StatusCreated {
		t.Fatalf("建渠道: %d %v", code, out)
	}

	// ① 不传 target → 用渠道 default_target 寄出。
	if code, out := post("/v1/admin/channels/ch-mail/test", map[string]any{
		"payload": map[string]any{"subject": "Herald 试发", "content": "邮件通道验收"},
	}); code != http.StatusOK || out["ok"] != true {
		t.Fatalf("试发应成功: %d %v", code, out)
	}
	if tr := fs.transcript(); !strings.Contains(tr, "RCPT TO:<oncall@example.com>") {
		t.Fatalf("试发应寄到渠道 default_target，实际 SMTP 记录:\n%s", tr)
	}

	// ② 显式 target 优先。
	if code, out := post("/v1/admin/channels/ch-mail/test", map[string]any{
		"target":  "alice@example.com",
		"payload": map[string]any{"subject": "Herald 试发"},
	}); code != http.StatusOK || out["ok"] != true {
		t.Fatalf("试发应成功: %d %v", code, out)
	}
	if tr := fs.transcript(); !strings.Contains(tr, "RCPT TO:<alice@example.com>") {
		t.Fatalf("显式 target 应优先，实际 SMTP 记录:\n%s", tr)
	}

	// ③ 去掉 default_target 且不传 target → 可操作的失败报告（仍然 200）。
	if code, out := do(http.MethodPut, "/v1/admin/channels/ch-mail", map[string]any{
		"provider_id": "email", "name": "值班邮箱", "config": smtpConfig(""), "enabled": true,
	}); code != http.StatusOK {
		t.Fatalf("更新渠道: %d %v", code, out)
	}
	code, out := post("/v1/admin/channels/ch-mail/test", map[string]any{
		"payload": map[string]any{"subject": "Herald 试发"},
	})
	if code != http.StatusOK || out["ok"] != false {
		t.Fatalf("无收件人应返回失败报告: %d %v", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "收件人为空") {
		t.Fatalf("失败原因应为可操作的「收件人为空」，实际 %v", out["error"])
	}
}

// dirPluginZip 把插件目录打成安装用 zip（条目相对目录根，符合插件包规范）。
func dirPluginZip(t *testing.T, dir string) []byte {
	t.Helper()
	buf := new(bytes.Buffer)
	zw := zip.NewWriter(buf)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		w, err := zw.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		_, err = w.Write(content)
		return err
	})
	if err != nil {
		t.Fatalf("打包插件目录 %s: %v", dir, err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeSMTP 是极简 SMTP 服务端（与 internal/plugin 的测试各自实现，不跨包引用）：
// 应答 EHLO/MAIL/RCPT/DATA/QUIT 的最小集合，并记录全部流量供断言。
type fakeSMTP struct {
	ln  net.Listener
	wg  sync.WaitGroup
	mu  sync.Mutex
	buf strings.Builder
}

func startFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	s := &fakeSMTP{ln: ln}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.handle(conn)
			}()
		}
	}()
	return s
}

// addr 返回假 SMTP 的主机与端口。
func (s *fakeSMTP) addr(t *testing.T) (string, int) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(s.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func (s *fakeSMTP) close() {
	_ = s.ln.Close()
	s.wg.Wait()
}

func (s *fakeSMTP) record(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.WriteString(line)
	s.buf.WriteByte('\n')
}

func (s *fakeSMTP) transcript() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *fakeSMTP) handle(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	bw := bufio.NewWriter(c)
	reply := func(line string) {
		_, _ = bw.WriteString(line + "\r\n")
		_ = bw.Flush()
	}
	reply("220 fake.smtp ESMTP")
	inData := false
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimRight(line, "\r\n")
		s.record(trimmed)
		if inData {
			if trimmed == "." {
				inData = false
				reply("250 OK queued")
			}
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "EHLO"):
			reply("250-fake.smtp")
			reply("250 8BITMIME")
		case strings.HasPrefix(trimmed, "HELO"):
			reply("250 fake.smtp")
		case strings.HasPrefix(trimmed, "MAIL FROM"), strings.HasPrefix(trimmed, "RCPT TO"):
			reply("250 OK")
		case trimmed == "DATA":
			inData = true
			reply("354 End data with <CR><LF>.<CR><LF>")
		case trimmed == "QUIT":
			reply("221 bye")
			return
		case trimmed == "":
			// 空行：忽略（不应出现，防御）。
		default:
			reply("250 OK")
		}
	}
}
