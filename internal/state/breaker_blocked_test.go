package state

import (
	"testing"
	"time"
)

// 回归（2026-11-27 实测死锁）：open 渠道被认领排除后 Allow 不再被调用，
// 若半开转移只发生在 Allow 里，熔断器永远醒不过来。BlockedNow 必须自行
// 做惰性冷却推进：冷却到期后 Blocked() 应放行（半开探测可被认领）。
func TestBreaker_BlockedNow冷却推进(t *testing.T) {
	b := NewMemBreaker(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})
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

	// Gate.Blocked 同语义（端到端：排除清单自行恢复）。
	g, _ := newTestGate(1, 50*time.Millisecond)
	g.Record("ch9", false)
	if !containsStr(g.Blocked(), "ch9") {
		t.Fatal("open 时 Blocked() 应含 ch9")
	}
	time.Sleep(60 * time.Millisecond)
	if containsStr(g.Blocked(), "ch9") {
		t.Fatal("冷却后 Blocked() 应放行 ch9（认领恢复）")
	}
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
