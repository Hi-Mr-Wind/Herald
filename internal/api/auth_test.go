package api_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/auth"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// —— 登录鉴权 API 级测试（memstore；自包含 harness，不依赖其他用例文件）——

type authHarness struct {
	ts *httptest.Server
	st *memstore.MemStore
}

// newAuthHarness 构建被测服务。seed=true 时预置种子用户（凭据主体 → 强制鉴权）；
// masterKey 非空启用主密钥（同为强制鉴权）；两者皆空即旧版开放模式。
func newAuthHarness(t *testing.T, masterKey string, seed bool) *authHarness {
	t.Helper()
	st := memstore.New()
	if seed {
		if err := auth.EnsureSeedUser(context.Background(), st); err != nil {
			t.Fatal(err)
		}
	}
	ts := httptest.NewServer((&api.Server{Store: st, APIKey: masterKey}).Handler())
	t.Cleanup(ts.Close)
	return &authHarness{ts: ts, st: st}
}

// do 发一次请求；bearer 为空则不带 Authorization。返回状态码与响应原文。
func (h *authHarness) do(t *testing.T, method, path, bearer string, body any) (int, string) {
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
	return resp.StatusCode, string(b)
}

func authDecodeMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("响应应为 JSON 对象: %q (%v)", raw, err)
	}
	return out
}

func authDecodeSlice(t *testing.T, raw string) []map[string]any {
	t.Helper()
	out := []map[string]any{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("响应应为 JSON 数组: %q (%v)", raw, err)
	}
	return out
}

// login 登录并返回 token（失败即终止）。
func (h *authHarness) login(t *testing.T, username, password string) string {
	t.Helper()
	code, raw := h.do(t, "POST", "/v1/auth/login", "", map[string]any{"username": username, "password": password})
	if code != http.StatusOK {
		t.Fatalf("登录应 200: %d %s", code, raw)
	}
	token, _ := authDecodeMap(t, raw)["token"].(string)
	if token == "" {
		t.Fatal("登录响应缺少 token")
	}
	return token
}

// —— 白名单 ——

func TestAuth_白名单放行与非白名单401(t *testing.T) {
	h := newAuthHarness(t, "master-secret", true) // 强制鉴权模式

	// 白名单免凭据放行。
	for _, p := range []string{"/healthz", "/", "/admin", "/favicon.ico", "/assets/不存在的资源.js"} {
		if code, _ := h.do(t, "GET", p, "", nil); code == http.StatusUnauthorized {
			t.Fatalf("%s 白名单应放行，得到 401", p)
		}
	}
	// 登录接口本身免鉴权（无 Bearer 也能登录）。
	if code, raw := h.do(t, "POST", "/v1/auth/login", "", map[string]any{"username": auth.SeedUsername, "password": auth.SeedPassword}); code != http.StatusOK {
		t.Fatalf("登录接口应免鉴权: %d %s", code, raw)
	}

	// 非白名单 + 无凭据 → 401。
	code, raw := h.do(t, "GET", "/v1/admin/api-keys", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("受保护接口应 401: %d %s", code, raw)
	}
	if authDecodeMap(t, raw)["error"] != "未登录或凭据无效" {
		t.Fatalf("401 错误文案不符: %s", raw)
	}
	// 错误凭据同样 401。
	if code, _ := h.do(t, "GET", "/v1/admin/api-keys", "junk-token", nil); code != http.StatusUnauthorized {
		t.Fatalf("错误凭据应 401: %d", code)
	}
}

// —— 登录 / 会话 ——

func TestAuth_登录成功失败与会话认证(t *testing.T) {
	h := newAuthHarness(t, "", true) // 仅种子用户（无主密钥）→ 同样强制鉴权

	// 失败：口令错误/用户不存在，消息统一且不泄露。
	for _, tc := range []struct{ user, pw string }{
		{auth.SeedUsername, "错误口令"}, {"ghost", auth.SeedPassword},
	} {
		code, raw := h.do(t, "POST", "/v1/auth/login", "", map[string]any{"username": tc.user, "password": tc.pw})
		if code != http.StatusUnauthorized || authDecodeMap(t, raw)["error"] != "用户名或密码错误" {
			t.Fatalf("登录失败应 401 + 统一文案: %d %s", code, raw)
		}
	}

	// 成功：web 契约 LoginResult。
	code, raw := h.do(t, "POST", "/v1/auth/login", "", map[string]any{"username": auth.SeedUsername, "password": auth.SeedPassword})
	if code != http.StatusOK {
		t.Fatalf("登录应 200: %d %s", code, raw)
	}
	res := authDecodeMap(t, raw)
	token, _ := res["token"].(string)
	if token == "" || res["username"] != auth.SeedUsername {
		t.Fatalf("登录响应不符: %s", raw)
	}
	if res["must_change_password"] != true {
		t.Fatalf("首次登录应要求改密: %s", raw)
	}

	// 会话 token 通过鉴权。
	if code, raw := h.do(t, "GET", "/v1/admin/api-keys", token, nil); code != http.StatusOK {
		t.Fatalf("会话 token 应通过: %d %s", code, raw)
	}
	// 伪造 token → 401。
	if code, _ := h.do(t, "GET", "/v1/admin/api-keys", strings.Repeat("f", 64), nil); code != http.StatusUnauthorized {
		t.Fatalf("伪造 token 应 401: %d", code)
	}
}

