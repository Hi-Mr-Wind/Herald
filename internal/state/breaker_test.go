package state

import (
	"testing"
	"time"
)

func TestMemBreaker_ThresholdOpens(t *testing.T) {
	b := NewMemBreaker(Options{FailureThreshold: 3, OpenCooldown: 100 * time.Millisecond})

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

func TestMemBreaker_CooldownAndHalfOpen(t *testing.T) {
	b := NewMemBreaker(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})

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

func TestMemBreaker_HalfOpenSuccessCloses(t *testing.T) {
	b := NewMemBreaker(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})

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

func TestMemBreaker_HalfOpenFailureReopens(t *testing.T) {
	b := NewMemBreaker(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})

	b.RecordFailure("ch1")
	b.RecordFailure("ch1")
	time.Sleep(60 * time.Millisecond)
	b.Allow("ch1") // half-open

	b.RecordFailure("ch1")
	if s := b.Snapshot("ch1"); s.State != BreakerOpen {
		t.Fatalf("after half-open failure: want open, got %s", s.State)
	}
}

func TestMemBreaker_All(t *testing.T) {
	b := NewMemBreaker(Options{FailureThreshold: 2, OpenCooldown: 50 * time.Millisecond})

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
