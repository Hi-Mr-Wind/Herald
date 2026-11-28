// Package auth 实现登录鉴权核心逻辑：种子用户、会话登录、改密、API Key 与主密钥认证。
//
// 会话 token 用 crypto/rand 生成（32 字节的 hex，共 64 字符），仅以
// SHA-256 哈希落库（Session.TokenHash），明文只在登录响应出现一次；
// API Key 同理（明文 "pk_"+32hex 仅创建响应出现一次，落库 KeyHash/KeyPrefix）。
//
// 所有错误可判定（errors.Is）：ErrUnauthorized / ErrBadCredentials /
// ErrOldPassword / ErrWeakPassword / ErrUserNotFound / ErrMustChange。
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/hi-mr-wind/herald/internal/store"
)

const (
	// SessionTTL 会话有效期：7 天。
	SessionTTL = 7 * 24 * time.Hour

	// SeedUsername 种子管理员用户名。
	SeedUsername = "admin"
	// SeedPassword 种子管理员初始口令（首次登录强制改密）。
	SeedPassword = "123456"

	// MinPasswordLength 新口令最小长度（与 web 端 MIN_PASSWORD_LENGTH 一致）。
	MinPasswordLength = 6

	// APIKeyPlainPrefix 是明文 API Key 的固定前缀（"pk_"+32hex）。
	APIKeyPlainPrefix = "pk_"

	// KindSession / KindAPIKey / KindMasterKey 是 Authenticate 返回的凭据类型。
	KindSession   = "session"
	KindAPIKey    = "api_key"
	KindMasterKey = "master_key"

	tokenBytes  = 32 // 会话 token 随机字节数
	apiKeyBytes = 16 // API Key 随机字节数（16 字节 → 32 个 hex 字符）
)

// authError：固定消息 + 可判定哨兵链（errors.Is 同时匹配自身与 wraps）。
type authError struct {
	msg   string
	wraps error
}

func (e *authError) Error() string { return e.msg }
func (e *authError) Unwrap() error { return e.wraps }

var (
	// ErrUnauthorized 凭据缺失或无效（会话过期/已登出、API Key 已吊销、主密钥不匹配）。
	// HTTP 中间件映射为 401 "未登录或凭据无效"。
	ErrUnauthorized = errors.New("未登录或凭据无效")

	// ErrBadCredentials 登录失败：用户不存在或口令错误，恒定消息"用户名或密码错误"，
	// 不泄露是哪一个错（errors.Is(err, ErrUnauthorized) 亦成立）。
	ErrBadCredentials = &authError{msg: "用户名或密码错误", wraps: ErrUnauthorized}

	// ErrOldPassword 修改密码时旧口令错误（errors.Is(err, ErrBadCredentials) 亦成立）。
	ErrOldPassword = &authError{msg: "旧密码错误", wraps: ErrBadCredentials}

	// ErrWeakPassword 新口令不合规（长度 < MinPasswordLength）。
	ErrWeakPassword = errors.New("新密码至少 6 位")

	// ErrUserNotFound 目标用户不存在。
	ErrUserNotFound = errors.New("用户不存在")

	// ErrMustChange 用户处于"必须改密"状态的哨兵错误。本实现中该状态经
	// Login 响应的 must_change_password 标志驱动前端改密流程（web 登录卡
	// 片强制改密）；哨兵保留给调用方做流程判定（如需服务端 403 强制拦
	// 截，可直接复用它）。
	ErrMustChange = errors.New("请先修改初始密码")
)

// EnsureSeedUser 在没有用户时创建种子管理员 admin/123456（MustChangePassword=true）。
// 幂等：admin 已存在时不动其口令。
//
// 注：Store 契约只有按名查询的 GetUser（无 ListUsers），"无任何用户"以种子
// 用户 admin 是否存在为准。
func EnsureSeedUser(ctx context.Context, st store.Store) error {
	if _, err := st.GetUser(ctx, SeedUsername); err == nil {
		return nil // 已有种子用户
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(SeedPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("生成种子口令哈希: %w", err)
	}
	now := time.Now()
	return st.UpsertUser(ctx, store.User{
		Username:           SeedUsername,
		PasswordHash:       string(hash),
		MustChangePassword: true,
		CreatedAt:          now,
		UpdatedAt:          now,
	})
}

// Login 校验用户名口令并签发会话：生成 32 字节随机 token（hex），
// 以 sha256(token) 存 Session.TokenHash，7 天过期。
// 凭据错误恒返回 ErrBadCredentials（消息"用户名或密码错误"，不泄露哪个错）。
func Login(ctx context.Context, st store.Store, username, password string) (string, store.User, error) {
	u, err := st.GetUser(ctx, username)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", store.User{}, ErrBadCredentials
	case err != nil:
		return "", store.User{}, err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		return "", store.User{}, ErrBadCredentials
	}
	token, err := newToken()
	if err != nil {
		return "", store.User{}, err
	}
	now := time.Now()
	if err := st.CreateSession(ctx, store.Session{
		TokenHash: TokenHash(token),
		Username:  u.Username,
		ExpiresAt: now.Add(SessionTTL),
		CreatedAt: now,
	}); err != nil {
		return "", store.User{}, err
	}
	return token, *u, nil
}

