package auth_test

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/auth"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

func newStore(t *testing.T) *memstore.MemStore {
	t.Helper()
	return memstore.New()
}

func mustSeed(t *testing.T, st store.Store) {
	t.Helper()
	if err := auth.EnsureSeedUser(context.Background(), st); err != nil {
		t.Fatal(err)
	}
}

// —— 种子用户 ——

func TestEnsureSeedUser_种子管理员与幂等(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	mustSeed(t, st)

	u, err := st.GetUser(ctx, auth.SeedUsername)
	if err != nil {
		t.Fatalf("种子用户应存在: %v", err)
	}
	if !u.MustChangePassword {
		t.Fatal("种子用户应强制改密")
	}
	if err := auth.CheckMustChange(*u); !errors.Is(err, auth.ErrMustChange) {
		t.Fatalf("必须改密状态应返回 ErrMustChange: %v", err)
	}
	if _, _, err := auth.Login(ctx, st, auth.SeedUsername, auth.SeedPassword); err != nil {
		t.Fatalf("种子口令应可登录: %v", err)
	}

	// 幂等：已有用户时不再创建/重置口令。
	if err := auth.ChangePassword(ctx, st, auth.SeedUsername, auth.SeedPassword, "changed1"); err != nil {
		t.Fatal(err)
	}
	if err := auth.EnsureSeedUser(ctx, st); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.Login(ctx, st, auth.SeedUsername, auth.SeedPassword); err == nil {
		t.Fatal("EnsureSeedUser 不应重置口令（种子口令应已失效）")
	}
	if _, _, err := auth.Login(ctx, st, auth.SeedUsername, "changed1"); err != nil {
		t.Fatalf("改过的口令应保留: %v", err)
	}
}

// —— 登录 ——

func TestLogin_成功签发会话(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	mustSeed(t, st)

	token, user, err := auth.Login(ctx, st, auth.SeedUsername, auth.SeedPassword)
	if err != nil {
		t.Fatal(err)
	}
	if user.Username != auth.SeedUsername || !user.MustChangePassword {
		t.Fatalf("登录返回用户不符: %+v", user)
	}
	if len(token) != 64 {
		t.Fatalf("token 应为 32 字节 hex（64 字符）: %q", token)
	}
	if _, err := hex.DecodeString(token); err != nil {
		t.Fatalf("token 应为 hex: %v", err)
	}

	sess, err := st.GetSession(ctx, auth.TokenHash(token))
	if err != nil {
		t.Fatalf("会话应已落库: %v", err)
	}
	if sess.Username != auth.SeedUsername {
		t.Fatalf("会话用户不符: %q", sess.Username)
	}
	if until := time.Until(sess.ExpiresAt); until < auth.SessionTTL-time.Minute || until > auth.SessionTTL {
		t.Fatalf("会话应 %s 过期: %v", auth.SessionTTL, sess.ExpiresAt)
	}
}

func TestLogin_失败统一错误(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	mustSeed(t, st)

	_, _, wrongPw := auth.Login(ctx, st, auth.SeedUsername, "不是这个口令")
	_, _, noUser := auth.Login(ctx, st, "ghost", auth.SeedPassword)
	for name, err := range map[string]error{"口令错误": wrongPw, "用户不存在": noUser} {
		if !errors.Is(err, auth.ErrBadCredentials) {
			t.Fatalf("%s 应命中 ErrBadCredentials: %v", name, err)
		}
		if !errors.Is(err, auth.ErrUnauthorized) {
			t.Fatalf("%s 应可判定为鉴权失败: %v", name, err)
		}
	}
	if wrongPw.Error() != "用户名或密码错误" || noUser.Error() != "用户名或密码错误" {
		t.Fatalf("两类失败消息必须一致（不泄露哪个错）: %q vs %q", wrongPw, noUser)
	}
	if wrongPw.Error() != noUser.Error() {
		t.Fatal("错误消息应完全一致")
	}
}

// —— 改密 ——

