package state

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/hi-mr-wind/herald/internal/obs"
)

// ---------------------------------------------------------------------------
// Redis 后端（可选插拔）：多实例共享限流/熔断状态。
//
// 未配置 Redis 时用内存实现（NewGate），业务语义不变；
// 配置后用 RedisGate，Redis 不可用时逐调用降级内存实现并告警
// （可用性优先于强一致，docs/configuration.md「Redis」章节）。
//
// 键空间（与 docs/configuration.md 一致）：
//
//	herald:ratelimit:<channel>  令牌桶 {tokens, ts}
//	herald:breaker:<channel>    熔断状态机 {state, fails, opened, trial, last}
// ---------------------------------------------------------------------------

const (
	rateLimitKeyPrefix = "herald:ratelimit:"
	breakerKeyPrefix   = "herald:breaker:"
)

// redisOpTimeout 是单次 Redis 调用的超时（降级延迟上界）。
const redisOpTimeout = 3 * time.Second

// redisWarnInterval 是降级告警限频间隔（同一组件 30s 内最多一条，防日志刷屏）。
const redisWarnInterval = 30 * time.Second

// rateLimitScript 令牌桶原子扣减（与 MemLimiter 同语义）：
// 惰性补充 tokens（elapsed*rate，封顶 burst）→ 扣 cost → 返回 {allowed, tokens}。
// cost=0 为 Peek（无消耗、不落盘）。时间取客户端时钟（与内存版一致）。
//
// KEYS[1] = herald:ratelimit:<channel>
// ARGV   = now_ms, rate_per_sec, burst, cost
var rateLimitScript = redis.NewScript(`
local key = KEYS[1]
local now = tonumber(ARGV[1])
local rate = tonumber(ARGV[2])
local burst = tonumber(ARGV[3])
local cost = tonumber(ARGV[4])
local v = redis.call('HMGET', key, 'tokens', 'ts')
local tokens, ts
if v[1] then tokens = tonumber(v[1]) end
if v[2] then ts = tonumber(v[2]) end
if tokens == nil then
  tokens = burst
  ts = now
else
  local elapsed = (now - ts) / 1000.0
  if elapsed < 0 then elapsed = 0 end
  tokens = tokens + elapsed * rate
  if tokens > burst then tokens = burst end
  ts = now
end
if cost == 0 then
  return {1, tostring(tokens)}
end
local allowed = 0
if tokens >= cost then
  tokens = tokens - cost
  allowed = 1
end
redis.call('HSET', key, 'tokens', tostring(tokens), 'ts', tostring(ts))
return {allowed, tostring(tokens)}
`)

// breakerScript 熔断状态机（closed/open/half-open），语义与 MemBreaker 一致：
//
//   - BlockedNow/Allow 先惰性推进（open 冷却到期 → half-open）再判定——
//     与 MemBreaker.advanceLocked 同分工，保证认领排除能自恢复；
//   - Allow 半开只放行一次试探（trial）；
//   - Record* 不推进状态机（与 mem 一致），half-open 试探成功闭合/失败重开。
//
// KEYS[1] = herald:breaker:<channel>
// ARGV   = now_ms, failure_threshold, cooldown_ms, op(allow|blocked|success|failure)
var breakerScript = redis.NewScript(`
local now = tonumber(ARGV[1])
local thr = tonumber(ARGV[2])
local cd = tonumber(ARGV[3])
local op = ARGV[4]
local v = redis.call('HMGET', KEYS[1], 'state', 'fails', 'opened', 'trial', 'last')
local state = v[1]
if not state then state = 'closed' end
local fails = 0
if v[2] then fails = tonumber(v[2]) or 0 end
local opened
if v[3] and v[3] ~= '' then opened = tonumber(v[3]) end
local trial = (v[4] == '1')
local last = ''
if v[5] then last = v[5] end

-- 惰性冷却推进（BlockedNow/Allow）：open 冷却到期 → half-open（等 Allow 消耗试探）
if (op == 'allow' or op == 'blocked') and state == 'open' and opened and now - opened >= cd then
  state = 'half-open'
  trial = false
end

local result = 0
if op == 'allow' then
  if state == 'closed' then
    result = 1
  elseif state == 'half-open' and not trial then
    trial = true
    result = 1
  end
elseif op == 'blocked' then
  if state == 'open' or (state == 'half-open' and trial) then
    result = 1
  end
elseif op == 'success' then
  last = 'success'
  if state == 'half-open' then
    state = 'closed'; fails = 0; opened = nil; trial = false
  elseif state == 'open' then
    state = 'closed'; fails = 0; opened = nil
  else
    fails = 0
  end
elseif op == 'failure' then
  last = 'failure'
  if state == 'half-open' then
    state = 'open'; fails = fails + 1; opened = now; trial = false
  elseif state == 'open' then
    fails = fails + 1
  else
    fails = fails + 1
    if fails >= thr then
      state = 'open'
      opened = now
    end
  end
end

local opened_s = ''
if opened then opened_s = tostring(math.floor(opened)) end
redis.call('HSET', KEYS[1], 'state', state, 'fails', tostring(fails),
  'opened', opened_s, 'trial', trial and '1' or '0', 'last', last)
return result
`)

