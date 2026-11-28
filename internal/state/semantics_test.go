package state

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/hi-mr-wind/herald/internal/obs"
)

// ---------------------------------------------------------------------------
// 语义套件 —— 同一组语义断言分别跑在内存实现与 Redis 实现（miniredis）上。
//
// 既有测试（mem_test / breaker_test / breaker_blocked_test / gate_test /
// hotapply_test）保持零改动；本文件把其中的语义断言参数化到被测面接口，
// Redis 后端必须一字不差地通过同一组断言。
// ---------------------------------------------------------------------------

// breakerFace 是语义套件的熔断被测面（MemBreaker / RedisBreaker 共同契约）。
type breakerFace interface {
	BlockedNow(key string) bool
	Allow(key string) bool
	RecordSuccess(key string)
	RecordFailure(key string)
	Snapshot(key string) BreakerSnapshot
	All() map[string]BreakerSnapshot
	Configure(key string, failures int, cooldown time.Duration)
	SetOptions(failures int, cooldown time.Duration)
}

// limiterFace 是语义套件的限流被测面（MemLimiter / RedisLimiter 共同契约）。
type limiterFace interface {
	Allow(ctx context.Context, key string, ratePerSec float64, burst int) (bool, error)
	Peek(key string, ratePerSec float64, burst int) float64
}

// testBackend 是一组后端工厂：redis 版每个子测试用独立 miniredis。
type testBackend struct {
	name     string
	newBreak func(t *testing.T, opts Options) breakerFace
	newLimit func(t *testing.T) limiterFace
	newGate  func(t *testing.T, opts Options, m obs.Metrics) GateAPI
}

func discardLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// newRedisClient 返回连到独立 miniredis 的客户端（随子测试回收）。
func newRedisClient(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// testBackends 返回内存与 Redis 两个后端工厂。
func testBackends() []testBackend {
	mem := testBackend{
		name:     "mem",
		newBreak: func(t *testing.T, opts Options) breakerFace { return NewMemBreaker(opts) },
		newLimit: func(t *testing.T) limiterFace { return NewMemLimiter() },
		newGate:  func(t *testing.T, opts Options, m obs.Metrics) GateAPI { return NewGate(opts, m) },
	}
	redisBackend := testBackend{
		name: "redis",
		newBreak: func(t *testing.T, opts Options) breakerFace {
			return NewRedisBreaker(newRedisClient(t), opts, discardLog())
		},
		newLimit: func(t *testing.T) limiterFace {
			return NewRedisLimiter(newRedisClient(t), discardLog())
		},
		newGate: func(t *testing.T, opts Options, m obs.Metrics) GateAPI {
			return NewRedisGate(newRedisClient(t), opts, m, discardLog())
		},
	}
	return []testBackend{mem, redisBackend}
}

// ---------------------------------------------------------------------------
// 熔断状态机语义（与 breaker_test.go / breaker_blocked_test.go 同一组断言）
// ---------------------------------------------------------------------------

func breakerThresholdOpens(t *testing.T, newB func(Options) breakerFace) {
	b := newB(Options{FailureThreshold: 3, OpenCooldown: 100 * time.Millisecond})

	// 连续 2 次失败 → closed
	for i := 0; i < 2; i++ {
		b.RecordFailure("ch1")
	}
	if s := b.Snapshot("ch1"); s.State != BreakerClosed {
		t.Fatalf("after 2 fails: want closed, got %s", s.State)
	}

	// 第 3 次 → open
	b.RecordFailure("ch1")
	if s := b.Snapshot("ch1"); s.State != BreakerOpen {
		t.Fatalf("after 3 fails: want open, got %s", s.State)
	}

	// open 时 Allow 拒绝
	if b.Allow("ch1") {
		t.Fatal("open: Allow should be false")
	}
}

func breakerCooldownAndHalfOpen(t *testing.T, newB func(Options) breakerFace) {
	b := newB(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})

	// 触发 open
	b.RecordFailure("ch1")
	b.RecordFailure("ch1")
	if s := b.Snapshot("ch1"); s.State != BreakerOpen {
		t.Fatalf("want open, got %s", s.State)
	}

	// 冷却前 → 拒绝
	if b.Allow("ch1") {
		t.Fatal("before cooldown: Allow should be false")
	}

	// 等待冷却
	time.Sleep(60 * time.Millisecond)

	// 冷却后第一次 Allow → half-open 放行
	if !b.Allow("ch1") {
		t.Fatal("after cooldown: first Allow should be true")
	}
	if s := b.Snapshot("ch1"); s.State != BreakerHalfOpen {
		t.Fatalf("want half-open, got %s", s.State)
	}

	// half-open 并发只放一个
	if b.Allow("ch1") {
		t.Fatal("half-open second Allow should be false")
	}
}

