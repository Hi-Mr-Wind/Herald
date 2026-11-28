// SysSampler：进程运行时指标采样（首页系统资源监控供数）。
// 数据源 runtime.ReadMemStats + NumGoroutine（零依赖）；60 点环形历史，
// 采样防抖 ≥10s 一次（多端并发拉 summary 不膨胀历史）。
package obs

import (
	"runtime"
	"sync"
	"time"
)

// SysSample 是资源曲线上的一个点（t 为 unix 秒）。
type SysSample struct {
	T          int64   `json:"t"`
	HeapMB     float64 `json:"heap_mb"`
	HeapSysMB  float64 `json:"heap_sys_mb"`
	Goroutines int     `json:"goroutines"`
}

// SysMetrics 是当前时刻的运行时指标快照。
type SysMetrics struct {
	HeapAllocMB    float64 `json:"heap_alloc_mb"` // 活跃堆（MB）
	HeapSysMB      float64 `json:"heap_sys_mb"`   // 从 OS 拿到的总内存（MB）
	HeapObjects    uint64  `json:"heap_objects"`  // 堆对象数
	Goroutines     int     `json:"goroutines"`
	GCCount        uint32  `json:"gc_count"` // GC 次数
	GCTotalPauseMs float64 `json:"gc_total_pause_ms"`
	LastGCUnix     int64   `json:"last_gc_unix"` // 上次 GC 时刻（0=未发生）
}

// SysSampler 并发安全的采样器（环 60 点，时间升序）。
type SysSampler struct {
	mu     sync.Mutex
	ring   []SysSample
	max    int
	lastAt time.Time
	minGap time.Duration
	nowFn  func() time.Time // 测试注入
}

// NewSysSampler 构造采样器。
func NewSysSampler() *SysSampler {
	return &SysSampler{
		ring:   make([]SysSample, 0, 60),
		max:    60,
		minGap: 10 * time.Second,
		nowFn:  time.Now,
	}
}

// Sample 采当前值；距上次落环 ≥10s 才推进历史（防抖）。
func (s *SysSampler) Sample() SysMetrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	g := runtime.NumGoroutine()
	now := s.nowFn()
	m := SysMetrics{
		HeapAllocMB:    toMB(ms.HeapAlloc),
		HeapSysMB:      toMB(ms.Sys),
		HeapObjects:    ms.HeapObjects,
		Goroutines:     g,
		GCCount:        ms.NumGC,
		GCTotalPauseMs: float64(ms.PauseTotalNs) / 1e6,
	}
	if ms.LastGC > 0 {
		m.LastGCUnix = int64(ms.LastGC / 1e9)
	}
	if s.lastAt.IsZero() || now.Sub(s.lastAt) >= s.minGap {
		s.lastAt = now
		s.ring = append(s.ring, SysSample{
			T: now.Unix(), HeapMB: toMB(ms.HeapAlloc), HeapSysMB: toMB(ms.Sys), Goroutines: g,
		})
		if len(s.ring) > s.max {
			s.ring = s.ring[len(s.ring)-s.max:]
		}
	}
	return m
}

// History 返回最近 ≤60 个采样点（时间升序）。
func (s *SysSampler) History() []SysSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SysSample, len(s.ring))
	copy(out, s.ring)
	return out
}

func toMB(b uint64) float64 { return float64(b) / (1024 * 1024) }
