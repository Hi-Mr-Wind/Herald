package plugin

import (
	"net/url"
	"regexp"
)

// 凭据泄漏防护：渠道 webhook URL（如 ?access_token=...）、错误文本、
// 试发报告与日志里的 URL 统一打码。敏感判定：URL 用户信息（user:pass@）
// 与名字含 password/token/secret/key/sign/auth/credential 的 query 参数值。
// 只用于展示面（日志/错误/报告）打码；实际请求仍用原始 URL。

// redactValue 是打码占位符。
const redactValue = "***"

// sensitiveNamePattern 匹配敏感字段名片段（query 参数名 / 文本键名）。
// "key" 片段会连带命中 api_key/apikey；宁可多打码不漏打码。
var sensitiveNamePattern = regexp.MustCompile(`(?i)(password|passwd|token|secret|key|sign(ature)?|auth|credential)`)

// textSecretsPattern 匹配任意文本里的 URL 凭证：
//   - scheme://user:pass@host → scheme://***@host；
//   - [?&;]<含敏感词的参数名>=<值> → =***（错误文本里 *url.Error 回显的完整 URL）。
var (
	textUserinfoPattern    = regexp.MustCompile(`(://)[^/@\s]+@`)
	textSecretParamPattern = regexp.MustCompile(
		`(?i)([?&;][^=&\s'"` + "`" + `]*?(?:password|passwd|token|secret|api[_-]?key|key|sign(ature)?|auth|credential)[^=&\s'"` + "`" + `]*=)[^&\s'"` + "`" + `]*`)
)

// MaskURLSecrets 对 URL 打码：用户信息与敏感 query 参数值替换为 ***。
// 解析失败时退化为 MaskSecretsInText 的正则打码。
func MaskURLSecrets(rawURL string) string {
	if rawURL == "" {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" {
		return MaskSecretsInText(rawURL)
	}
	if u.User != nil {
		u.User = url.User(redactValue)
	}
	if u.RawQuery != "" {
		q := u.Query()
		for name := range q {
			if sensitiveNamePattern.MatchString(name) {
				q.Set(name, redactValue)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// MaskSecretsInText 对任意文本里的 URL 凭证打码（错误文本/日志行用）。
// 字符串原样保留其余内容，只替换用户信息与敏感 query 参数值。
func MaskSecretsInText(s string) string {
	if s == "" {
		return s
	}
	s = textUserinfoPattern.ReplaceAllString(s, "${1}"+redactValue+"@")
	return textSecretParamPattern.ReplaceAllString(s, "${1}"+redactValue)
}