func breakerHalfOpenSuccessCloses(t *testing.T, newB func(Options) breakerFace) {
	b := newB(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})

	b.RecordFailure("ch1")
	b.RecordFailure("ch1")
	time.Sleep(60 * time.Millisecond)
	b.Allow("ch1") // half-open

	b.RecordSuccess("ch1")
	if s := b.Snapshot("ch1"); s.State != BreakerClosed {
		t.Fatalf("after half-open success: want closed, got %s", s.State)
	}
	if s := b.Snapshot("ch1"); s.ConsecutiveFailures != 0 {
		t.Fatalf("want 0 consecutive failures, got %d", s.ConsecutiveFailures)
	}
}

func breakerHalfOpenFailureReopens(t *testing.T, newB func(Options) breakerFace) {
	b := newB(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})

	b.RecordFailure("ch1")
	b.RecordFailure("ch1")
	time.Sleep(60 * time.Millisecond)
	b.Allow("ch1") // half-open

	b.RecordFailure("ch1")
	if s := b.Snapshot("ch1"); s.State != BreakerOpen {
		t.Fatalf("after half-open failure: want open, got %s", s.State)
	}
}

func breakerAll(t *testing.T, newB func(Options) breakerFace) {
	b := newB(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})

	b.RecordFailure("ch1")
	b.RecordFailure("ch1")
	b.RecordSuccess("ch2")

	all := b.All()
	if len(all) != 2 {
		t.Fatalf("All: want 2 entries, got %d", len(all))
	}
	if all["ch1"].State != BreakerOpen {
		t.Fatalf("ch1: want open, got %s", all["ch1"].State)
	}
	if all["ch2"].State != BreakerClosed {
		t.Fatalf("ch2: want closed, got %s", all["ch2"].State)
	}
}

// breakerBlockedNow冷却推进 与 TestBreaker_BlockedNow冷却推进 的熔断部分同断言。
func breakerBlockedNow冷却推进(t *testing.T, newB func(Options) breakerFace) {
	b := newB(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})
	for i := 0; i < 2; i++ {
		b.RecordFailure("ch1")
	}
	if !b.BlockedNow("ch1") {
		t.Fatal("open（冷却未到）应阻塞")
	}

	time.Sleep(60 * time.Millisecond)

	// 关键断言：只调 BlockedNow（不调 Allow）就应转半开并放行。
	if b.BlockedNow("ch1") {
		t.Fatal("冷却到期后 BlockedNow 应放行探测（否则认领死锁）")
	}
	if s := b.Snapshot("ch1"); s.State != BreakerHalfOpen {
		t.Fatalf("应转 half-open，实际 %s", s.State)
	}
	// 半开只放一个试探：Allow 消耗配额后 BlockedNow 阻塞其余。
	if !b.Allow("ch1") {
		t.Fatal("半开首次 Allow 应放行")
	}
	if !b.BlockedNow("ch1") {
		t.Fatal("试探在途时应阻塞其余")
	}
	// 试探失败 → 重新 open，冷却前阻塞。
	b.RecordFailure("ch1")
	if !b.BlockedNow("ch1") {
		t.Fatal("试探失败重新 open 后应阻塞")
	}
}