// —— 首次登录强制改密 ——

func TestAuth_首次改密流程与旧密码失效(t *testing.T) {
	h := newAuthHarness(t, "", true)
	token := h.login(t, auth.SeedUsername, auth.SeedPassword)

	// 新口令不合规 → 400。
	if code, raw := h.do(t, "POST", "/v1/auth/change-password", token, map[string]any{"old_password": auth.SeedPassword, "new_password": "12345"}); code != http.StatusBadRequest {
		t.Fatalf("弱新口令应 400: %d %s", code, raw)
	}
	// 旧口令错误 → 400。
	if code, raw := h.do(t, "POST", "/v1/auth/change-password", token, map[string]any{"old_password": "错的", "new_password": "newpass1"}); code != http.StatusBadRequest {
		t.Fatalf("旧口令错误应 400: %d %s", code, raw)
	}
	// 改密成功 → 200。
	if code, raw := h.do(t, "POST", "/v1/auth/change-password", token, map[string]any{"old_password": auth.SeedPassword, "new_password": "newpass1"}); code != http.StatusOK {
		t.Fatalf("改密应 200: %d %s", code, raw)
	}
	// 作废会话：改密所用 token 立即失效。
	if code, _ := h.do(t, "GET", "/v1/admin/api-keys", token, nil); code != http.StatusUnauthorized {
		t.Fatalf("改密后旧会话应作废: %d", code)
	}
	// 旧口令失效。
	if code, _ := h.do(t, "POST", "/v1/auth/login", "", map[string]any{"username": auth.SeedUsername, "password": auth.SeedPassword}); code != http.StatusUnauthorized {
		t.Fatalf("改密后旧口令应失效: %d", code)
	}
	// 新口令登录：不再要求改密。
	code, raw := h.do(t, "POST", "/v1/auth/login", "", map[string]any{"username": auth.SeedUsername, "password": "newpass1"})
	if code != http.StatusOK {
		t.Fatalf("新口令应可登录: %d %s", code, raw)
	}
	if authDecodeMap(t, raw)["must_change_password"] != false {
		t.Fatalf("改密后 must_change_password 应为 false: %s", raw)
	}
	// 改密需会话：API Key 不能改用户口令。
	token2 := h.login(t, auth.SeedUsername, "newpass1")
	code2, raw2 := h.do(t, "POST", "/v1/admin/api-keys", token2, map[string]any{"name": "kk"})
	if code2 != http.StatusCreated {
		t.Fatalf("建 key 准备失败: %d %s", code2, raw2)
	}
	created := authDecodeMap(t, raw2)
	key, _ := created["key"].(string)
	if key == "" {
		t.Fatalf("创建响应缺少明文 key: %s", raw2)
	}
	if code3, raw3 := h.do(t, "POST", "/v1/auth/change-password", key, map[string]any{"old_password": "newpass1", "new_password": "newpass2"}); code3 != http.StatusBadRequest {
		t.Fatalf("API Key 改密应 400: %d %s", code3, raw3)
	}
}

// —— 登出 ——

func TestAuth_登出后token失效(t *testing.T) {
	h := newAuthHarness(t, "", true)
	token := h.login(t, auth.SeedUsername, auth.SeedPassword)

	if code, _ := h.do(t, "GET", "/v1/admin/api-keys", token, nil); code != http.StatusOK {
		t.Fatal("登出前 token 应有效")
	}
	if code, raw := h.do(t, "POST", "/v1/auth/logout", token, nil); code != http.StatusOK {
		t.Fatalf("登出应 200: %d %s", code, raw)
	}
	if code, _ := h.do(t, "GET", "/v1/admin/api-keys", token, nil); code != http.StatusUnauthorized {
		t.Fatalf("登出后 token 应 401: %d", code)
	}
}

// —— API Key 全链路 ——

