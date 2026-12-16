package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/auth"
	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/hosted"
	"github.com/hi-mr-wind/herald/internal/store"
)

// 登录 / 会话 / API Key 管理（薄适配：核心逻辑在 internal/auth）。
// 端点形状与 web 前端契约（web/src/api/types.ts、client.ts）严格一致。

// loginResult 是 POST /v1/auth/login 的响应（web 契约 LoginResult）。
type loginResult struct {
	Token              string `json:"token"`
	Username           string `json:"username"`
	MustChangePassword bool   `json:"must_change_password"`
}

// apiKeyInfo 是 API Key 的列表/创建响应（web 契约 ApiKeyInfo）。
type apiKeyInfo struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	Revoked    bool       `json:"revoked"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// apiKeyCreated 是创建响应：ApiKeyInfo 字段 + 一次性明文 key（web 契约 ApiKeyCreated）。
type apiKeyCreated struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	Revoked    bool       `json:"revoked"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	Key        string     `json:"key"` // 明文，仅创建响应出现一次
}

func (s *Server) registerAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /v1/auth/change-password", s.handleChangePassword)
	mux.HandleFunc("POST /v1/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /v1/admin/api-keys", s.handleListAPIKeys)
	mux.HandleFunc("POST /v1/admin/api-keys", s.handleCreateAPIKey)
	mux.HandleFunc("DELETE /v1/admin/api-keys/{id}", s.handleRevokeAPIKey)
}

// —— context 身份（actor/kind，审计与日志用）——

// authCtxKey 是鉴权身份在请求上下文中的 key（包内私有）。
type authCtxKey struct{}

// authIdentity 是鉴权结果：actor（用户名 / key 名 / master_key）与凭据类型。
type authIdentity struct {
	Actor string
	Kind  string // auth.KindSession / KindAPIKey / KindMasterKey
}

// ActorFrom 从请求上下文取操作者（未登录/未注入返回 ""）。审计与访问日志用。
func ActorFrom(ctx context.Context) string {
	return identityFrom(ctx).Actor
}

// identityFrom 取完整鉴权身份（未注入返回零值）。
func identityFrom(ctx context.Context) authIdentity {
	if v, ok := ctx.Value(authCtxKey{}).(authIdentity); ok {
		return v
	}
	return authIdentity{}
}

// withActor 给请求注入身份（登录发生在鉴权之前，登录审计需要操作者）。
func withActor(r *http.Request, actor string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), authCtxKey{}, authIdentity{Actor: actor}))
}

// —— handlers ——

// handleLogin POST /v1/auth/login {username,password} → {token,username,must_change_password}。
// 登录爆破防护：每 IP+用户名 令牌桶限流（internal/auth，默认 10 次/分钟），超限 429。
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式错误")
		return
	}
	// 限流先于凭据校验：错误口令同样消耗额度，爆破无法靠失败请求绕过。
	if !s.loginLimiter().Allow(auth.LoginRateKey(clientIP(r), req.Username)) {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusTooManyRequests, "登录尝试过于频繁，请稍后再试")
		return
	}
	token, user, err := auth.Login(r.Context(), s.Store, req.Username, req.Password)
	if err != nil {
		if errors.Is(err, auth.ErrUnauthorized) {
			// 凭据错误统一"用户名或密码错误"，不泄露用户是否存在。
			s.audit(withActor(r, req.Username), "auth.login_failed", "user", req.Username, "")
			writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
			return
		}
		writeErr(w, http.StatusInternalServerError, "内部错误")
		return
	}
	s.audit(withActor(r, user.Username), "auth.login", "user", user.Username, "")
	writeJSON(w, http.StatusOK, loginResult{
		Token:              token,
		Username:           user.Username,
		MustChangePassword: user.MustChangePassword,
	})
}