// ---------------------------------------------------------------------------
// warnThrottle —— 降级告警限频
// ---------------------------------------------------------------------------

// warnThrottle 按组件限频输出降级告警（首条立即，之后 30s 内静默）。
type warnThrottle struct {
	mu        sync.Mutex
	last      time.Time
	log       *slog.Logger
	component string
}

func newWarnThrottle(log *slog.Logger, component string) *warnThrottle {
	if log == nil {
		log = slog.Default()
	}
	return &warnThrottle{log: log, component: component}
}

// redisDown 告警一次（限频）：Redis 不可用，已降级内存实现。
func (w *warnThrottle) redisDown(err error) {
	w.mu.Lock()
	if time.Since(w.last) < redisWarnInterval {
		w.mu.Unlock()
		return
	}
	w.last = time.Now()
	w.mu.Unlock()
	w.log.Warn("Redis 不可用，降级为内存实现（可用性优先于强一致）",
		"component", w.component, "err", err)
}

// ---------------------------------------------------------------------------
// RedisLimiter —— Redis 令牌桶限流（key: herald:ratelimit:<channel>）
// ---------------------------------------------------------------------------

// RedisLimiter 是 RateLimiter 的 Redis 实现（Lua 原子扣减，多实例共享）。
// Redis 不可用时降级 MemLimiter 并告警；调用不报错（可用性优先）。
type RedisLimiter struct {
	client redis.UniversalClient
	fb     *MemLimiter // 内存降级副本（镜像全部调用，断线时无缝接管）
	warn   *warnThrottle
}

var _ limiterAPI = (*RedisLimiter)(nil)

// NewRedisLimiter 返回 Redis 令牌桶限流器（log 可为 nil）。
func NewRedisLimiter(client redis.UniversalClient, log *slog.Logger) *RedisLimiter {
	return &RedisLimiter{
		client: client,
		fb:     NewMemLimiter(),
		warn:   newWarnThrottle(log, "ratelimit"),
	}
}

// Allow 实现 limiterAPI（语义与 MemLimiter.Allow 一致）。
func (l *RedisLimiter) Allow(ctx context.Context, key string, ratePerSec float64, burst int) (bool, error) {
	if ratePerSec <= 0 {
		return true, nil // 不限流
	}
	if burst <= 0 {
		burst = 1
	}
	fbOK, _ := l.fb.Allow(ctx, key, ratePerSec, burst) // 镜像：保持内存副本状态连续
	allowed, _, err := l.lua(ctx, key, ratePerSec, burst, 1)
	if err != nil {
		l.warn.redisDown(err)
		return fbOK, nil // 降级：内存实现接管，业务不中断
	}
	return allowed, nil
}

// Peek 实现 limiterAPI（语义与 MemLimiter.Peek 一致：无消耗探测）。
func (l *RedisLimiter) Peek(key string, ratePerSec float64, burst int) float64 {
	if ratePerSec <= 0 {
		return 1
	}
	if burst <= 0 {
		burst = 1
	}
	_, tokens, err := l.lua(context.Background(), key, ratePerSec, burst, 0)
	if err != nil {
		l.warn.redisDown(err)
		return l.fb.Peek(key, ratePerSec, burst) // 降级
	}
	return tokens
}

// lua 执行令牌桶脚本；cost=0 为 Peek（不消耗不落盘）。
func (l *RedisLimiter) lua(ctx context.Context, key string, ratePerSec float64, burst, cost int) (bool, float64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, redisOpTimeout)
	defer cancel()
	res, err := rateLimitScript.Run(ctx, l.client, []string{rateLimitKeyPrefix + key},
		time.Now().UnixMilli(), ratePerSec, burst, cost).Slice()
	if err != nil {
		return false, 0, err
	}
	allowed := false
	tokens := 0.0
	if len(res) > 0 {
		if n, ok := res[0].(int64); ok {
			allowed = n == 1
		}
	}
	if len(res) > 1 {
		if s, ok := res[1].(string); ok {
			tokens, _ = strconv.ParseFloat(s, 64)
		}
	}
	return allowed, tokens, nil
}

// ---------------------------------------------------------------------------
// RedisBreaker —— Redis 熔断状态机（key: herald:breaker:<channel>）
// ---------------------------------------------------------------------------

