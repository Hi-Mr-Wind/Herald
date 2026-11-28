package retention

import (
	"encoding/json"
	"strings"
)

// redactedPlaceholder 是敏感配置值的脱敏占位符。
const redactedPlaceholder = "***"

// redactJSON 对 config_snapshot JSON 做脱敏：键名（大小写不敏感）含
// secret / token / password / key 的值整体替换为 "***"，其余递归下钻
// （对象与数组）。非法 JSON 无法逐键脱敏，整体替换为 "***"（防泄凭据优先）。
func redactJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return json.RawMessage(`"` + redactedPlaceholder + `"`)
	}
	out, err := json.Marshal(redactValue(v))
	if err != nil {
		return json.RawMessage(`"` + redactedPlaceholder + `"`)
	}
	return out
}

// redactValue 递归脱敏已解码的 JSON 值（map/slice 原地修改）。
func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for key, val := range t {
			if sensitiveKey(key) {
				t[key] = redactedPlaceholder
			} else {
				t[key] = redactValue(val)
			}
		}
		return t
	case []any:
		for i, val := range t {
			t[i] = redactValue(val)
		}
		return t
	default:
		return v
	}
}

// sensitiveKey 判断配置键名是否疑似凭据：含 secret / token / password / key。
func sensitiveKey(key string) bool {
	k := strings.ToLower(key)
	return strings.Contains(k, "secret") ||
		strings.Contains(k, "token") ||
		strings.Contains(k, "password") ||
		strings.Contains(k, "key")
}