// handleChangePassword POST /v1/auth/change-password {old_password,new_password}（需会话 Bearer）。
// 成功后作废当前会话（Store 无法按用户枚举会话，其余并存会话等 7 天自然过期）。
func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	ident := identityFrom(r.Context())
	if ident.Kind != auth.KindSession || ident.Actor == "" {
		writeErr(w, http.StatusBadRequest, "修改密码需要会话登录")
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式错误")
		return
	}
	if err := auth.ChangePassword(r.Context(), s.Store, ident.Actor, req.OldPassword, req.NewPassword); err != nil {
		s.audit(r, "auth.change_password_failed", "user", ident.Actor, "")
		switch {
		case errors.Is(err, auth.ErrOldPassword):
			writeErr(w, http.StatusBadRequest, "旧密码错误")
		case errors.Is(err, auth.ErrWeakPassword):
			writeErr(w, http.StatusBadRequest, "新密码至少 6 位")
		case errors.Is(err, auth.ErrUserNotFound):
			writeErr(w, http.StatusNotFound, "用户不存在")
		default:
			writeErr(w, http.StatusInternalServerError, "内部错误")
		}
		return
	}
	// 作废该用户全部会话（受限于 Store 接口：这里删除当前会话，汇报注明）。
	if bearer := bearerToken(r); bearer != "" {
		_ = auth.Logout(r.Context(), s.Store, auth.TokenHash(bearer))
	}
	s.audit(r, "auth.change_password", "user", ident.Actor, "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleLogout POST /v1/auth/logout：作废当前会话（尽力而为，始终 200）。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if bearer := bearerToken(r); bearer != "" {
		if err := auth.Logout(r.Context(), s.Store, auth.TokenHash(bearer)); err != nil {
			writeErr(w, http.StatusInternalServerError, "内部错误")
			return
		}
		s.audit(r, "auth.logout", "session", ActorFrom(r.Context()), "")
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleListAPIKeys GET /v1/admin/api-keys → [ApiKeyInfo]（不含明文 key）。
func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.Store.ListAPIKeys(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取 API Key 列表失败")
		return
	}
	out := make([]apiKeyInfo, 0, len(keys))
	for _, k := range keys {
		out = append(out, toAPIKeyInfo(k))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleCreateAPIKey POST /v1/admin/api-keys {name} → 201 ApiKeyCreated（含一次性明文 key）。
// 明文格式 "pk_"+32hex；落库 sha256 明文与前 8 位 prefix。
func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式错误")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "name 必填")
		return
	}
	plain, keyHash, keyPrefix, err := auth.NewAPIKey()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "内部错误")
		return
	}
	rec := store.APIKey{
		ID:        core.NewID("key"),
		Name:      name,
		KeyHash:   keyHash,
		KeyPrefix: keyPrefix,
		CreatedAt: time.Now(),
	}
	if err := s.Store.CreateAPIKey(r.Context(), rec); err != nil {
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "api_key.create", "api_key", rec.ID, name)
	writeJSON(w, http.StatusCreated, apiKeyCreated{ // 明文 key 仅此一次
		ID: rec.ID, Name: rec.Name, KeyPrefix: rec.KeyPrefix,
		Revoked: rec.Revoked, CreatedAt: rec.CreatedAt, LastUsedAt: rec.LastUsedAt,
		Key: plain,
	})
}

// handleRevokeAPIKey DELETE /v1/admin/api-keys/{id} → 204（吊销后该 key 立即 401）。
func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Store.RevokeAPIKey(r.Context(), id); err != nil {
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "api_key.revoke", "api_key", id, "")
	w.WriteHeader(http.StatusNoContent)
}

func toAPIKeyInfo(k store.APIKey) apiKeyInfo {
	return apiKeyInfo{
		ID: k.ID, Name: k.Name, KeyPrefix: k.KeyPrefix,
		Revoked: k.Revoked, CreatedAt: k.CreatedAt, LastUsedAt: k.LastUsedAt,
	}
}

// —— 中间件 ——

