package obs

import (
	"sync"
	"testing"
	"time"
)

func TestSysSampler_防抖与环(t *testing.T) {
	base := time.Unix(1_800_000_000, 0)
	now := base
	s := NewSysSampler()
	s.nowFn = func() time.Time { return now }

	s.Sample()
	now = base.Add(3 * time.Second) // 10s 内：不落环
	s.Sample()
	if n := len(s.History()); n != 1 {
		t.Fatalf("防抖期内应只 1 个环点，实际 %d", n)
	}

	now = base.Add(30 * time.Second)
	m := s.Sample()
	if n := len(s.History()); n != 2 {
		t.Fatalf("跨防抖期应 2 个环点，实际 %d", n)
	}
	if m.Goroutines <= 0 {
		t.Fatalf("goroutines 应 >0，实际 %d", m.Goroutines)
	}

	// 环上限 60：连续快速推进时间戳灌满后截断。
	for i := 0; i < 70; i++ {
		now = now.Add(11 * time.Second)
		s.Sample()
	}
	h := s.History()
	if len(h) != 60 {
		t.Fatalf("环应上限 60，实际 %d", len(h))
	}
	for i := 1; i < len(h); i++ {
		if h[i].T < h[i-1].T {
			t.Fatalf("历史应时间升序: %v", h)
		}
	}
}

func TestSysSampler_并发不竞态(t *testing.T) {
	s := NewSysSampler()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				s.Sample()
				s.History()
			}
		}()
	}
	wg.Wait()
}