// breakerOverride 是渠道级熔断参数覆盖（<=0 的维度回退全局值，同 MemBreaker）。
type breakerOverride struct {
	failures int
	cooldown time.Duration
}

// RedisBreaker 是 Breaker 的 Redis 实现：计数 + 状态存 Redis（多实例共享），
// Lua 实现 closed/open/half-open 状态机，语义与 MemBreaker 一致
// （含 BlockedNow 惰性冷却推进）。Redis 不可用时降级 MemBreaker 并告警。
type RedisBreaker struct {
	client    redis.UniversalClient
	fb        *MemBreaker // 内存降级副本（镜像全部调用）
	warn      *warnThrottle
	mu        sync.RWMutex
	opts      Options
	overrides map[string]breakerOverride
}

var _ breakerAPI = (*RedisBreaker)(nil)

// NewRedisBreaker 返回 Redis 熔断器（log 可为 nil）。
func NewRedisBreaker(client redis.UniversalClient, opts Options, log *slog.Logger) *RedisBreaker {
	o := opts.withDefaults()
	return &RedisBreaker{
		client:    client,
		fb:        NewMemBreaker(o),
		warn:      newWarnThrottle(log, "breaker"),
		opts:      o,
		overrides: make(map[string]breakerOverride),
	}
}

// Configure 登记渠道级熔断覆盖（语义与 MemBreaker.Configure 一致）。
func (b *RedisBreaker) Configure(key string, failures int, cooldown time.Duration) {
	b.mu.Lock()
	b.overrides[key] = breakerOverride{failures: failures, cooldown: cooldown}
	b.mu.Unlock()
	b.fb.Configure(key, failures, cooldown)
}

// SetOptions 热更新全局熔断参数（语义与 MemBreaker.SetOptions 一致）。
func (b *RedisBreaker) SetOptions(failures int, cooldown time.Duration) {
	b.mu.Lock()
	if failures > 0 {
		b.opts.FailureThreshold = failures
	}
	if cooldown > 0 {
		b.opts.OpenCooldown = cooldown
	}
	b.mu.Unlock()
	b.fb.SetOptions(failures, cooldown)
}

// effective 解析生效阈值/冷却（override 优先，<=0 回退全局，同 thresholdOf/cooldownOf）。
func (b *RedisBreaker) effective(key string) (int, time.Duration) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	thr, cd := b.opts.FailureThreshold, b.opts.OpenCooldown
	if o, ok := b.overrides[key]; ok {
		if o.failures > 0 {
			thr = o.failures
		}
		if o.cooldown > 0 {
			cd = o.cooldown
		}
	}
	return thr, cd
}

// BlockedNow 返回当前是否应阻塞，并惰性推进状态机（语义与 MemBreaker.BlockedNow 一致）。
func (b *RedisBreaker) BlockedNow(key string) bool {
	fbBlocked := b.fb.BlockedNow(key) // 镜像：内存副本同步推进
	thr, cd := b.effective(key)
	res, err := b.op(key, "blocked", thr, cd)
	if err != nil {
		b.warn.redisDown(err)
		return fbBlocked // 降级
	}
	return res == 1
}

// Allow 实现 Breaker（半开只放行一次试探，语义与 MemBreaker.Allow 一致）。
func (b *RedisBreaker) Allow(key string) bool {
	fbOK := b.fb.Allow(key) // 镜像
	thr, cd := b.effective(key)
	res, err := b.op(key, "allow", thr, cd)
	if err != nil {
		b.warn.redisDown(err)
		return fbOK // 降级
	}
	return res == 1
}

// RecordSuccess 实现 Breaker（语义与 MemBreaker.RecordSuccess 一致）。
func (b *RedisBreaker) RecordSuccess(key string) {
	b.fb.RecordSuccess(key) // 镜像
	thr, cd := b.effective(key)
	if _, err := b.op(key, "success", thr, cd); err != nil {
		b.warn.redisDown(err) // 降级：内存副本已记录
	}
}

// RecordFailure 实现 Breaker（语义与 MemBreaker.RecordFailure 一致）。
func (b *RedisBreaker) RecordFailure(key string) {
	b.fb.RecordFailure(key) // 镜像
	thr, cd := b.effective(key)
	if _, err := b.op(key, "failure", thr, cd); err != nil {
		b.warn.redisDown(err) // 降级：内存副本已记录
	}
}

// Snapshot 实现 Breaker（不推进状态机，语义与 MemBreaker.Snapshot 一致）。
func (b *RedisBreaker) Snapshot(key string) BreakerSnapshot {
	snap, err := b.readSnapshot(key)
	if err != nil {
		b.warn.redisDown(err)
		return b.fb.Snapshot(key) // 降级
	}
	if snap == nil {
		return BreakerSnapshot{State: BreakerClosed} // 未触碰 = closed 零值（同 mem）
	}
	return *snap
}

