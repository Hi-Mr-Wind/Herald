package mcp

import (
	"net/http"
	"testing"
	"time"
)

// TestLoadConfig 环境变量契约：HERALD_API_KEY 必填，HERALD_API_BASE 缺省本机。
func TestLoadConfig(t *testing.T) {
	t.Setenv("HERALD_API_KEY", "")
	t.Setenv("HERALD_API_BASE", "")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("缺 HERALD_API_KEY 应报错")
	}

	t.Setenv("HERALD_API_KEY", "pk_test")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.APIKey != "pk_test" {
		t.Fatalf("APIKey = %q", cfg.APIKey)
	}
	if cfg.BaseURL != DefaultBaseURL {
		t.Fatalf("BaseURL 缺省 = %q，期望 %q", cfg.BaseURL, DefaultBaseURL)
	}

	t.Setenv("HERALD_API_BASE", "http://10.0.0.5:9000/")
	cfg, err = LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.BaseURL != "http://10.0.0.5:9000" {
		t.Fatalf("BaseURL 未去尾斜杠: %q", cfg.BaseURL)
	}
}

// TestNewClientTimeout HTTP 客户端超时 30s（实现要求）。
func TestNewClientTimeout(t *testing.T) {
	c := NewClient(Config{BaseURL: "http://127.0.0.1:1", APIKey: "k"})
	if c.http.Timeout != 30*time.Second {
		t.Fatalf("超时 = %v，期望 30s", c.http.Timeout)
	}
}

// TestAPIErrorMessage 错误文案提取：{"error"} 原文优先。
func TestAPIErrorMessage(t *testing.T) {
	if got := apiErrorMessage([]byte(`{"error":"渠道 ch-x 不存在"}`), http.StatusBadRequest); got != "渠道 ch-x 不存在" {
		t.Fatalf("got %q", got)
	}
	if got := apiErrorMessage([]byte("plain text"), http.StatusBadGateway); got != "plain text" {
		t.Fatalf("got %q", got)
	}
	if got := apiErrorMessage(nil, http.StatusServiceUnavailable); got == "" {
		t.Fatal("空响应应回退状态文本")
	}
}
