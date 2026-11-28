package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/auth"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/hosted"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// —— 安全加固测试（登录限流 / callback SSRF / 安全响应头）——
// 自包含 harness，不依赖其他用例文件。

type secHarness struct {
	ts *httptest.Server
	st *memstore.MemStore
}

// newSecHarness 构建被测服务；mut 可注入自定义字段（如 LoginLimiter）。
func newSecHarness(t *testing.T, mut func(*api.Server)) *secHarness {
	t.Helper()
	st := memstore.New()
	srv := &api.Server{
		Store:    st,
		Enqueuer: &engine.Enqueuer{Store: st, Plugins: plugin.NewRegistry(), MaxAttempts: 3},
	}
	if mut != nil {
		mut(srv)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &secHarness{ts: ts, st: st}
}

// do 发一次请求；bearer 为空则不带 Authorization。返回状态码、响应头与原文。
func (h *secHarness) do(t *testing.T, method, path, bearer string, body any) (int, http.Header, string) {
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
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

// —— 修复 4：安全响应头 ——

func TestSecurity_安全响应头(t *testing.T) {
	h := newSecHarness(t, nil) // 旧版开放模式：无需凭据即可访问
	for _, p := range []string{"/healthz", "/", "/admin", "/v1/admin/api-keys"} {
		code, hdr, raw := h.do(t, "GET", p, "", nil)
		if code >= 500 {
			t.Fatalf("%s 不应 5xx: %d %s", p, code, raw)
		}
		if got := hdr.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s 应带 X-Content-Type-Options: nosniff，实际 %q", p, got)
		}
		if got := hdr.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s 应带 X-Frame-Options: DENY，实际 %q", p, got)
		}
		if got := hdr.Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("%s 应带 Referrer-Policy: no-referrer，实际 %q", p, got)
		}
	}
	// 错误响应同样带头（401 路径）。
	h2 := newSecHarness(t, func(s *api.Server) { s.APIKey = "master" })
	code, hdr, _ := h2.do(t, "GET", "/v1/admin/api-keys", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("受保护接口应 401，实际 %d", code)
	}
	if hdr.Get("X-Content-Type-Options") != "nosniff" || hdr.Get("X-Frame-Options") != "DENY" {
		t.Error("错误响应也应带安全头")
	}
}

func TestSecurity_SSE端点豁免安全头(t *testing.T) {
	// hosted 流式端点（/sse/、/ws/）不加帧/来源策略头（保留自有 CORS 语义）。
	hs := hosted.NewServer(nil)
	hs.Tokens = func(_ context.Context, channelID string) (string, bool) {
		return "sek", channelID == "ch1"
	}
	h := newSecHarness(t, func(s *api.Server) { s.Hosted = hs })
	code, hdr, _ := h.do(t, "GET", "/sse/ch1?token=bad", "", nil) // 错 token → 401，不进入流
	if code != http.StatusUnauthorized {
		t.Fatalf("错 token 应 401，实际 %d", code)
	}
	if hdr.Get("X-Frame-Options") != "" || hdr.Get("X-Content-Type-Options") != "" {
		t.Error("SSE 端点应豁免安全头中间件")
	}
	// 对照：非流式路径仍带头。
	_, hdr2, _ := h.do(t, "GET", "/healthz", "", nil)
	if hdr2.Get("X-Frame-Options") != "DENY" {
		t.Error("普通路径仍应带头")
	}
}

// —— 修复 1：登录爆破限流 ——

