package auth

import (
	"strings"
	"sync"
	"time"
)

// 登录爆破防护：内存令牌桶限流（每 IP+用户名 每分钟 LoginRatePerMinute 次）。
// 仅进程内有效：多实例部署各自计数，分布式限流需共享存储（docs/security.md）。

const (
	// LoginRatePerMinute 登录限流默认上限：每 IP+用户名 每分钟 10 次。
	LoginRatePerMinute = 10

	// loginBucketIdleTTL 空闲桶回收时限（防内存膨胀）。
	loginBucketIdleTTL = 10 * time.Minute
	// loginMaxBuckets 桶数量上限：超出后先回收空闲桶，仍超则随机逐出。
	loginMaxBuckets = 4096
)

// LoginLimiter 登录频率限制（内存令牌桶）：
// 每个 key（IP+用户名，见 LoginRateKey）容量 perMinute 个令牌，按
// perMinute/分钟 的速率回填；无令牌时 Allow 返回 false（HTTP 层映射 429）。
// 并发安全；键数量有上限（空闲回收 + 随机逐出），恶意放大键名不致耗尽内存。
type LoginLimiter struct {
	mu        sync.Mutex
	perMinute float64
	capacity  float64
	buckets   map[string]*loginBucket
}

// loginBucket 是单个键的令牌桶状态。
type loginBucket struct {
	tokens float64
	last   time.Time // 最近一次访问时间（回填与空闲回收基准）
}

// NewLoginLimiter 返回每分钟 perMinute 次的登录限流器；perMinute <= 0 取
// LoginRatePerMinute。
func NewLoginLimiter(perMinute int) *LoginLimiter {
	if perMinute <= 0 {
		perMinute = LoginRatePerMinute
	}
	return &LoginLimiter{
		perMinute: float64(perMinute),
		capacity:  float64(perMinute),
		buckets:   make(map[string]*loginBucket),
	}
}

// Allow 消耗一个令牌（当前时间）；true=放行，false=超限。
func (l *LoginLimiter) Allow(key string) bool {
	return l.AllowAt(key, time.Now())
}

// AllowAt 在指定时刻消耗一个令牌（可注入时钟，测试用）。
func (l *LoginLimiter) AllowAt(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		l.pruneLocked(now)
		b = &loginBucket{tokens: l.capacity, last: now}
		l.buckets[key] = b
	}
	// 按流逝时间回填令牌。
	if elapsed := now.Sub(b.last).Minutes(); elapsed > 0 {
		b.tokens += elapsed * l.perMinute
		if b.tokens > l.capacity {
			b.tokens = l.capacity
		}
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// pruneLocked 控制桶表规模：先回收空闲超时的桶，仍超上限时随机逐出。
// 调用方持有 l.mu。
func (l *LoginLimiter) pruneLocked(now time.Time) {
	if len(l.buckets) < loginMaxBuckets {
		return
	}
	for k, b := range l.buckets {
		if now.Sub(b.last) > loginBucketIdleTTL {
			delete(l.buckets, k)
		}
	}
	for k := range l.buckets { // map 迭代序随机，近似随机逐出
		if len(l.buckets) < loginMaxBuckets {
			break
		}
		delete(l.buckets, k)
	}
}

// LoginRateKey 组合登录限流键：客户端 IP + 用户名（用户名大小写与空白不敏感）。
func LoginRateKey(clientIP, username string) string {
	return strings.ToLower(strings.TrimSpace(username)) + "|" + strings.TrimSpace(clientIP)
}