// TestBreaker语义 熔断状态机：内存与 Redis 跑同一组语义断言。
func TestBreaker语义(t *testing.T) {
	for _, b := range testBackends() {
		b := b
		t.Run(b.name, func(t *testing.T) {
			newB := func(opts Options) breakerFace { return b.newBreak(t, opts) }
			t.Run("阈值开路", func(t *testing.T) { breakerThresholdOpens(t, newB) })
			t.Run("冷却转半开", func(t *testing.T) { breakerCooldownAndHalfOpen(t, newB) })
			t.Run("半开成功闭合", func(t *testing.T) { breakerHalfOpenSuccessCloses(t, newB) })
			t.Run("半开失败重开", func(t *testing.T) { breakerHalfOpenFailureReopens(t, newB) })
			t.Run("全量快照", func(t *testing.T) { breakerAll(t, newB) })
			t.Run("BlockedNow冷却推进", func(t *testing.T) { breakerBlockedNow冷却推进(t, newB) })
		})
	}
}

// ---------------------------------------------------------------------------
// 限流语义（与 mem_test.go 的 MemLimiter 断言同组）
// ---------------------------------------------------------------------------

func limiterBurstAndRefill(t *testing.T, newL func(t *testing.T) limiterFace) {
	l := newL(t)
	ctx := context.Background()

	// burst=3, rate=10/s
	for i := 0; i < 3; i++ {
		ok, _ := l.Allow(ctx, "ch1", 10, 3)
		if !ok {
			t.Fatalf("call %d: want true", i)
		}
	}

	ok, _ := l.Allow(ctx, "ch1", 10, 3)
	if ok {
		t.Fatal("call 4 (after burst): want false")
	}

	// wait for refill: 1 token at 10/s = 100ms
	time.Sleep(110 * time.Millisecond)

	ok, _ = l.Allow(ctx, "ch1", 10, 3)
	if !ok {
		t.Fatal("after refill: want true")
	}
}

func limiterUnlimited(t *testing.T, newL func(t *testing.T) limiterFace) {
	l := newL(t)
	ctx := context.Background()

	for i := 0; i < 100; i++ {
		ok, _ := l.Allow(ctx, "ch2", 0, 5)
		if !ok {
			t.Fatalf("rate=0 call %d: want true", i)
		}
	}
}

func limiterPeek(t *testing.T, newL func(t *testing.T) limiterFace) {
	l := newL(t)
	ctx := context.Background()

	// burst=5, 消耗 5 个
	for i := 0; i < 5; i++ {
		l.Allow(ctx, "ch3", 10, 5)
	}

	p := l.Peek("ch3", 10, 5)
	if p >= 1 {
		t.Fatalf("after exhausting burst: peek want < 1, got %f", p)
	}
}

// TestLimiter语义 限流速率：内存与 Redis 跑同一组语义断言。
func TestLimiter语义(t *testing.T) {
	for _, b := range testBackends() {
		b := b
		t.Run(b.name, func(t *testing.T) {
			t.Run("突发与补充", func(t *testing.T) { limiterBurstAndRefill(t, b.newLimit) })
			t.Run("不限流", func(t *testing.T) { limiterUnlimited(t, b.newLimit) })
			t.Run("Peek无消耗", func(t *testing.T) { limiterPeek(t, b.newLimit) })
		})
	}
}

// ---------------------------------------------------------------------------
// 准入门语义（与 gate_test.go / hotapply_test.go / breaker_blocked_test.go
// 的 Gate 部分同组断言）
// ---------------------------------------------------------------------------