// authMiddleware 校验 Bearer（会话 token ∪ API Key ∪ 主密钥），白名单直接放行。
// 鉴权成功把 actor/kind 写入请求上下文（ActorFrom 读取，审计/访问日志用）。
//
// 兼容旧部署（HERALD_API_KEY 未配置即开放的旧语义）：未配置任何凭据主体
// （无主密钥、无用户、无 API Key）且请求不带 Authorization 时不鉴权。
// 其余情况一律鉴权：失败 401 {"error":"未登录或凭据无效"}。
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if authWhitelisted(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		bearer := bearerToken(r)
		masterKey := s.masterKey()
		actor, kind, err := auth.Authenticate(r.Context(), s.Store, bearer, masterKey)
		if err != nil {
			if bearer == "" && masterKey == "" && !s.hasAuthPrincipal(r.Context()) {
				next.ServeHTTP(w, r) // 旧版开放模式（无任何凭据配置）
				return
			}
			if errors.Is(err, auth.ErrUnauthorized) {
				writeErr(w, http.StatusUnauthorized, "未登录或凭据无效")
				return
			}
			writeErr(w, http.StatusInternalServerError, "内部错误")
			return
		}
		if b, ok := r.Context().Value(actorBoxKey{}).(*actorBox); ok {
			b.actor = actor // 回填外层访问日志的可变槽（logging(auth(mux)) 链）
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authCtxKey{}, authIdentity{Actor: actor, Kind: kind})))
	})
}

// authWhitelisted 白名单（免鉴权）：健康检查、登录接口、SPA 页面与静态资源、
// hosted 连接端点（/sse、/ws —— 渠道级 token 鉴权在 hosted 运行时内做）、
// 资产公开读（GET /v1/assets/{id} —— 前端 <img> 直连；POST /v1/assets 不在
// 此列：前缀带尾斜杠，/v1/assets 本体仍鉴权）。
//
// 管理台 public/ 下的根级品牌资源（logo/icon/favicon）必须免鉴权：登录页在
// 拿到 token 之前就要显示 logo，浏览器也不会给 <img>/favicon 带 Bearer 头。
func authWhitelisted(path string) bool {
	switch path {
	case "/healthz", "/v1/auth/login", "/", "/admin",
		"/favicon.ico", "/favicon.svg", "/logo.svg", "/logo-dark.svg", "/icon.svg":
		return true
	}
	if strings.HasPrefix(path, hosted.SSEPathPrefix) || strings.HasPrefix(path, hosted.WSPathPrefix) {
		return true
	}
	if strings.HasPrefix(path, "/v1/assets/") {
		return true
	}
	return strings.HasPrefix(path, "/assets/")
}

// bearerToken 解析 Authorization: Bearer <token>（scheme 大小写不敏感）；无则返回空。
func bearerToken(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// masterKey 主密钥：优先 Server.APIKey，兼容旧环境变量 HERALD_API_KEY。
func (s *Server) masterKey() string {
	if s.APIKey != "" {
		return s.APIKey
	}
	return os.Getenv("HERALD_API_KEY")
}

// loginLimiter 懒初始化登录限流器（每 Server 实例一个）。
// Server.LoginLimiter 可预注入自定义额度（测试/部署调参）。
func (s *Server) loginLimiter() *auth.LoginLimiter {
	s.loginOnce.Do(func() {
		if s.LoginLimiter == nil {
			s.LoginLimiter = auth.NewLoginLimiter(0)
		}
	})
	return s.LoginLimiter
}

// hasAuthPrincipal 判断是否已配置任何凭据主体（用户或 API Key）。
// 旧版开放模式的判定依据；Store 契约无法枚举用户，以种子用户 admin 是否存在为准。
func (s *Server) hasAuthPrincipal(ctx context.Context) bool {
	if _, err := s.Store.GetUser(ctx, auth.SeedUsername); !errors.Is(err, store.ErrNotFound) {
		return true // 有用户，或查询异常（安全起见按已配置处理）
	}
	if keys, err := s.Store.ListAPIKeys(ctx); err == nil && len(keys) > 0 {
		return true
	}
	return false
}
