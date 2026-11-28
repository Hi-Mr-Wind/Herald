package logging

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeClock 是可拨动的测试时钟。
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

// mustWrite 写一条日志并断言无错。
func mustWrite(t *testing.T, w interface{ Write([]byte) (int, error) }, s string) {
	t.Helper()
	n, err := w.Write([]byte(s))
	if err != nil {
		t.Fatalf("Write(%q) 出错: %v", s, err)
	}
	if n != len(s) {
		t.Fatalf("Write(%q) 返回 n=%d，期望 %d", s, n, len(s))
	}
}

func TestNew_ConsoleOnly(t *testing.T) {
	var buf bytes.Buffer
	w, err := New(Options{Console: &buf})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mustWrite(t, w, "line1\n")
	if got := buf.String(); got != "line1\n" {
		t.Fatalf("控制台输出 %q，期望 %q", got, "line1\n")
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestWrite_FileAndConsole(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	clock := &fakeClock{t: time.Date(2026, 11, 26, 10, 0, 0, 0, time.Local)}
	w, err := New(Options{
		File:    filepath.Join(dir, "herald.log"),
		MaxDays: 30,
		Console: &buf,
		Now:     clock.now,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mustWrite(t, w, "line1\n")
	mustWrite(t, w, "line2\n")
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 文件名带日期、内容落盘可读。
	data, err := os.ReadFile(filepath.Join(dir, "herald-2026-11-26.log"))
	if err != nil {
		t.Fatalf("读日志文件: %v", err)
	}
	if got := string(data); got != "line1\nline2\n" {
		t.Fatalf("文件内容 %q，期望 %q", got, "line1\nline2\n")
	}
	if got := buf.String(); got != "line1\nline2\n" {
		t.Fatalf("控制台内容 %q，期望 %q", got, "line1\nline2\n")
	}
}

func TestRollover_AcrossMidnight(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	clock := &fakeClock{t: time.Date(2026, 11, 26, 23, 59, 0, 0, time.Local)}
	w, err := New(Options{
		File:    filepath.Join(dir, "herald.log"),
		MaxDays: 0,
		Console: &buf,
		Now:     clock.now,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mustWrite(t, w, "day1\n")

	// 拨到次日：下一次写自动切新文件。
	clock.t = time.Date(2026, 11, 27, 0, 0, 1, 0, time.Local)
	mustWrite(t, w, "day2\n")
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	d1, err := os.ReadFile(filepath.Join(dir, "herald-2026-11-26.log"))
	if err != nil {
		t.Fatalf("读 day1 文件: %v", err)
	}
	if got := string(d1); got != "day1\n" {
		t.Fatalf("day1 文件内容 %q，期望 %q", got, "day1\n")
	}
	d2, err := os.ReadFile(filepath.Join(dir, "herald-2026-11-27.log"))
	if err != nil {
		t.Fatalf("读 day2 文件: %v", err)
	}
	if got := string(d2); got != "day2\n" {
		t.Fatalf("day2 文件内容 %q，期望 %q", got, "day2\n")
	}
	if got := buf.String(); got != "day1\nday2\n" {
		t.Fatalf("控制台内容 %q，期望 %q", got, "day1\nday2\n")
	}
}

func TestCleanup_MaxDays(t *testing.T) {
	dir := t.TempDir()
	// 保留 30 天（含今天 2026-11-26）：cutoff = 2026-10-27，<= cutoff 删除。
	for _, name := range []string{
		"herald-2026-10-01.log", // 过期
		"herald-2026-10-27.log", // 边界（= cutoff），过期
		"herald-2026-10-28.log", // 保留
		"herald-2026-11-26.log", // 今天，保留
		"herald-2026-99-99.log", // 日期非法，不动
		"herald-old.log",        // 非本组形态，不动
		"other-2020-01-01.log",  // 别的基名，不动
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("准备 %s: %v", name, err)
		}
	}
	clock := &fakeClock{t: time.Date(2026, 11, 26, 8, 0, 0, 0, time.Local)}
	w, err := New(Options{
		File:    filepath.Join(dir, "herald.log"),
		MaxDays: 30,
		Console: &bytes.Buffer{},
		Now:     clock.now,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer w.Close()

	_, err = os.Stat(filepath.Join(dir, "herald-2026-10-01.log"))
	if !os.IsNotExist(err) {
		t.Fatalf("过期文件 2026-10-01 应删除，stat err=%v", err)
	}
	_, err = os.Stat(filepath.Join(dir, "herald-2026-10-27.log"))
	if !os.IsNotExist(err) {
		t.Fatalf("边界文件 2026-10-27（= cutoff）应删除，stat err=%v", err)
	}
	for _, name := range []string{
		"herald-2026-10-28.log",
		"herald-2026-11-26.log",
		"herald-2026-99-99.log",
		"herald-old.log",
		"other-2020-01-01.log",
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s 应保留，stat err=%v", name, err)
		}
	}
}

func TestCleanup_OnRollover(t *testing.T) {
	dir := t.TempDir()
	clock := &fakeClock{t: time.Date(2026, 11, 26, 8, 0, 0, 0, time.Local)}
	w, err := New(Options{
		File:    filepath.Join(dir, "herald.log"),
		MaxDays: 1, // 只保留今天；昨天滚动时清掉
		Console: &bytes.Buffer{},
		Now:     clock.now,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer w.Close()
	mustWrite(t, w, "day1\n")

	// 昨天的日志（保留期外）；滚动到明天时应被清理。
	if err := os.WriteFile(filepath.Join(dir, "herald-2026-11-25.log"), []byte("old"), 0o644); err != nil {
		t.Fatalf("准备旧文件: %v", err)
	}
	clock.t = time.Date(2026, 11, 27, 8, 0, 0, 0, time.Local)
	mustWrite(t, w, "day3\n")

	_, err = os.Stat(filepath.Join(dir, "herald-2026-11-25.log"))
	if !os.IsNotExist(err) {
		t.Fatalf("滚动后应清理过期文件 2026-11-25，stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "herald-2026-11-27.log")); err != nil {
		t.Fatalf("新日期文件应存在: %v", err)
	}
}

func TestClose_Idempotent(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	w, err := New(Options{
		File:    filepath.Join(dir, "herald.log"),
		Console: &buf,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := w.Close(); err != nil {
			t.Fatalf("第 %d 次 Close 出错: %v", i+1, err)
		}
	}
	if _, err := w.Write([]byte("x")); err == nil {
		t.Fatal("Close 后 Write 应返回错误")
	}
	if got := buf.String(); got != "" {
		t.Fatalf("Close 后不应再写控制台，得到 %q", got)
	}
}

func TestNew_NegativeMaxDays(t *testing.T) {
	if _, err := New(Options{MaxDays: -1}); err == nil {
		t.Fatal("max_days < 0 应报错")
	}
}

func TestNew_ExtDefaultAndCustom(t *testing.T) {
	dir := t.TempDir()
	clock := &fakeClock{t: time.Date(2026, 11, 26, 8, 0, 0, 0, time.Local)}

	// 无扩展名 → .log。
	w, err := New(Options{File: filepath.Join(dir, "a"), Console: &bytes.Buffer{}, Now: clock.now})
	if err != nil {
		t.Fatalf("New(a): %v", err)
	}
	mustWrite(t, w, "x")
	w.Close()
	if _, err := os.Stat(filepath.Join(dir, "a-2026-11-26.log")); err != nil {
		t.Fatalf("无扩展名应生成 .log 文件: %v", err)
	}

	// 自定义扩展名保留。
	w2, err := New(Options{File: filepath.Join(dir, "b.txt"), Console: &bytes.Buffer{}, Now: clock.now})
	if err != nil {
		t.Fatalf("New(b.txt): %v", err)
	}
	mustWrite(t, w2, "y")
	w2.Close()
	if _, err := os.Stat(filepath.Join(dir, "b-2026-11-26.txt")); err != nil {
		t.Fatalf("自定义扩展名应保留: %v", err)
	}
}
