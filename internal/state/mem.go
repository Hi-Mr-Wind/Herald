package state

import (
	"context"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// MemDedup —— 内存窗口去重
// ---------------------------------------------------------------------------

type dedupEntry struct {
	msgID     string
	expiresAt time.Time
}

// MemDedup 是 DedupStore 的内存实现：map key→{msgID,expiresAt}。
// ShouldPass 幂等语义：窗口内重复返回 (false, 首条msgID)；过期或首条放行。
type MemDedup struct {
	mu      sync.Mutex
	entries map[string]dedupEntry
}

// NewMemDedup 返回空的内存去重存储。
func NewMemDedup() *MemDedup {
	return &MemDedup{entries: make(map[string]dedupEntry)}
}

// ShouldPass 实现 DedupStore。
func (d *MemDedup) ShouldPass(_ context.Context, key string, window time.Duration, messageID string) (bool, string, error) {
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()

	if e, ok := d.entries[key]; ok {
		if now.Before(e.expiresAt) {
			return false, e.msgID, nil
		}
		// 过期 → 视为首条，覆盖
	}

	d.entries[key] = dedupEntry{msgID: messageID, expiresAt: now.Add(window)}
	return true, "", nil
}

// Cleanup 清理过期键，实现 DedupStore。惰性/显式均可，这里做显式全量清理。
func (d *MemDedup) Cleanup(_ context.Context) error {
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, e := range d.entries {
		if now.After(e.expiresAt) {
			delete(d.entries, k)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// MemLimiter —— 令牌桶限流
// ---------------------------------------------------------------------------

type bucket struct {
	tokens     float64
	lastRefill time.Time
	rate       float64
	burst      int
}

// MemLimiter 是 RateLimiter 的内存令牌桶实现。
// Allow(key, ratePerSec, burst)：rate<=0 视为不限流恒 true。
type MemLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
}

// NewMemLimiter 返回空的内存限流器。
func NewMemLimiter() *MemLimiter {
	return &MemLimiter{buckets: make(map[string]*bucket)}
}

// Allow 实现 RateLimiter。
func (l *MemLimiter) Allow(_ context.Context, key string, ratePerSec float64, burst int) (bool, error) {
	if ratePerSec <= 0 {
		return true, nil
	}
	if burst <= 0 {
		burst = 1
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	b, ok := l.buckets[key]
	if !ok {
		l.buckets[key] = &bucket{
			tokens:     float64(burst) - 1,
			lastRefill: now,
			rate:       ratePerSec,
			burst:      burst,
		}
		return true, nil
	}

	// 参数更新
	if b.rate != ratePerSec || b.burst != burst {
		b.rate = ratePerSec
		b.burst = burst
	}

	// 惰性补充令牌
	elapsed := now.Sub(b.lastRefill).Seconds()
	b.tokens += elapsed * b.rate
	if b.tokens > float64(b.burst) {
		b.tokens = float64(b.burst)
	}
	b.lastRefill = now

	if b.tokens < 1 {
		return false, nil
	}
	b.tokens--
	return true, nil
}

// Peek 是无消耗探测：返回桶内可用令牌数（用于 Gate.Blocked）。
// 返回值为补充后的令牌数；< 1 表示即将被限流。
func (l *MemLimiter) Peek(key string, ratePerSec float64, burst int) float64 {
	if ratePerSec <= 0 {
		return 1
	}
	if burst <= 0 {
		burst = 1
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.buckets[key]
	if !ok {
		return float64(burst)
	}

	now := time.Now()
	elapsed := now.Sub(b.lastRefill).Seconds()
	tokens := b.tokens + elapsed*b.rate
	if tokens > float64(burst) {
		tokens = float64(burst)
	}
	return tokens
}
