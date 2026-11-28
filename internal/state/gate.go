package state

import (
	"context"
	"sync"
	"time"

	"github.com/hi-mr-wind/herald/internal/obs"
)

// ---------------------------------------------------------------------------
// Gate —— 实现 engine.ChannelGate（结构实现，不 import engine）
// ---------------------------------------------------------------------------

// defaultRateBurst 是限流缺省突发容量（全局设置 rate_burst_default 的缺省值）。
const defaultRateBurst = 100

// limiterAPI 是 Gate 内部使用的限流器契约（内存 / Redis 实现）。
type limiterAPI interface {
	Allow(ctx context.Context, key string, ratePerSec float64, burst int) (bool, error)
	Peek(key string, ratePerSec float64, burst int) float64
}

// breakerAPI 是 Gate 内部使用的熔断器契约（内存 / Redis 实现）。
// 语义与 MemBreaker 一致（含 BlockedNow 惰性冷却推进）。
type breakerAPI interface {
	BlockedNow(key string) bool
	Allow(key string) bool
	RecordSuccess(key string)
	RecordFailure(key string)
	Snapshot(key string) BreakerSnapshot
	All() map[string]BreakerSnapshot
	Configure(key string, failures int, cooldown time.Duration)
	SetOptions(failures int, cooldown time.Duration)
}

// GateAPI 是渠道准入闸的完整契约：engine.ChannelGate +
// 全局设置热生效（SetBreakerOptions / SetRateBurstDefault）+
// 渠道健康度（BreakerSnapshots）。
// NewGate（内存）与 NewRedisGate（Redis 共享态）都实现它。
type GateAPI interface {
	// Configure 登记/更新渠道限流参数（对应 engine.ChannelGate.Configure）。
	Configure(channelID string, ratePerSec float64, burst int)
	// ConfigureBreaker 登记渠道级熔断参数覆盖（对应 engine.ChannelGate.ConfigureBreaker）。
	ConfigureBreaker(channelID string, failures int, cooldown time.Duration)
	// Blocked 返回当前应排除认领的渠道（对应 engine.ChannelGate.Blocked）。
	Blocked() []string
	// Allow 发送前确认并消耗一次令牌（对应 engine.ChannelGate.Allow）。
	Allow(channelID string) bool
	// Record 喂熔断器（对应 engine.ChannelGate.Record）。
	Record(channelID string, ok bool)
	// SetBreakerOptions 热更新全局熔断参数（全局设置 breaker_* 热生效）。
	SetBreakerOptions(failures int, cooldown time.Duration)
	// SetRateBurstDefault 热更新限流缺省突发容量（全局设置 rate_burst_default 热生效）。
	SetRateBurstDefault(burst int)
	// BreakerSnapshots 返回全部熔断快照（渠道健康度 API）。
	BreakerSnapshots() map[string]BreakerSnapshot
	// Close 释放后端资源（内存实现为空操作，Redis 实现关连接）。
	Close() error
}

var (
	_ GateAPI    = (*Gate)(nil)
	_ limiterAPI = (*MemLimiter)(nil)
	_ breakerAPI = (*MemBreaker)(nil)
)

type gateChannel struct {
	ratePerSec float64
	burst      int // 原始值；<=0 时用 Gate 的缺省突发容量
}

// Gate 将熔断器 + 令牌桶组合成渠道准入门。
// 结构上满足 engine.ChannelGate 接口（Configure / ConfigureBreaker / Blocked / Allow / Record）。
// 默认用内存实现（NewGate）；NewRedisGate 以 Redis 后端构造同一结构（多实例共享态）。
type Gate struct {
	mu           sync.RWMutex
	channels     map[string]*gateChannel
	defaultBurst int
	limiter      limiterAPI
	breaker      breakerAPI
	metrics      obs.Metrics
}

// NewGate 返回渠道准入门（内存实现，单实例）。
func NewGate(opts Options, m obs.Metrics) *Gate {
	return newGate(NewMemLimiter(), NewMemBreaker(opts), m)
}

// newGate 以指定限流器/熔断器实现构造准入门（内存或 Redis 后端）。
func newGate(l limiterAPI, b breakerAPI, m obs.Metrics) *Gate {
	if m == nil {
		m = obs.Nop()
	}
	return &Gate{
		channels:     make(map[string]*gateChannel),
		defaultBurst: defaultRateBurst,
		limiter:      l,
		breaker:      b,
		metrics:      m,
	}
}

