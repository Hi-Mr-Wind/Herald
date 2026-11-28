package state

import (
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/obs"
)

// SetBreakerOptions 必须即时生效：阈值改小后立即按新阈值开路。
func TestSetBreakerOptionsImmediate(t *testing.T) {
	g := NewGate(Options{FailureThreshold: 5, OpenCooldown: time.Minute}, obs.Nop())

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

// ConfigureBreaker 渠道级覆盖：仅该渠道用更小阈值/更短冷却。
func TestConfigureBreakerOverride(t *testing.T) {
	g := NewGate(Options{FailureThreshold: 5, OpenCooldown: time.Minute}, obs.Nop())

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

// SetRateBurstDefault 热生效：未显式配置 burst 的渠道按缺省容量限流。
func TestSetRateBurstDefault(t *testing.T) {
	g := NewGate(Options{}, obs.Nop())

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
