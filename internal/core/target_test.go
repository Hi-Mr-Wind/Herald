package core

import (
	"encoding/json"
	"testing"
)

// TestResolveTarget 覆盖接收方解析的优先级与兜底：
// ①消息级 targets 非空 → 取首个 ID；
// ②消息无 targets → 渠道配置 default_target；
// ③两者都没有 / 配置非法 → 空串（不报错）。
func TestResolveTarget(t *testing.T) {
	cases := []struct {
		name    string
		targets []Target
		cfg     string
		want    string
	}{
		{
			name:    "消息级 target 优先",
			targets: []Target{{Kind: "email", ID: "alice@example.com"}},
			cfg:     `{"default_target":"oncall@example.com"}`,
			want:    "alice@example.com",
		},
		{
			name: "回落到渠道 default_target",
			cfg:  `{"host":"smtp.example.com","default_target":" oncall@example.com "}`,
			want: "oncall@example.com",
		},
		{
			name:    "首个 target ID 为空时仍回落",
			targets: []Target{{Kind: "email", ID: ""}},
			cfg:     `{"default_target":"oncall@example.com"}`,
			want:    "oncall@example.com",
		},
		{
			name: "都没有 → 空串",
			cfg:  `{"host":"smtp.example.com"}`,
		},
		{
			name: "配置不是合法 JSON → 空串",
			cfg:  `not-json`,
		},
		{
			name: "default_target 非字符串 → 空串",
			cfg:  `{"default_target":42}`,
		},
		{
			name: "配置缺省（nil）→ 空串",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cfg json.RawMessage
			if tc.cfg != "" {
				cfg = json.RawMessage(tc.cfg)
			}
			if got := ResolveTarget(tc.targets, cfg); got != tc.want {
				t.Fatalf("ResolveTarget = %q，期望 %q", got, tc.want)
			}
			// 试发只读 default_target 时语义一致（消息级 target 为空）。
			if got := DefaultTargetFromConfig(cfg); tc.targets == nil && got != tc.want {
				t.Fatalf("DefaultTargetFromConfig = %q，期望 %q", got, tc.want)
			}
		})
	}
}

// TestDefaultTargetKey 固定平台级键名（渠道配置 JSON 与文档/引擎共用）。
func TestDefaultTargetKey(t *testing.T) {
	if DefaultTargetKey != "default_target" {
		t.Fatalf("DefaultTargetKey = %q", DefaultTargetKey)
	}
}