// Configure 登记/更新渠道限流参数（对应 engine.ChannelGate.Configure）。
// rate<=0 不限流；burst<=0 时用缺省突发容量（rate_burst_default）。
func (g *Gate) Configure(channelID string, ratePerSec float64, burst int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.channels[channelID] = &gateChannel{ratePerSec: ratePerSec, burst: burst}
}

// ConfigureBreaker 登记渠道级熔断参数覆盖（对应 engine.ChannelGate.ConfigureBreaker）：
// failures/cooldown <=0 的维度回退全局值。
func (g *Gate) ConfigureBreaker(channelID string, failures int, cooldown time.Duration) {
	g.breaker.Configure(channelID, failures, cooldown)
}

// SetBreakerOptions 热更新全局熔断参数（全局设置 breaker_* 热生效）：
// <=0 的维度保持不变。
func (g *Gate) SetBreakerOptions(failures int, cooldown time.Duration) {
	g.breaker.SetOptions(failures, cooldown)
}

// SetRateBurstDefault 热更新限流缺省突发容量（全局设置 rate_burst_default 热生效）。
func (g *Gate) SetRateBurstDefault(burst int) {
	if burst <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.defaultBurst = burst
}

// effectiveBurst 解析生效突发容量：显式配置优先，否则用缺省值。
func (g *Gate) effectiveBurst(cfg *gateChannel) int {
	if cfg.burst > 0 {
		return cfg.burst
	}
	g.mu.RLock()
	burst := g.defaultBurst
	g.mu.RUnlock()
	if burst <= 0 {
		return 1
	}
	return burst
}

// Blocked 返回当前应排除认领的渠道：
//   - 熔断 open 的渠道
//   - 令牌桶 Peek（桶内 <1 令牌）的渠道
//
// 对应 engine.ChannelGate.Blocked。
func (g *Gate) Blocked() []string {
	g.mu.RLock()
	chans := make(map[string]*gateChannel, len(g.channels))
	for k, v := range g.channels {
		chans[k] = v
	}
	g.mu.RUnlock()

	// 合并熔断器已知渠道（含未 Configure 但有 Record 的）
	breakerKeys := g.breaker.All()
	for k := range breakerKeys {
		if _, ok := chans[k]; !ok {
			chans[k] = nil // 无限流配置
		}
	}

	var out []string
	for ch, cfg := range chans {
		// 熔断：BlockedNow 做惰性冷却推进（open 到期转 half-open 放探测），
		// 否则 open 渠道被排除认领 → Allow 无从调用 → 半开死锁。
		if g.breaker.BlockedNow(ch) {
			out = append(out, ch)
			continue
		}
		// 令牌桶 Peek（无消耗）
		if cfg != nil && g.limiter.Peek(ch, cfg.ratePerSec, g.effectiveBurst(cfg)) < 1 {
			out = append(out, ch)
		}
	}
	return out
}

// Allow 发送前确认并消耗一次令牌：
//   - 熔断 closed/half-open 放行（half-open 消耗试探配额）
//   - 令牌桶扣减成功
//
// 对应 engine.ChannelGate.Allow。
func (g *Gate) Allow(channelID string) bool {
	// 熔断
	if !g.breaker.Allow(channelID) {
		return false
	}

	// 令牌桶
	g.mu.RLock()
	cfg, ok := g.channels[channelID]
	g.mu.RUnlock()

	if !ok {
		// 未配置限流 → 不限流
		return true
	}

	allowed, _ := g.limiter.Allow(nil, channelID, cfg.ratePerSec, g.effectiveBurst(cfg))
	return allowed
}

// Record 喂熔断器；状态迁移时调用 obs.Metrics.BreakerTransition。
// 对应 engine.ChannelGate.Record。
func (g *Gate) Record(channelID string, ok bool) {
	before := g.breaker.Snapshot(channelID).State

	if ok {
		g.breaker.RecordSuccess(channelID)
	} else {
		g.breaker.RecordFailure(channelID)
	}

	after := g.breaker.Snapshot(channelID).State
	if before != after {
		g.metrics.BreakerTransition(channelID, string(before), string(after))
	}
}

// BreakerSnapshots 透传内部熔断器的 All()，供渠道健康度 API。
func (g *Gate) BreakerSnapshots() map[string]BreakerSnapshot {
	return g.breaker.All()
}

// Close 实现 GateAPI：内存实现无资源可释放。
func (g *Gate) Close() error { return nil }