func gateConfigureAllowBlocked(t *testing.T, newG func(Options, obs.Metrics) GateAPI) {
	g := newG(Options{FailureThreshold: 3, OpenCooldown: 100 * time.Millisecond}, obs.Nop())

	// 未配置渠道 → 不限流
	if !g.Allow("ch1") {
		t.Fatal("unconfigured channel: Allow should be true")
	}

	// 配置 burst=2, rate=10
	g.Configure("ch2", 10, 2)
	if !g.Allow("ch2") {
		t.Fatal("ch2 first: want true")
	}
	if !g.Allow("ch2") {
		t.Fatal("ch2 second: want true")
	}
	// burst 用完
	if g.Allow("ch2") {
		t.Fatal("ch2 third: want false (burst exhausted)")
	}

	// Blocked 应包含 ch2（令牌耗尽）
	if !containsStr(g.Blocked(), "ch2") {
		t.Fatalf("Blocked: want ch2 in %v", g.Blocked())
	}
}

func gateBreakerBlocks(t *testing.T, newG func(Options, obs.Metrics) GateAPI) {
	fm := &fakeMetrics{}
	g := newG(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond}, fm)

	// 连续失败触发熔断
	g.Record("ch1", false)
	g.Record("ch1", false)

	if s := g.BreakerSnapshots()["ch1"]; s.State != BreakerOpen {
		t.Fatalf("want open, got %s", s.State)
	}

	// Blocked 应包含 ch1（熔断 open）
	if !containsStr(g.Blocked(), "ch1") {
		t.Fatalf("Blocked: want ch1 in %v", g.Blocked())
	}

	// Allow 应拒绝
	if g.Allow("ch1") {
		t.Fatal("open breaker: Allow should be false")
	}

	// 指标应有 closed→open 迁移
	if len(fm.transitions) == 0 {
		t.Fatal("want at least one BreakerTransition event")
	}
	last := fm.transitions[len(fm.transitions)-1]
	if last.from != "closed" || last.to != "open" {
		t.Fatalf("want closed→open, got %s→%s", last.from, last.to)
	}
}

func gateHalfOpenTrial(t *testing.T, newG func(Options, obs.Metrics) GateAPI) {
	g := newG(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond}, obs.Nop())

	// 触发 open
	g.Record("ch1", false)
	g.Record("ch1", false)

	// 冷却
	time.Sleep(60 * time.Millisecond)

	// 第一次 Allow → half-open 放行
	if !g.Allow("ch1") {
		t.Fatal("half-open first Allow: want true")
	}

	// 第二次 Allow → 拒绝（试探在途）
	if g.Allow("ch1") {
		t.Fatal("half-open second Allow: want false")
	}

	// 试探成功 → closed
	g.Record("ch1", true)
	if s := g.BreakerSnapshots()["ch1"]; s.State != BreakerClosed {
		t.Fatalf("after success: want closed, got %s", s.State)
	}
}

func gateRecordMetricsTransition(t *testing.T, newG func(Options, obs.Metrics) GateAPI) {
	fm := &fakeMetrics{}
	g := newG(Options{FailureThreshold: 3, OpenCooldown: 100 * time.Millisecond}, fm)

	// closed → closed（成功清零，不触发迁移）
	g.Record("ch1", true)
	g.Record("ch1", true)
	if len(fm.transitions) != 0 {
		t.Fatalf("want 0 transitions, got %d", len(fm.transitions))
	}

	// 连续失败 → open（触发迁移）
	g.Record("ch1", false)
	g.Record("ch1", false)
	g.Record("ch1", false)

	if len(fm.transitions) != 1 {
		t.Fatalf("want 1 transition, got %d", len(fm.transitions))
	}
	if fm.transitions[0].from != "closed" || fm.transitions[0].to != "open" {
		t.Fatalf("want closed→open, got %s→%s", fm.transitions[0].from, fm.transitions[0].to)
	}
}

func gateAllowRateLimited(t *testing.T, newG func(Options, obs.Metrics) GateAPI) {
	g := newG(Options{FailureThreshold: 5, OpenCooldown: 100 * time.Millisecond}, obs.Nop())
	g.Configure("ch1", 10, 1)

	if !g.Allow("ch1") {
		t.Fatal("first: want true")
	}
	if g.Allow("ch1") {
		t.Fatal("burst=1 second: want false")
	}
}

