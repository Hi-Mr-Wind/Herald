package engine

import (
	"encoding/json"
	"testing"
	"time"
)

// parseGateConfig：渠道配置的可选限流/熔断参数解析（缺省与非法值回 0）。
func TestParseGateConfig(t *testing.T) {
	cfg := json.RawMessage(`{
		"rate_per_sec": 5, "rate_burst": 20,
		"breaker_failures": 3, "breaker_cooldown_s": 45,
		"webhook_url": "https://example.com"
	}`)
	rate, burst, bf, bc := parseGateConfig(cfg)
	if rate != 5 || burst != 20 || bf != 3 || bc != 45*time.Second {
		t.Errorf("parseGateConfig = (%v,%d,%d,%v), want (5,20,3,45s)", rate, burst, bf, bc)
	}

	// 全缺省：限流不限、熔断回退全局
	rate, burst, bf, bc = parseGateConfig(json.RawMessage(`{"a":1}`))
	if rate != 0 || burst != 0 || bf != 0 || bc != 0 {
		t.Errorf("空配置 = (%v,%d,%d,%v), want 全 0", rate, burst, bf, bc)
	}

	// 非法 JSON 同样全 0
	rate, burst, bf, bc = parseGateConfig(json.RawMessage(`{broken`))
	if rate != 0 || burst != 0 || bf != 0 || bc != 0 {
		t.Errorf("非法配置 = (%v,%d,%d,%v), want 全 0", rate, burst, bf, bc)
	}
}