func TestAuth_APIKey创建认证吊销401(t *testing.T) {
	h := newAuthHarness(t, "", true)
	token := h.login(t, auth.SeedUsername, auth.SeedPassword)

	// 创建：201，响应含一次性明文 key。
	code, raw := h.do(t, "POST", "/v1/admin/api-keys", token, map[string]any{"name": "ci-pipeline"})
	if code != http.StatusCreated {
		t.Fatalf("创建应 201: %d %s", code, raw)
	}
	created := authDecodeMap(t, raw)
	key, _ := created["key"].(string)
	if !strings.HasPrefix(key, "pk_") || len(key) != len("pk_")+32 {
		t.Fatalf("key 格式应为 pk_+32hex: %q", key)
	}
	if rawHex := strings.TrimPrefix(key, "pk_"); len(rawHex) != 32 {
		t.Fatalf("随机部分应 32 hex: %q", key)
	} else if _, err := hex.DecodeString(rawHex); err != nil {
		t.Fatalf("随机部分应为 hex: %v", err)
	}
	if created["key_prefix"] != key[:8] || created["name"] != "ci-pipeline" || created["revoked"] != false {
		t.Fatalf("创建响应字段不符: %s", raw)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatal("创建响应缺少 id")
	}

	// 列表：ApiKeyInfo[]，不含明文 key。
	code, raw = h.do(t, "GET", "/v1/admin/api-keys", token, nil)
	if code != http.StatusOK {
		t.Fatalf("列表应 200: %d %s", code, raw)
	}
	list := authDecodeSlice(t, raw)
	if len(list) != 1 {
		t.Fatalf("应有 1 个 key: %s", raw)
	}
	if _, has := list[0]["key"]; has {
		t.Fatalf("列表不得出现明文 key: %s", raw)
	}
	if list[0]["id"] != id || list[0]["key_prefix"] != key[:8] {
		t.Fatalf("列表字段不符: %s", raw)
	}

	// 用 API Key 认证（程序化接入）。
	if code, raw := h.do(t, "GET", "/v1/admin/api-keys", key, nil); code != http.StatusOK {
		t.Fatalf("API Key 应通过鉴权: %d %s", code, raw)
	}

	// 吊销：204；随后立即 401。
	if code, _ := h.do(t, "DELETE", "/v1/admin/api-keys/"+id, token, nil); code != http.StatusNoContent {
		t.Fatalf("吊销应 204: %d", code)
	}
	if code, _ := h.do(t, "GET", "/v1/admin/api-keys", key, nil); code != http.StatusUnauthorized {
		t.Fatalf("吊销后 API Key 应 401: %d", code)
	}
	if code, _ := h.do(t, "DELETE", "/v1/admin/api-keys/不存在", token, nil); code != http.StatusNotFound {
		t.Fatalf("吊销不存在的 key 应 404: %d", code)
	}
}

// —— 主密钥兼容 ——

func TestAuth_主密钥兼容(s *testing.T) {
	s.Run("Server.APIKey", func(t *testing.T) {
		h := newAuthHarness(t, "master-secret", false) // 无用户，仅主密钥
		if code, _ := h.do(t, "GET", "/v1/admin/api-keys", "", nil); code != http.StatusUnauthorized {
			t.Fatalf("无凭据应 401: %d", code)
		}
		if code, _ := h.do(t, "GET", "/v1/admin/api-keys", "master-secret", nil); code != http.StatusOK {
			t.Fatalf("主密钥应通过: %d", code)
		}
		if code, _ := h.do(t, "GET", "/v1/admin/api-keys", "wrong", nil); code != http.StatusUnauthorized {
			t.Fatalf("错误主密钥应 401: %d", code)
		}
	})
	s.Run("旧环境变量HERALD_API_KEY", func(t *testing.T) {
		t.Setenv("HERALD_API_KEY", "env-secret")
		h := newAuthHarness(t, "", false) // Server.APIKey 为空 → 回退环境变量
		if code, _ := h.do(t, "GET", "/v1/admin/api-keys", "", nil); code != http.StatusUnauthorized {
			t.Fatalf("无凭据应 401: %d", code)
		}
		if code, _ := h.do(t, "GET", "/v1/admin/api-keys", "env-secret", nil); code != http.StatusOK {
			t.Fatalf("环境变量主密钥应通过: %d", code)
		}
	})
}

// —— 旧版开放模式（HERALD_API_KEY 未配置即开放的兼容语义）——

func TestAuth_未配置凭据时保持旧版开放(t *testing.T) {
	h := newAuthHarness(t, "", false) // 无主密钥、无用户、无 API Key
	for _, p := range []string{"/healthz", "/v1/admin/api-keys", "/v1/admin/channels"} {
		if code, _ := h.do(t, "GET", p, "", nil); code == http.StatusUnauthorized {
			t.Fatalf("旧版开放模式不应 401: %s", p)
		}
	}
}