// hotapply：SetBreakerOptions 热生效（同 TestSetBreakerOptionsImmediate）。
func gateSetBreakerOptionsImmediate(t *testing.T, newG func(Options, obs.Metrics) GateAPI) {
	g := newG(Options{FailureThreshold: 5, OpenCooldown: time.Minute}, obs.Nop())

	// 全局阈值 5：2 次失败仍闭合
	g.Record("ch-a", false)
	g.Record("ch-a", false)
	if snap := g.BreakerSnapshots()["ch-a"]; snap.State != BreakerClosed {
		t.Fatalf("阈值 5 时 2 次失败: state = %s, want closed", snap.State)
	}

	// 热改为阈值 2：新渠道 2 次失败即开路
	g.SetBreakerOptions(2, time.Minute)
	g.Record("ch-b", false)
	if snap := g.BreakerSnapshots()["ch-b"]; snap.State != BreakerClosed {
		t.Fatalf("热改后 1 次失败: state = %s, want closed", snap.State)
	}
	g.Record("ch-b", false)
	if snap := g.BreakerSnapshots()["ch-b"]; snap.State != BreakerOpen {
		t.Fatalf("热改阈值 2 后 2 次失败: state = %s, want open", snap.State)
	}

	// 热改回阈值 5：同样 2 次失败不开路
	g.SetBreakerOptions(5, time.Minute)
	g.Record("ch-c", false)
	g.Record("ch-c", false)
	if snap := g.BreakerSnapshots()["ch-c"]; snap.State != BreakerClosed {
		t.Fatalf("热改阈值 5 后 2 次失败: state = %s, want closed", snap.State)
	}
}

// hotapply：ConfigureBreaker 渠道级覆盖（同 TestConfigureBreakerOverride）。
func gateConfigureBreakerOverride(t *testing.T, newG func(Options, obs.Metrics) GateAPI) {
	g := newG(Options{FailureThreshold: 5, OpenCooldown: time.Minute}, obs.Nop())

	g.ConfigureBreaker("fast", 1, 30*time.Millisecond)
	g.Record("fast", false)
	if snap := g.BreakerSnapshots()["fast"]; snap.State != BreakerOpen {
		t.Fatalf("覆盖阈值 1 后 1 次失败: state = %s, want open", snap.State)
	}
	if g.Allow("fast") {
		t.Fatal("open 中 Allow 应拒绝")
	}
	time.Sleep(40 * time.Millisecond) // 覆盖冷却 30ms 到期
	if !g.Allow("fast") {
		t.Fatal("覆盖冷却到期后应放行试探")
	}

	// 未覆盖渠道仍用全局阈值 5
	g.Record("slow", false)
	if snap := g.BreakerSnapshots()["slow"]; snap.State != BreakerClosed {
		t.Fatalf("全局阈值 5 时 1 次失败: state = %s, want closed", snap.State)
	}

	// (0,0) 覆盖 = 回退全局
	g.ConfigureBreaker("slow", 0, 0)
	g.Record("slow", false)
	if snap := g.BreakerSnapshots()["slow"]; snap.State != BreakerClosed {
		t.Fatalf("回退全局后 2 次失败: state = %s, want closed", snap.State)
	}
}

// hotapply：SetRateBurstDefault 热生效（同 TestSetRateBurstDefault）。
func gateSetRateBurstDefault(t *testing.T, newG func(Options, obs.Metrics) GateAPI) {
	g := newG(Options{}, obs.Nop())

	g.SetRateBurstDefault(2)
	g.Configure("ch", 10, 0) // 未显式配置 burst → 缺省 2

	if !g.Allow("ch") || !g.Allow("ch") {
		t.Fatal("前 2 次 Allow 应通过（burst=2）")
	}
	if g.Allow("ch") {
		t.Fatal("第 3 次 Allow 应被限流（burst=2 已耗尽）")
	}

	// 显式 burst 不受缺省值影响
	g.Configure("ch2", 10, 1)
	if !g.Allow("ch2") || g.Allow("ch2") {
		t.Fatal("显式 burst=1：第 1 次通过、第 2 次限流")
	}
}

