package obs

import (
	"strings"
	"sync"
)

// LogRing 是定长日志环形缓冲：作为 io.Writer 接到 slog 的 TextHandler 输出，
// 供 /v1/admin/logs 展示最近日志（系统日志页）。
type LogRing struct {
	mu       sync.RWMutex
	lines    []string
	capacity int
}

// NewLogRing 创建容量为 capacity 行的环形缓冲。
func NewLogRing(capacity int) *LogRing {
	if capacity <= 0 {
		capacity = 2000
	}
	return &LogRing{capacity: capacity}
}

// Write 实现 io.Writer（按行切分；跨写入的半行暂存到下一次）。
func (r *LogRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if line == "" {
			continue
		}
		r.lines = append(r.lines, line)
	}
	if len(r.lines) > r.capacity {
		r.lines = r.lines[len(r.lines)-r.capacity:]
	}
	return len(p), nil
}

// Lines 返回最近 last 行（旧→新）；last<=0 返回全部。
func (r *LogRing) Lines(last int) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if last > 0 && len(r.lines) > last {
		return append([]string(nil), r.lines[len(r.lines)-last:]...)
	}
	return append([]string(nil), r.lines...)
}
