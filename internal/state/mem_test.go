package state

import (
	"context"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// MemDedup 测试
// ---------------------------------------------------------------------------

func TestMemDedup_ShouldPassWindow(t *testing.T) {
	d := NewMemDedup()
	ctx := context.Background()
	window := 100 * time.Millisecond

	ok, msgID, err := d.ShouldPass(ctx, "key1", window, "msg-1")
	if err != nil || !ok || msgID != "" {
		t.Fatalf("first call: want (true, \"\"), got (%v, %q, %v)", ok, msgID, err)
	}

	ok, msgID, err = d.ShouldPass(ctx, "key1", window, "msg-2")
	if err != nil || ok || msgID != "msg-1" {
		t.Fatalf("dup call: want (false, msg-1), got (%v, %q, %v)", ok, msgID, err)
	}
}

func TestMemDedup_ExpiryAllowsPass(t *testing.T) {
	d := NewMemDedup()
	ctx := context.Background()
	window := 50 * time.Millisecond

	ok, _, _ := d.ShouldPass(ctx, "key1", window, "msg-1")
	if !ok {
		t.Fatal("first call should pass")
	}

	time.Sleep(60 * time.Millisecond)

	ok, msgID, _ := d.ShouldPass(ctx, "key1", window, "msg-2")
	if !ok || msgID != "" {
		t.Fatalf("after expiry: want (true, \"\"), got (%v, %q)", ok, msgID)
	}
}

func TestMemDedup_Cleanup(t *testing.T) {
	d := NewMemDedup()
	ctx := context.Background()
	window := 30 * time.Millisecond

	d.ShouldPass(ctx, "k1", window, "m1")
	d.ShouldPass(ctx, "k2", window, "m2")

	time.Sleep(40 * time.Millisecond)

	if err := d.Cleanup(ctx); err != nil {
		t.Fatalf("Cleanup error: %v", err)
	}

	d.mu.Lock()
	n := len(d.entries)
	d.mu.Unlock()
	if n != 0 {
		t.Fatalf("after Cleanup: want 0 entries, got %d", n)
	}
}

// ---------------------------------------------------------------------------
// MemLimiter 测试
// ---------------------------------------------------------------------------

func TestMemLimiter_BurstAndRefill(t *testing.T) {
	l := NewMemLimiter()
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

func TestMemLimiter_Unlimited(t *testing.T) {
	l := NewMemLimiter()
	ctx := context.Background()

	for i := 0; i < 100; i++ {
		ok, _ := l.Allow(ctx, "ch2", 0, 5)
		if !ok {
			t.Fatalf("rate=0 call %d: want true", i)
		}
	}
}

func TestMemLimiter_Peek(t *testing.T) {
	l := NewMemLimiter()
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
