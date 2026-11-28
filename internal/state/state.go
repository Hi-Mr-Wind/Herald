// Package state 定义旁路状态接口：去重、限流、熔断。
// 内存实现为单机默认（多实例换 Redis 实现，ADR-0003），接口不变。
package state

import (
	"context"
	"time"
)

// DedupStore 是窗口去重：同键在窗口内只放行首条。
type DedupStore interface {
	// ShouldPass 放行返回 (true, "")；窗口内重复返回 (false, 首条的消息ID)。
	ShouldPass(ctx context.Context, key string, window time.Duration, messageID string) (bool, string, error)
	// Cleanup 清理过期键（由调用方周期触发，允许懒清理实现返回 nil）。
	Cleanup(ctx context.Context) error
}

// RateLimiter 是渠道级令牌桶限流。
type RateLimiter interface {
	// Allow 取一个令牌；被限流返回 false。
	Allow(ctx context.Context, key string, ratePerSec float64, burst int) (bool, error)
}

// BreakerState 是熔断器状态。
type BreakerState string

const (
	BreakerClosed   BreakerState = "closed"    // 正常放行
	BreakerOpen     BreakerState = "open"      // 开路：拒绝，等冷却
	BreakerHalfOpen BreakerState = "half-open" // 半开：放行试探
)

// BreakerSnapshot 是可观测性用的状态快照。
type BreakerSnapshot struct {
	State               BreakerState `json:"state"`
	ConsecutiveFailures int          `json:"consecutive_failures"`
	OpenedAt            *time.Time   `json:"opened_at,omitempty"`
	LastOutcome         string       `json:"last_outcome,omitempty"`
}

// Breaker 是按 key（渠道 ID）的熔断器：
// 连续失败达阈值 → 开路冷却 → 半开放行一次试探 → 成功闭合 / 失败再开。
type Breaker interface {
	// Allow 当前是否允许一次尝试（半开时只放行一次试探）。
	Allow(key string) bool
	RecordSuccess(key string)
	RecordFailure(key string)
	Snapshot(key string) BreakerSnapshot
	// All 返回全部 key 的快照（健康度 API 用）。
	All() map[string]BreakerSnapshot
}

// Options 是内存实现的可调参数。
type Options struct {
	// FailureThreshold 连续失败开路阈值（默认 5）。
	FailureThreshold int
	// OpenCooldown 开路冷却时长（默认 30s）。
	OpenCooldown time.Duration
	// EntryTTL 闲置条目回收时长（默认 10m）。
	EntryTTL time.Duration
}

func (o Options) withDefaults() Options {
	if o.FailureThreshold <= 0 {
		o.FailureThreshold = 5
	}
	if o.OpenCooldown <= 0 {
		o.OpenCooldown = 30 * time.Second
	}
	if o.EntryTTL <= 0 {
		o.EntryTTL = 10 * time.Minute
	}
	return o
}