func TestChangePassword_校验与旧口令失效(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	mustSeed(t, st)

	if err := auth.ChangePassword(ctx, st, auth.SeedUsername, "错误旧口令", "newpass1"); !errors.Is(err, auth.ErrOldPassword) {
		t.Fatalf("旧口令错误应返回 ErrOldPassword: %v", err)
	}
	if err := auth.ChangePassword(ctx, st, auth.SeedUsername, auth.SeedPassword, "12345"); !errors.Is(err, auth.ErrWeakPassword) {
		t.Fatalf("新口令 5 位应拒绝: %v", err)
	}
	if err := auth.ChangePassword(ctx, st, auth.SeedUsername, auth.SeedPassword, "密码密"); !errors.Is(err, auth.ErrWeakPassword) {
		t.Fatalf("3 个字符（rune）应拒绝: %v", err)
	}
	if err := auth.ChangePassword(ctx, st, "ghost", auth.SeedPassword, "newpass1"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Fatalf("用户不存在应返回 ErrUserNotFound: %v", err)
	}

	if err := auth.ChangePassword(ctx, st, auth.SeedUsername, auth.SeedPassword, "newpass9"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.Login(ctx, st, auth.SeedUsername, auth.SeedPassword); !errors.Is(err, auth.ErrBadCredentials) {
		t.Fatalf("旧口令应失效: %v", err)
	}
	if _, user, err := auth.Login(ctx, st, auth.SeedUsername, "newpass9"); err != nil {
		t.Fatalf("新口令应可登录: %v", err)
	} else if user.MustChangePassword {
		t.Fatal("改密后 MustChangePassword 应为 false")
	} else if err := auth.CheckMustChange(user); err != nil {
		t.Fatalf("改密后不应再要求改密: %v", err)
	}
}

// —— 认证（会话 / API Key / 主密钥）——

func TestAuthenticate_会话生命周期(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	mustSeed(t, st)

	token, _, err := auth.Login(ctx, st, auth.SeedUsername, auth.SeedPassword)
	if err != nil {
		t.Fatal(err)
	}
	actor, kind, err := auth.Authenticate(ctx, st, token, "")
	if err != nil || actor != auth.SeedUsername || kind != auth.KindSession {
		t.Fatalf("会话认证失败: actor=%q kind=%q err=%v", actor, kind, err)
	}

	// 登出后立即失效。
	if err := auth.Logout(ctx, st, auth.TokenHash(token)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.Authenticate(ctx, st, token, ""); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("登出后应 ErrUnauthorized: %v", err)
	}
}

// expiredSessionStore 模拟"返回已过期会话行"的存储实现（memstore 对过期行直接 ErrNotFound）。
type expiredSessionStore struct{ *memstore.MemStore }

func (s expiredSessionStore) GetSession(ctx context.Context, h string) (*store.Session, error) {
	sess, err := s.MemStore.GetSession(ctx, h)
	if err != nil {
		return nil, err
	}
	sess.ExpiresAt = time.Now().Add(-time.Minute)
	return sess, nil
}

func TestAuthenticate_过期会话失效(t *testing.T) {
	ctx := context.Background()
	base := newStore(t)
	mustSeed(t, base)
	token, _, err := auth.Login(ctx, base, auth.SeedUsername, auth.SeedPassword)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := auth.Authenticate(ctx, expiredSessionStore{base}, token, ""); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("过期会话应 ErrUnauthorized: %v", err)
	}
	if _, err := base.GetSession(ctx, auth.TokenHash(token)); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("过期会话应被删除（失效）")
	}
}

func TestAuthenticate_APIKey与吊销(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	plain, hash, prefix, err := auth.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAPIKey(ctx, store.APIKey{
		ID: "k1", Name: "ci-pipeline", KeyHash: hash, KeyPrefix: prefix, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	actor, kind, err := auth.Authenticate(ctx, st, plain, "")
	if err != nil || actor != "ci-pipeline" || kind != auth.KindAPIKey {
		t.Fatalf("API Key 认证失败: actor=%q kind=%q err=%v", actor, kind, err)
	}
	k, err := st.GetAPIKeyByHash(ctx, hash)
	if err != nil || k.LastUsedAt == nil {
		t.Fatalf("命中后应 Touch last_used: %v %v", err, k)
	}

	if err := st.RevokeAPIKey(ctx, "k1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.Authenticate(ctx, st, plain, ""); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("吊销后应 ErrUnauthorized: %v", err)
	}
}

func TestAuthenticate_主密钥与拒绝(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)

	actor, kind, err := auth.Authenticate(ctx, st, "master-secret", "master-secret")
	if err != nil || actor != "master_key" || kind != auth.KindMasterKey {
		t.Fatalf("主密钥认证失败: actor=%q kind=%q err=%v", actor, kind, err)
	}
	for name, tc := range map[string]struct{ bearer, master string }{
		"主密钥不匹配":   {"wrong", "master-secret"},
		"空 bearer": {"", "master-secret"},
		"空主密钥":     {"", ""},
	} {
		if _, _, err := auth.Authenticate(ctx, st, tc.bearer, tc.master); !errors.Is(err, auth.ErrUnauthorized) {
			t.Fatalf("%s 应 ErrUnauthorized: %v", name, err)
		}
	}
}

// —— key 生成 ——

func TestNewAPIKey_格式与哈希(t *testing.T) {
	plain, hash, prefix, err := auth.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain, "pk_") {
		t.Fatalf("明文应以 pk_ 开头: %q", plain)
	}
	if len(plain) != len("pk_")+32 {
		t.Fatalf("明文应为 pk_+32hex: %q", plain)
	}
	if raw, err := hex.DecodeString(strings.TrimPrefix(plain, "pk_")); err != nil || len(raw) != 16 {
		t.Fatalf("随机部分应为 32 个 hex（16 字节）: %q", plain)
	}
	if hash != auth.TokenHash(plain) {
		t.Fatal("KeyHash 应为 sha256(明文)")
	}
	if prefix != plain[:8] {
		t.Fatalf("KeyPrefix 应为明文前 8 位: %q vs %q", prefix, plain[:8])
	}
	plain2, _, _, err := auth.NewAPIKey()
	if err != nil || plain2 == plain {
		t.Fatal("两次生成应不同")
	}
}
