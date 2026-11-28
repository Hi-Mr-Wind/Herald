package engine

import (
	"testing"
	"time"
)

func TestNextBackoff_指数增长且封顶(t *testing.T) {
	p := RetryPolicy{
		MaxAttempts: 10,
		BaseBackoff: time.Second,
		MaxBackoff:  8 * time.Second,
		Jitter:      0, // 确定性断言
	}
	want := []time.Duration{
		1 * time.Second, // 第 1 次失败后
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		8 * time.Second, // 封顶
		8 * time.Second,
	}
	for i, w := range want {
		if got := p.NextBackoff(i + 1); got != w {
			t.Fatalf("attempts=%d: 退避 = %v，希望 %v", i+1, got, w)
		}
	}
}

func TestNextBackoff_抖动有界(t *testing.T) {
	p := RetryPolicy{BaseBackoff: time.Second, MaxBackoff: time.Minute, Jitter: 0.2}
	for i := 0; i < 100; i++ {
		got := p.NextBackoff(3) // 基准 4s
		if got < 3200*time.Millisecond || got > 4800*time.Millisecond {
			t.Fatalf("抖动越界：%v 不在 [3.2s, 4.8s]", got)
		}
	}
}

func TestNextBackoff_非法输入收敛(t *testing.T) {
	p := RetryPolicy{BaseBackoff: time.Second, MaxBackoff: time.Minute}
	if got := p.NextBackoff(0); got != time.Second {
		t.Fatalf("attempts=0 应按 1 处理，得到 %v", got)
	}
	if got := p.NextBackoff(-5); got != time.Second {
		t.Fatalf("attempts<0 应按 1 处理，得到 %v", got)
	}
}
