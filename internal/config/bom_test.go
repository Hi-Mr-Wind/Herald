package config

import (
	"os"
	"path/filepath"
	"testing"
)

// 记事本保存的配置带 UTF-8 BOM —— 必须照样加载（曾导致莫名其妙的启动失败）。
func TestLoad_容忍BOM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := "\xEF\xBB\xBF[server]\naddr = \":9999\"\n[db]\ndriver = \"postgres\"\ndsn = \"postgres://x/y\"\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("BOM 配置应加载成功: %v", err)
	}
	if cfg.Addr != ":9999" {
		t.Fatalf("Addr = %q", cfg.Addr)
	}
}
