package plugin

import (
	"strings"
	"testing"
)

// —— 凭据打码（URL/错误文本里的 access_token 等）——

func TestMaskURLSecrets_敏感参数与用户信息(t *testing.T) {
	got := MaskURLSecrets("https://user:pass@example.com/robot/send?access_token=abc123&sign=zz&room=1")
	if strings.Contains(got, "abc123") || strings.Contains(got, "user") || strings.Contains(got, "pass") || strings.Contains(got, "zz") {
		t.Errorf("敏感凭证未打码: %s", got)
	}
	if !strings.Contains(got, "access_token=%2A%2A%2A") && !strings.Contains(got, "access_token=***") {
		t.Errorf("access_token 应打码: %s", got)
	}
	if !strings.Contains(got, "room=1") {
		t.Errorf("普通参数应保留: %s", got)
	}
	// 无敏感内容的 URL 原样保留。
	plain := "https://example.com/hook?a=1"
	if MaskURLSecrets(plain) != plain {
		t.Errorf("无敏感内容应原样: %s", MaskURLSecrets(plain))
	}
}

func TestMaskSecretsInText_错误文本里的URL(t *testing.T) {
	// *url.Error 会回显完整 URL（含 query 凭证）。
	errText := `Post "https://oapi.dingtalk.com/robot/send?access_token=tok-9&x=1": dial tcp timeout`
	got := MaskSecretsInText(errText)
	if strings.Contains(got, "tok-9") {
		t.Errorf("错误文本泄露 token: %s", got)
	}
	if !strings.Contains(got, "access_token=") || !strings.Contains(got, "x=1") {
		t.Errorf("URL 其余部分应保留: %s", got)
	}
	if MaskSecretsInText("普通错误 HTTP 500") != "普通错误 HTTP 500" {
		t.Error("无凭证文本应原样")
	}
}
