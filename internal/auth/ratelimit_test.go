package auth_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/auth"
)

// —— 登录限流（内存令牌桶）——

func TestLoginLimiter_超限拒绝(t *testing.T) {
	l := auth.NewLoginLimiter(10)
	now := time.Now()
	key := auth.LoginRateKey("1.2.3.4", "admin")
	for i := 0; i < 10; i++ {
		if !l.AllowAt(key, now) {
			t.Fatalf("第 %d 次应放行", i+1)
		}
	}
	if l.AllowAt(key, now) {
		t.Fatal("第 11 次应拒绝（超 429 阈值）")
	}
}

func TestLoginLimiter_窗口回填后恢复(t *testing.T) {
	l := auth.NewLoginLimiter(10)
	now := time.Now()
	key := auth.LoginRateKey("1.2.3.4", "admin")
	for i := 0; i < 10; i++ {
		l.AllowAt(key, now)
	}
	if l.AllowAt(key, now) {
		t.Fatal("耗尽后应拒绝")
	}
	// 一分钟后按速率回填满 10 个令牌，应恢复放行。
	if !l.AllowAt(key, now.Add(time.Minute)) {
		t.Fatal("一分钟后应恢复放行")
	}
	// 半分钟回填 5 个：先耗 5，第 6 个拒绝。
	l2 := auth.NewLoginLimiter(10)
	t0 := time.Now()
	for i := 0; i < 10; i++ {
		l2.AllowAt("k", t0)
	}
	t1 := t0.Add(30 * time.Second)
	for i := 0; i < 5; i++ {
		if !l2.AllowAt("k", t1) {
			t.Fatalf("半分钟应回填 5 个令牌，第 %d 个被拒", i+1)
		}
	}
	if l2.AllowAt("k", t1) {
		t.Fatal("半分钟只应回填 5 个令牌")
	}
}

func TestLoginLimiter_键隔离(t *testing.T) {
	l := auth.NewLoginLimiter(10)
	now := time.Now()
	a := auth.LoginRateKey("1.2.3.4", "admin")
	b := auth.LoginRateKey("1.2.3.4", "ghost") // 同 IP 不同用户
	c := auth.LoginRateKey("5.6.7.8", "admin") // 同用户不同 IP
	for i := 0; i < 10; i++ {
		l.AllowAt(a, now)
	}
	if l.AllowAt(a, now) {
		t.Fatal("键 a 耗尽后应拒绝")
	}
	if !l.AllowAt(b, now) || !l.AllowAt(c, now) {
		t.Fatal("不同键（IP/用户名组合）应独立计数")
	}
}

func TestLoginRateKey_规范化(t *testing.T) {
	if auth.LoginRateKey("1.2.3.4", " Admin ") != auth.LoginRateKey("1.2.3.4", "admin") {
		t.Fatal("用户名应大小写/空白不敏感")
	}
	if auth.LoginRateKey("1.2.3.4", "admin") == auth.LoginRateKey("1.2.3.4", "root") {
		t.Fatal("不同用户名应不同键")
	}
}

func TestLoginLimiter_键表有界(t *testing.T) {
	l := auth.NewLoginLimiter(10)
	now := time.Now()
	// 远超 loginMaxBuckets（4096）的键：不 panic、不 OOM，之后仍可用。
	for i := 0; i < 12000; i++ {
		l.AllowAt(fmt.Sprintf("ip-%d|user", i), now)
	}
	if !l.AllowAt("final|user", now) {
		t.Fatal("回收/逐出后新键应可放行")
	}
}

func TestNewLoginLimiter_默认值(t *testing.T) {
	l := auth.NewLoginLimiter(0)
	now := time.Now()
	for i := 0; i < auth.LoginRatePerMinute; i++ {
		if !l.AllowAt("k", now) {
			t.Fatalf("默认额度 %d，第 %d 次应放行", auth.LoginRatePerMinute, i+1)
		}
	}
	if l.AllowAt("k", now) {
		t.Fatalf("默认额度 %d，超出应拒绝", auth.LoginRatePerMinute)
	}
}