// All 实现 Breaker：扫描全部 breaker 键 + Configure 过的渠道零值条目
// （与 MemBreaker.getOrCreate 建条目语义一致）。
func (b *RedisBreaker) All() map[string]BreakerSnapshot {
	out, err := b.scanAll()
	if err != nil {
		b.warn.redisDown(err)
		return b.fb.All() // 降级
	}
	b.mu.RLock()
	for k := range b.overrides {
		if _, ok := out[k]; !ok {
			out[k] = BreakerSnapshot{State: BreakerClosed}
		}
	}
	b.mu.RUnlock()
	return out
}

// op 执行一次状态机操作（allow/blocked/success/failure）。
func (b *RedisBreaker) op(key, operation string, thr int, cd time.Duration) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	return breakerScript.Run(ctx, b.client, []string{breakerKeyPrefix + key},
		time.Now().UnixMilli(), thr, cd.Milliseconds(), operation).Int64()
}

// readSnapshot 读单渠道快照；键不存在返回 (nil, nil)。
func (b *RedisBreaker) readSnapshot(key string) (*BreakerSnapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	m, err := b.client.HGetAll(ctx, breakerKeyPrefix+key).Result()
	if err != nil {
		return nil, err
	}
	if len(m) == 0 {
		return nil, nil
	}
	snap := BreakerSnapshot{State: BreakerState(m["state"]), LastOutcome: m["last"]}
	if fails, err := strconv.Atoi(m["fails"]); err == nil {
		snap.ConsecutiveFailures = fails
	}
	if ms, err := strconv.ParseInt(m["opened"], 10, 64); err == nil && m["opened"] != "" {
		t := time.UnixMilli(ms)
		snap.OpenedAt = &t
	}
	return &snap, nil
}

// scanAll 扫描 herald:breaker:* 全部快照。
func (b *RedisBreaker) scanAll() (map[string]BreakerSnapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	defer cancel()
	out := make(map[string]BreakerSnapshot)
	var cursor uint64
	for {
		keys, next, err := b.client.Scan(ctx, cursor, breakerKeyPrefix+"*", 100).Result()
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			ch := strings.TrimPrefix(k, breakerKeyPrefix)
			if snap, err := b.readSnapshot(ch); err == nil && snap != nil {
				out[ch] = *snap
			}
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// RedisGate —— Redis 共享后端渠道准入门
// ---------------------------------------------------------------------------

// RedisGate 是渠道准入门的 Redis 共享实现：令牌桶 + 熔断状态存 Redis
// （多实例共享），ChannelGate 语义与内存 Gate 完全一致（同一组语义测试）。
// Redis 不可用时逐调用降级内存实现并告警（可用性优先于强一致）。
type RedisGate struct {
	*Gate
	client redis.UniversalClient
}

var _ GateAPI = (*RedisGate)(nil)

// NewRedisGate 以 Redis 后端构造渠道准入门；client 由本 Gate 接管（Close 关闭）。
func NewRedisGate(client redis.UniversalClient, opts Options, m obs.Metrics, log *slog.Logger) *RedisGate {
	return &RedisGate{
		Gate:   newGate(NewRedisLimiter(client, log), NewRedisBreaker(client, opts, log), m),
		client: client,
	}
}

// Close 关闭底层 Redis 连接。
func (g *RedisGate) Close() error {
	return g.client.Close()
}

// NewGateFromConfig 按配置选择渠道准入闸：
//
//	redis.addr 空   → 内存 Gate（单实例，业务语义不变）
//	redis.addr 非空 → RedisGate（多实例共享限流/熔断状态）
//
// Redis 连不上只告警、按降级运行（启动不阻断），连接恢复后自动回 Redis。
func NewGateFromConfig(redisAddr, redisPassword string, redisDB int, opts Options, m obs.Metrics, log *slog.Logger) GateAPI {
	if strings.TrimSpace(redisAddr) == "" {
		return NewGate(opts, m) // MemGate：单实例内存行为
	}
	if log == nil {
		log = slog.Default()
	}
	client := redis.NewClient(&redis.Options{
		Addr:         redisAddr,
		Password:     redisPassword,
		DB:           redisDB,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  redisOpTimeout,
		WriteTimeout: redisOpTimeout,
		MaxRetries:   1,
	})
	ctx, cancel := context.WithTimeout(context.Background(), redisOpTimeout)
	err := client.Ping(ctx).Err()
	cancel()
	if err != nil {
		log.Warn("Redis 连接失败，限流/熔断将降级为内存实现（可用性优先于强一致）",
			"addr", redisAddr, "err", err)
	} else {
		log.Info("Redis 已启用：限流/熔断状态多实例共享", "addr", redisAddr, "db", redisDB)
	}
	return NewRedisGate(client, opts, m, log)
}
