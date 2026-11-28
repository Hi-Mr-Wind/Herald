package state

import (
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/obs"
)

// fakeMetrics 记录 BreakerTransition 事件供断言。
type fakeMetrics struct {
	transitions []transitionEvent
}

type transitionEvent struct {
	channel string
	from    string
	to      string
}

func (f *fakeMetrics) NotifyReceived(string)                                              {}
func (f *fakeMetrics) DeliveryAttempt(string, string, obs.DeliveryOutcome, time.Duration) {}
func (f *fakeMetrics) RateLimited(string)                                                 {}
func (f *fakeMetrics) BreakerTransition(channel, from, to string) {
	f.transitions = append(f.transitions, transitionEvent{channel, from, to})
}
func (f *fakeMetrics) StrategySuppressed(string, string) {}
func newTestGate(threshold int, cooldown time.Duration) (*Gate, *fakeMetrics) {
	fm := &fakeMetrics{}
	g := NewGate(Options{FailureThreshold: threshold, OpenCooldown: cooldown}, fm)
	return g, fm
}

func TestGate_ConfigureAllowBlocked(t *testing.T) {
	g, _ := newTestGate(3, 100*time.Millisecond)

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
	blocked := g.Blocked()
	found := false
	for _, ch := range blocked {
		if ch == "ch2" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Blocked: want ch2 in %v", blocked)
	}
}

func TestGate_BreakerBlocks(t *testing.T) {
	g, fm := newTestGate(2, 50*time.Millisecond)

	// 连续失败触发熔断
	g.Record("ch1", false)
	g.Record("ch1", false)

	if s := g.BreakerSnapshots()["ch1"]; s.State != BreakerOpen {
		t.Fatalf("want open, got %s", s.State)
	}

	// Blocked 应包含 ch1（熔断 open）
	blocked := g.Blocked()
	found := false
	for _, ch := range blocked {
		if ch == "ch1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Blocked: want ch1 in %v", blocked)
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

func TestGate_HalfOpenTrial(t *testing.T) {
	g, _ := newTestGate(2, 50*time.Millisecond)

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

func TestGate_RecordMetricsTransition(t *testing.T) {
	g, fm := newTestGate(3, 100*time.Millisecond)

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

func TestGate_AllowRateLimited(t *testing.T) {
	g, _ := newTestGate(5, 100*time.Millisecond)
	g.Configure("ch1", 10, 1)

	if !g.Allow("ch1") {
		t.Fatal("first: want true")
	}
	if g.Allow("ch1") {
		t.Fatal("burst=1 second: want false")
	}
}