// ChangePassword 校验旧口令、新口令长度（≥ MinPasswordLength）后换哈希并把
// MustChangePassword 置 false（UpsertUser 即可，同事务语义）。
// 错误：ErrUserNotFound / ErrOldPassword / ErrWeakPassword。
//
// 作废会话：Store 契约无法按用户枚举/删除会话，由 API 层在改密成功后删除
// 当前会话（internal/api/auth.go 的 change-password handler）；其余并存会话
// 只能等 7 天自然过期 —— 全量作废需要 Store 增加 DeleteSessionsByUser。
func ChangePassword(ctx context.Context, st store.Store, username, oldPw, newPw string) error {
	u, err := st.GetUser(ctx, username)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrUserNotFound
	case err != nil:
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(oldPw)) != nil {
		return ErrOldPassword
	}
	if utf8.RuneCountInString(newPw) < MinPasswordLength {
		return ErrWeakPassword
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPw), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("生成新口令哈希: %w", err)
	}
	now := time.Now()
	u.PasswordHash = string(hash)
	u.MustChangePassword = false
	u.UpdatedAt = now
	return st.UpsertUser(ctx, *u)
}

// Logout 作废一个会话（入参为 token 的哈希，见 TokenHash）。
func Logout(ctx context.Context, st store.Store, tokenHash string) error {
	return st.DeleteSession(ctx, tokenHash)
}

// Authenticate 依次尝试三种凭据，返回 (actor, kind, err)：
//
//	① sha256(bearer) 查 Session（过期→删除失效）→ (username, KindSession)；
//	② sha256(bearer) 查 API Key（Revoked→拒绝；命中更新 last_used）→ (key.Name, KindAPIKey)；
//	③ 主密钥：masterKey 非空且与 bearer 相等（常数时间比较）→ ("master_key", KindMasterKey)。
//
// 都不匹配返回 ErrUnauthorized；空 bearer 永不通过。
func Authenticate(ctx context.Context, st store.Store, bearer, masterKey string) (string, string, error) {
	if bearer == "" {
		return "", "", ErrUnauthorized
	}
	hash := TokenHash(bearer)

	// ① 会话 token
	if sess, err := st.GetSession(ctx, hash); err == nil {
		if time.Now().After(sess.ExpiresAt) {
			_ = st.DeleteSession(ctx, hash) // 过期即失效
			return "", "", ErrUnauthorized
		}
		return sess.Username, KindSession, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", "", err
	}

	// ② API Key
	if k, err := st.GetAPIKeyByHash(ctx, hash); err == nil {
		if k.Revoked {
			return "", "", ErrUnauthorized
		}
		_ = st.TouchAPIKey(ctx, k.ID, time.Now())
		return k.Name, KindAPIKey, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", "", err
	}

	// ③ 主密钥（兼容旧环境变量语义：HERALD_API_KEY）
	if masterKey != "" && subtle.ConstantTimeCompare([]byte(bearer), []byte(masterKey)) == 1 {
		return "master_key", KindMasterKey, nil
	}
	return "", "", ErrUnauthorized
}

// CheckMustChange 在用户处于"必须改密"状态时返回 ErrMustChange，否则 nil。
// 供调用方做流程判定（如需服务端强制拦截，可在中间件/处理器复用它返回 403）。
func CheckMustChange(u store.User) error {
	if u.MustChangePassword {
		return ErrMustChange
	}
	return nil
}

// TokenHash 返回 token 的 SHA-256 十六进制（Session.TokenHash / APIKey.KeyHash 存储形态）。
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewAPIKey 生成一次性明文 API Key："pk_"+32hex。返回明文、KeyHash（sha256 明文）
// 与 KeyPrefix（明文前 8 位）。明文只在创建响应出现一次，不落库。
func NewAPIKey() (plain, keyHash, keyPrefix string, err error) {
	b := make([]byte, apiKeyBytes)
	if _, err = rand.Read(b); err != nil {
		return "", "", "", fmt.Errorf("生成 API Key: %w", err)
	}
	plain = APIKeyPlainPrefix + hex.EncodeToString(b) // 3 + 32 = 35 字符
	return plain, TokenHash(plain), plain[:8], nil
}

// newToken 生成 32 字节 crypto/rand 随机数的 hex 串（64 字符）。
func newToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成会话 token: %w", err)
	}
	return hex.EncodeToString(b), nil
}
