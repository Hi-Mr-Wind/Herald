// Package logging 提供控制台 + 按日期滚动的日志文件 Writer。
//
// 文件名形态：基名-YYYY-MM-DD.扩展名（本地日期，如 logs/herald-2026-11-26.log），
// 跨午夜自动切新文件；MaxDays 天数保留策略在启动与每次滚动时清理过期文件
// （best-effort，删除失败不影响写日志）。写入逐行直写（slog TextHandler 每条
// 日志一次 Write），不缓冲，崩溃不丢日志；单实例工具，不做多进程文件锁。
package logging

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// dayFormat 是日志文件名里的日期格式（本地日期）。
const dayFormat = "2006-01-02"

// Options 是 New 的装配参数。
type Options struct {
	// File 日志文件基路径，如 logs/herald.log；空 = 只打控制台。
	File string
	// MaxDays 旧日志保留天数（含今天），0 = 永久保留；仅 File 非空时生效。
	MaxDays int
	// Console 控制台输出（nil = os.Stdout）。
	Console io.Writer
	// Now 时钟注入（测试用），nil = time.Now。
	Now func() time.Time
}

// Writer 是控制台 + 可选按日期滚动日志文件的 io.WriteCloser。
// Write/Close 并发安全；Close 幂等，Close 后 Write 返回错误。
type Writer struct {
	mu      sync.Mutex
	now     func() time.Time
	console io.Writer
	dir     string // 日志目录（File 为空时为 ""，即纯控制台）
	base    string // 文件基名，如 herald
	ext     string // 扩展名，如 .log
	maxDays int
	file    *os.File
	fileDay string // 当前文件对应的日期（dayFormat）
	closed  bool
}

// New 创建 Writer：控制台同写 + 可选的按日期滚动日志文件。
// File 非空时会创建目录、打开当日文件并执行一次过期清理；
// 打不开文件返回错误（启动失败），清理失败不返回错误（best-effort）。
func New(opts Options) (io.WriteCloser, error) {
	if opts.MaxDays < 0 {
		return nil, fmt.Errorf("logging: max_days 不能为负：%d", opts.MaxDays)
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	console := opts.Console
	if console == nil {
		console = os.Stdout
	}
	w := &Writer{now: now, console: console, maxDays: opts.MaxDays}
	if opts.File != "" {
		base := filepath.Base(opts.File)
		ext := filepath.Ext(base)
		if ext == "" {
			ext = ".log"
		} else {
			base = strings.TrimSuffix(base, ext)
		}
		if base == "" || base == "." {
			return nil, fmt.Errorf("logging: 非法日志文件路径 %q", opts.File)
		}
		w.dir, w.base, w.ext = filepath.Dir(opts.File), base, ext
		if err := os.MkdirAll(w.dir, 0o755); err != nil {
			return nil, fmt.Errorf("logging: 创建日志目录 %s 失败: %w", w.dir, err)
		}
		// 启动时清理过期日志（best-effort）。
		w.cleanupLocked(now())
	}
	return w, nil
}

// Write 写一条日志：文件（按当前日期滚动）+ 控制台同写。
// 文件不可用时仍写控制台，并把文件错误返回给调用方。
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, errors.New("logging: writer 已关闭")
	}
	var firstErr error
	if w.dir != "" {
		if err := w.ensureFileLocked(w.now()); err != nil {
			firstErr = err
		} else if _, err := w.file.Write(p); err != nil {
			firstErr = err
		}
	}
	if _, err := w.console.Write(p); err != nil && firstErr == nil {
		firstErr = err
	}
	return len(p), firstErr
}

// Close 关闭日志文件；幂等（重复 Close 返回 nil）。控制台由调用方持有，不关闭。
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		return err
	}
	return nil
}

// ensureFileLocked 按当前日期打开（或滚动到）当日日志文件。
func (w *Writer) ensureFileLocked(now time.Time) error {
	day := now.In(time.Local).Format(dayFormat)
	if w.file != nil && w.fileDay == day {
		return nil
	}
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	name := filepath.Join(w.dir, w.base+"-"+day+w.ext)
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("logging: 打开日志文件 %s 失败: %w", name, err)
	}
	w.file, w.fileDay = f, day
	// 滚动时清理过期日志（best-effort）。
	w.cleanupLocked(now)
	return nil
}

// cleanupLocked 删除超过保留期的本组日志文件：保留最近 maxDays 天（含今天），
// 日期 <= 今天-maxDays 的文件删除。只匹配 "基名-YYYY-MM-DD.扩展名" 严格形态，
// 其它文件一律不动。maxDays <= 0 不清理。
func (w *Writer) cleanupLocked(now time.Time) {
	if w.maxDays <= 0 {
		return
	}
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return
	}
	year, month, day := now.In(time.Local).Date()
	cutoff := time.Date(year, month, day, 0, 0, 0, 0, time.Local).AddDate(0, 0, -w.maxDays)
	prefix, suffix := w.base+"-", w.ext
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		part := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		fileDay, err := time.ParseInLocation(dayFormat, part, time.Local)
		if err != nil {
			continue // 非 "基名-YYYY-MM-DD.扩展名" 形态，不动
		}
		if !fileDay.After(cutoff) {
			_ = os.Remove(filepath.Join(w.dir, name)) // best-effort
		}
	}
}
