package state

import (
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// MemBreaker —— 内存熔断器
// ---------------------------------------------------------------------------

type breakerEntry struct {
	state            BreakerState
	consecutiveFails int
	openedAt         *time.Time
	lastOutcome      string
	halfOpenTrial    bool // half-open 时是否已有试探在途
	lastActivity     time.Time
	// 渠道级覆盖（ConfigureBreaker）：<=0 的维度回退全局值。
	failThreshold int
	cooldown      time.Duration
}

// MemBreaker 是 Breaker 的内存实现。
// 状态机：closed → (连续失败达阈值) → open → (冷却到期) → half-open
//
//	→ 试探成功 → closed(清零)
//	→ 试探失败 → open(重新计时)
type MemBreaker struct {
	mu    sync.Mutex
	opts  Options
	items map[string]*breakerEntry
}

// NewMemBreaker 返回内存熔断器。
func NewMemBreaker(opts Options) *MemBreaker {
	return &MemBreaker{
		opts:  opts.withDefaults(),
		items: make(map[string]*breakerEntry),
	}
}

// getOrCreate 获取或创建条目（调用者必须持有锁）。
func (b *MemBreaker) getOrCreate(key string) *breakerEntry {
	e, ok := b.items[key]
	if !ok {
		e = &breakerEntry{state: BreakerClosed, lastActivity: time.Now()}
		b.items[key] = e
	}
	e.lastActivity = time.Now()
	return e
}

// thresholdOf 返回生效的连续失败阈值（调用者必须持有锁）。
func (e *breakerEntry) thresholdOf(def int) int {
	if e.failThreshold > 0 {
		return e.failThreshold
	}
	return def
}

// cooldownOf 返回生效的开路冷却（调用者必须持有锁）。
func (e *breakerEntry) cooldownOf(def time.Duration) time.Duration {
	if e.cooldown > 0 {
		return e.cooldown
	}
	return def
}

// SetOptions 热更新全局熔断参数（全局设置热生效）：<=0 的维度保持不变。
func (b *MemBreaker) SetOptions(failures int, cooldown time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if failures > 0 {
		b.opts.FailureThreshold = failures
	}
	if cooldown > 0 {
		b.opts.OpenCooldown = cooldown
	}
}

// Configure 设置 key 的渠道级熔断覆盖：failures/cooldown <=0 的维度回退全局值。
func (b *MemBreaker) Configure(key string, failures int, cooldown time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.getOrCreate(key)
	e.failThreshold = failures
	e.cooldown = cooldown
}

// BlockedNow 返回"当前是否应阻塞该渠道"，并**惰性推进状态机**：
// open 冷却到期 → 转 half-open（不占试探配额，交由 Allow 消耗）。
// 这是与 Allow 的关键分工 —— 认领排除走 BlockedNow，若不做惰性推进，
// open 渠道被排除认领后 Allow 永远不会被调用，半开探测死锁（2026-11-27 实测）。
//   - open（冷却未到）→ true
//   - half-open 且已有试探在途 → true（其余排除）
//   - half-open 空闲 → false（放探测过去）
//   - closed → false
func (b *MemBreaker) BlockedNow(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.getOrCreate(key)
	b.advanceLocked(e)
	switch e.state {
	case BreakerOpen:
		return true
	case BreakerHalfOpen:
		return e.halfOpenTrial
	}
	return false
}

// advanceLocked：open 冷却到期则转 half-open（trial=false，等待 Allow 消耗）。调用方持锁。
func (b *MemBreaker) advanceLocked(e *breakerEntry) {
	if e.state == BreakerOpen &&
		e.openedAt != nil &&
		time.Since(*e.openedAt) >= e.cooldownOf(b.opts.OpenCooldown) {
		e.state = BreakerHalfOpen
		e.halfOpenTrial = false
	}
}

// Allow 实现 Breaker。半开时只放行一次试探（并发只放一个）。
func (b *MemBreaker) Allow(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	e := b.getOrCreate(key)
	b.advanceLocked(e)

	switch e.state {
	case BreakerClosed:
		return true

	case BreakerOpen:
		return false

	case BreakerHalfOpen:
		if e.halfOpenTrial {
			return false // 已有试探在途
		}
		e.halfOpenTrial = true
		return true
	}

	return false
}

// RecordSuccess 实现 Breaker。
func (b *MemBreaker) RecordSuccess(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	e := b.getOrCreate(key)
	e.lastOutcome = "success"

	switch e.state {
	case BreakerHalfOpen:
		// 试探成功 → closed，清零
		e.state = BreakerClosed
		e.consecutiveFails = 0
		e.openedAt = nil
		e.halfOpenTrial = false

	case BreakerOpen:
		// open 中收到成功（异常）→ 视为 closed
		e.state = BreakerClosed
		e.consecutiveFails = 0
		e.openedAt = nil

	case BreakerClosed:
		e.consecutiveFails = 0
	}
}

// RecordFailure 实现 Breaker。
func (b *MemBreaker) RecordFailure(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	e := b.getOrCreate(key)
	e.lastOutcome = "failure"

	switch e.state {
	case BreakerHalfOpen:
		// 试探失败 → 重新 open
		e.state = BreakerOpen
		e.consecutiveFails++
		now := time.Now()
		e.openedAt = &now
		e.halfOpenTrial = false

	case BreakerOpen:
		e.consecutiveFails++

	case BreakerClosed:
		e.consecutiveFails++
		if e.consecutiveFails >= e.thresholdOf(b.opts.FailureThreshold) {
			e.state = BreakerOpen
			now := time.Now()
			e.openedAt = &now
		}
	}
}

// Snapshot 实现 Breaker。
func (b *MemBreaker) Snapshot(key string) BreakerSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()

	e, ok := b.items[key]
	if !ok {
		return BreakerSnapshot{State: BreakerClosed}
	}

	snap := BreakerSnapshot{
		State:               e.state,
		ConsecutiveFailures: e.consecutiveFails,
		LastOutcome:         e.lastOutcome,
	}
	if e.openedAt != nil {
		t := *e.openedAt
		snap.OpenedAt = &t
	}
	return snap
}

// All 实现 Breaker。
func (b *MemBreaker) All() map[string]BreakerSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := time.Now()
	result := make(map[string]BreakerSnapshot, len(b.items))
	for k, e := range b.items {
		snap := BreakerSnapshot{
			State:               e.state,
			ConsecutiveFailures: e.consecutiveFails,
			LastOutcome:         e.lastOutcome,
		}
		if e.openedAt != nil {
			t := *e.openedAt
			snap.OpenedAt = &t
		}
		result[k] = snap
		_ = now // reserved for future TTL-based eviction
	}
	return result
}