// gateBlockedNow冷却推进 与 TestBreaker_BlockedNow冷却推进 的 Gate 部分同断言
// （端到端：排除清单自行恢复）。
func gateBlockedNow冷却推进(t *testing.T, newG func(Options, obs.Metrics) GateAPI) {
	g := newG(Options{FailureThreshold: 1, OpenCooldown: 50 * time.Millisecond}, obs.Nop())
	g.Record("ch9", false)
	if !containsStr(g.Blocked(), "ch9") {
		t.Fatal("open 时 Blocked() 应含 ch9")
	}
	time.Sleep(60 * time.Millisecond)
	if containsStr(g.Blocked(), "ch9") {
		t.Fatal("冷却后 Blocked() 应放行 ch9（认领恢复）")
	}
}

// TestGate语义 渠道准入门：内存与 Redis 跑同一组语义断言。
func TestGate语义(t *testing.T) {
	for _, b := range testBackends() {
		b := b
		t.Run(b.name, func(t *testing.T) {
			newG := func(opts Options, m obs.Metrics) GateAPI { return b.newGate(t, opts, m) }
			t.Run("配置限流与排除", func(t *testing.T) { gateConfigureAllowBlocked(t, newG) })
			t.Run("熔断阻塞", func(t *testing.T) { gateBreakerBlocks(t, newG) })
			t.Run("半开单试探", func(t *testing.T) { gateHalfOpenTrial(t, newG) })
			t.Run("迁移指标", func(t *testing.T) { gateRecordMetricsTransition(t, newG) })
			t.Run("限流拒绝", func(t *testing.T) { gateAllowRateLimited(t, newG) })
			t.Run("熔断参数热生效", func(t *testing.T) { gateSetBreakerOptionsImmediate(t, newG) })
			t.Run("渠道级熔断覆盖", func(t *testing.T) { gateConfigureBreakerOverride(t, newG) })
			t.Run("缺省突发热生效", func(t *testing.T) { gateSetRateBurstDefault(t, newG) })
			t.Run("BlockedNow冷却推进", func(t *testing.T) { gateBlockedNow冷却推进(t, newG) })
		})
	}
}

// ---------------------------------------------------------------------------
// 断线降级（Redis 不可用 → 回退内存实现并告警）
// ---------------------------------------------------------------------------

// syncBuffer 是并发安全的日志缓冲（断线告警断言用）。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// TestRedisGate_断线降级 Redis 不可用时回退内存实现并告警，业务不中断。
func TestRedisGate_断线降级(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	logBuf := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logBuf, nil))
	// 冷却取长值：降级断言要的是「open 状态连续」，不被惰性冷却推进干扰
	g := NewRedisGate(client, Options{FailureThreshold: 2, OpenCooldown: time.Minute}, obs.Nop(), log)

	// Redis 正常：限流 + 熔断按共享状态工作
	g.Configure("ch1", 10, 2)
	if !g.Allow("ch1") || !g.Allow("ch1") {
		t.Fatal("burst=2 前两次 Allow 应通过")
	}
	if g.Allow("ch1") {
		t.Fatal("burst 耗尽应限流")
	}
	g.Record("ch1", false)
	g.Record("ch1", false) // 阈值 2 → open
	if s := g.BreakerSnapshots()["ch1"]; s.State != BreakerOpen {
		t.Fatalf("正常期熔断应 open，实际 %s", s.State)
	}

	// 模拟 Redis 故障：全部命令报错
	mr.SetError("LOADING simulated outage")

	// 降级到内存副本：状态连续（open 依旧阻塞），业务不中断
	if g.Allow("ch1") {
		t.Fatal("降级后 open 渠道 Allow 应仍拒绝（内存副本连续）")
	}
	if !containsStr(g.Blocked(), "ch1") {
		t.Fatal("降级后 Blocked() 应仍含 ch1")
	}

	// 降级期的 Record 也按内存语义生效
	g.Record("ch2", false)
	g.Record("ch2", false) // 阈值 2 → open
	if s := g.BreakerSnapshots()["ch2"]; s.State != BreakerOpen {
		t.Fatalf("降级期熔断应按内存语义 open，实际 %s", s.State)
	}

	// 应输出降级告警
	if !bytes.Contains([]byte(logBuf.String()), []byte("降级")) {
		t.Fatalf("断线应输出降级告警，实际日志：%s", logBuf.String())
	}
}