func TestLogin_限流429(t *testing.T) {
	// 注入 3 次/分钟额度，快速验证超限 429。
	h := newSecHarness(t, func(s *api.Server) {
		if err := auth.EnsureSeedUser(context.Background(), s.Store); err != nil {
			t.Fatal(err)
		}
		s.LoginLimiter = auth.NewLoginLimiter(3)
	})
	login := map[string]any{"username": auth.SeedUsername, "password": "错误口令"}
	for i := 0; i < 3; i++ {
		code, _, raw := h.do(t, "POST", "/v1/auth/login", "", login)
		if code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次错误口令应 401，实际 %d %s", i+1, code, raw)
		}
	}
	// 第 4 次起超限：429 + Retry-After。
	code, hdr, raw := h.do(t, "POST", "/v1/auth/login", "", login)
	if code != http.StatusTooManyRequests {
		t.Fatalf("超限应 429，实际 %d %s", code, raw)
	}
	if hdr.Get("Retry-After") == "" {
		t.Error("429 应带 Retry-After")
	}
	if !strings.Contains(raw, "登录尝试过于频繁") {
		t.Errorf("429 文案不符: %s", raw)
	}
	// 继续尝试仍 429（额度不恢复）。
	if code, _, _ := h.do(t, "POST", "/v1/auth/login", "", login); code != http.StatusTooManyRequests {
		t.Error("超限后应持续 429")
	}
	// 不同用户名各自计数（IP+用户名键）。
	code, _, _ = h.do(t, "POST", "/v1/auth/login", "", map[string]any{"username": "ghost", "password": "x"})
	if code != http.StatusUnauthorized {
		t.Errorf("不同用户名应独立额度，应 401，实际 %d", code)
	}
	// 正确口令同样消耗额度（限流先于校验）：admin 已超限，即使口令对也 429。
	code, _, _ = h.do(t, "POST", "/v1/auth/login", "", map[string]any{"username": auth.SeedUsername, "password": auth.SeedPassword})
	if code != http.StatusTooManyRequests {
		t.Errorf("已超限用户即使口令正确也应 429，实际 %d", code)
	}
}

// —— 修复 2：callback_url SSRF ——

func TestCallbackURL_私网拒绝(t *testing.T) {
	bad := []string{
		"http://127.0.0.1:9/hook",           // 环回
		"http://localhost/hook",             // 本机名
		"http://10.0.0.1:8080/hook",         // RFC1918
		"http://192.168.1.1/hook",           // RFC1918
		"http://172.16.0.1/hook",            // RFC1918
		"http://169.254.169.254/meta-data/", // 链路本地（云元数据）
		"http://[::1]/hook",                 // IPv6 环回
		"http://0.0.0.0/hook",               // 未指定
		"http://foo.local/hook",             // mDNS 本机后缀
		"http://metadata.google.internal/",  // 内部后缀
		"ftp://203.0.113.7/hook",            // 非 http/https
		"http://user:pass@203.0.113.7/x",    // 携带用户信息
		"notaurl",                           // 非法 URL
	}
	for _, u := range bad {
		if err := engine.ValidateCallbackURL(u); err == nil {
			t.Errorf("应拒绝 %q", u)
		}
	}
	// 公网地址放行（TEST-NET-3 字面 IP，不依赖 DNS）。
	if err := engine.ValidateCallbackURL("https://203.0.113.7/hook"); err != nil {
		t.Errorf("公网地址应放行: %v", err)
	}
}

func TestCallbackURL_放行开关(t *testing.T) {
	// allow_private_callbacks 过渡开关（环境变量）：true 时放行私网回调。
	t.Setenv("HERALD_ALLOW_PRIVATE_CALLBACKS", "true")
	if err := engine.ValidateCallbackURL("http://127.0.0.1:9/hook"); err != nil {
		t.Errorf("开关开启后应放行私网回调: %v", err)
	}
	// 非 http/https 与非法 URL 仍然拒绝（开关不放宽协议）。
	if err := engine.ValidateCallbackURL("ftp://127.0.0.1/x"); err == nil {
		t.Error("开关不应放行非 http/https")
	}
}

func TestCallbackURL_API层拒绝(t *testing.T) {
	h := newSecHarness(t, nil)
	// 私网回调 → 400（入队前即拒绝）。
	code, _, raw := h.do(t, "POST", "/v1/notify", "", map[string]any{
		"route_id": "r1", "callback_url": "http://169.254.169.254/latest/meta-data/",
	})
	if code != http.StatusBadRequest || !strings.Contains(raw, "callback_url") {
		t.Fatalf("私网 callback_url 应 400 + callback_url 文案，实际 %d %s", code, raw)
	}
	// 公网回调通过 URL 校验（后续因路由不存在报 400，但错误与 callback_url 无关）。
	_, _, raw = h.do(t, "POST", "/v1/notify", "", map[string]any{
		"route_id": "r1", "callback_url": "https://203.0.113.7/hook",
	})
	if strings.Contains(raw, "callback_url") {
		t.Fatalf("公网 callback_url 不应被 URL 校验拒绝: %s", raw)
	}
}