// TestRedisGate_启动即不可用 启动时 Redis 连不上也只告警降级，不阻断。
func TestRedisGate_启动即不可用(t *testing.T) {
	logBuf := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logBuf, nil))
	// 127.0.0.1:1 端口未监听：Ping 快速失败
	g := NewGateFromConfig("127.0.0.1:1", "", 0,
		Options{FailureThreshold: 2, OpenCooldown: time.Minute}, obs.Nop(), log)

	// 业务照常（内存实现）
	g.Configure("ch1", 10, 2)
	if !g.Allow("ch1") {
		t.Fatal("降级期 Allow 应可用")
	}
	g.Record("ch1", false)
	g.Record("ch1", false)
	if s := g.BreakerSnapshots()["ch1"]; s.State != BreakerOpen {
		t.Fatalf("降级期熔断应 open，实际 %s", s.State)
	}
	if !containsStr(g.Blocked(), "ch1") {
		t.Fatal("降级期 Blocked() 应含 open 渠道")
	}
	if !bytes.Contains([]byte(logBuf.String()), []byte("降级")) {
		t.Fatalf("启动不可用应输出降级告警，实际日志：%s", logBuf.String())
	}
}

// TestNewGateFromConfig_选择逻辑 空 addr 用内存 Gate，非空用 RedisGate。
func TestNewGateFromConfig_选择逻辑(t *testing.T) {
	if g := NewGateFromConfig("", "", 0, Options{}, obs.Nop(), discardLog()); g == nil {
		t.Fatal("空 addr 应返回内存 Gate")
	} else if _, ok := g.(*Gate); !ok {
		t.Fatalf("空 addr 应返回 *Gate（内存），实际 %T", g)
	}

	mr := miniredis.RunT(t)
	g := NewGateFromConfig(mr.Addr(), "", 0, Options{}, obs.Nop(), discardLog())
	rg, ok := g.(*RedisGate)
	if !ok {
		t.Fatalf("非空 addr 应返回 *RedisGate，实际 %T", g)
	}
	// 空白 addr（仅空白字符）也视为未启用
	if g := NewGateFromConfig("   ", "", 0, Options{}, obs.Nop(), discardLog()); g == nil {
		t.Fatal("空白 addr 应返回内存 Gate")
	} else if _, ok := g.(*Gate); !ok {
		t.Fatalf("空白 addr 应返回 *Gate（内存），实际 %T", g)
	}
	_ = rg.Close()
}

// TestRedisGate_键空间 共享态键前缀 herald:ratelimit: / herald:breaker:。
func TestRedisGate_键空间(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	g := NewRedisGate(client, Options{FailureThreshold: 5, OpenCooldown: time.Minute}, obs.Nop(), discardLog())

	g.Configure("chan-x", 10, 2)
	g.Allow("chan-x")
	g.Record("chan-x", true)

	keys := mr.Keys()
	want := map[string]bool{"herald:ratelimit:chan-x": false, "herald:breaker:chan-x": false}
	for _, k := range keys {
		if _, ok := want[k]; ok {
			want[k] = true
		}
	}
	for k, seen := range want {
		if !seen {
			t.Fatalf("缺少共享态键 %q，实际键集 %v", k, keys)
		}
	}
}
