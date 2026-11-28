package mcp

// 插件开发引导工具测试：plugin_dev_guide 教程内容、plugin_scaffold 骨架结构、
// id 校验（拒绝大写等非法 id）与两形态（declarative / script-js）各一例。

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestPluginDevGuideTopics ①七个 topic 各返回非空教程且含关键术语，
// 末尾统一附 plugin_scaffold 引导；全程零 REST 调用。
func TestPluginDevGuideTopics(t *testing.T) {
	keyTerms := map[string][]string{
		"overview": {
			"Provider", "declarative", "script-js", "builtin", "plugin.yaml", "目录结构",
		},
		"declarative": {
			"plugin.yaml", "declarative.yaml", "config.schema.json",
			"success_when", "retryable_when", "nil", "expr-lang",
		},
		"script-js": {
			"send(msg, config, host)", "retryable", "external_id", "hmac_sha256",
		},
		"config-schema": {
			"x-secret", "x-ui", "title", "description", "enum", "default", "表单",
		},
		"host-functions": {
			"hmac_sha256_base64", "url_encode", "host.http", "host.render", "host.smtp", "host.json",
		},
		"debug": {
			"本地装载", "试发", "系统日志", "常见错误", "白名单",
		},
		"publish": {
			".heraldplugin", "版本", "plugin_install", "检查清单",
		},
	}
	for topic, terms := range keyTerms {
		t.Run(topic, func(t *testing.T) {
			h := newHarness(t, stubOK)
			res := h.call("plugin_dev_guide", `{"topic":"`+topic+`"}`)
			mustNoError(t, res)
			got := text(t, res)
			if strings.TrimSpace(got) == "" {
				t.Fatalf("topic=%s 返回空文本", topic)
			}
			for _, term := range terms {
				if !strings.Contains(got, term) {
					t.Fatalf("topic=%s 缺关键术语 %q:\n%s", topic, term, got)
				}
			}
			if !strings.Contains(got, "plugin_scaffold") {
				t.Fatalf("topic=%s 末尾应引导调用 plugin_scaffold", topic)
			}
			if n := len(h.api.recorded()); n != 0 {
				t.Fatalf("plugin_dev_guide 应零 REST 调用，实际 %d", n)
			}
		})
	}
}

// TestPluginDevGuideDefaultTopic ②缺省 topic = overview。
func TestPluginDevGuideDefaultTopic(t *testing.T) {
	h := newHarness(t, stubOK)
	res := h.call("plugin_dev_guide", `{}`)
	mustNoError(t, res)
	if !strings.Contains(text(t, res), "overview") {
		t.Fatalf("缺省应返回 overview 教程:\n%s", text(t, res))
	}
}

// TestPluginDevGuideUnknownTopic ③非法 topic 报错并列出可选值。
func TestPluginDevGuideUnknownTopic(t *testing.T) {
	h := newHarness(t, stubOK)
	res := h.call("plugin_dev_guide", `{"topic":"nope"}`)
	mustError(t, res, `未知 topic "nope"，可选：overview / declarative / script-js / config-schema / host-functions / debug / publish`)
}

// TestPluginScaffoldDeclarative ④declarative 形态：plugin.yaml 结构正确、
// declarative.yaml 含判定表达式、config.schema.json 合法（3 个示例字段含 x-secret）、README 齐全。
func TestPluginScaffoldDeclarative(t *testing.T) {
	h := newHarness(t, stubOK)
	res := h.call("plugin_scaffold", `{"id":"demo-hook","name":"演示渠道","runtime":"declarative"}`)
	mustNoError(t, res)
	out := text(t, res)

	for _, marker := range []string{
		"plugins/demo-hook/plugin.yaml",
		"plugins/demo-hook/declarative.yaml",
		"plugins/demo-hook/config.schema.json",
		"plugins/demo-hook/README.md",
	} {
		if !strings.Contains(out, marker) {
			t.Fatalf("骨架缺文件段 %q:\n%s", marker, out)
		}
	}

	// plugin.yaml：YAML 可解析且核心字段齐全。
	var m map[string]any
	if err := yaml.Unmarshal([]byte(fenceAfter(t, out, "plugin.yaml")), &m); err != nil {
		t.Fatalf("plugin.yaml 不是合法 YAML: %v", err)
	}
	for k, want := range map[string]any{
		"id": "demo-hook", "version": "1.0.0", "runtime": "declarative",
		"entry": "declarative.yaml", "config_schema": "config.schema.json", "mode": "outbound",
	} {
		if got := m[k]; got != want {
			t.Fatalf("plugin.yaml %s = %v，期望 %v", k, got, want)
		}
	}
	perms, _ := m["permissions"].(map[string]any)
	if perms["http"] != true {
		t.Fatalf("plugin.yaml permissions.http 应为 true: %v", perms)
	}
	if _, ok := m["limits"].(map[string]any); !ok {
		t.Fatalf("plugin.yaml 缺 limits: %v", m)
	}

	// declarative.yaml：webhook 示例模板 + 判定。
	dec := fenceAfter(t, out, "declarative.yaml")
	for _, term := range []string{"request:", "response:", "body_template:", "success_when", "retryable_when"} {
		if !strings.Contains(dec, term) {
			t.Fatalf("declarative.yaml 缺 %q:\n%s", term, dec)
		}
	}

	// config.schema.json：合法 JSON；3 个示例字段，含 x-secret。
	schema := parseSchemaBlock(t, out)
	props := schema["properties"].(map[string]any)
	for _, f := range []string{"endpoint", "api_secret", "msg_type"} {
		if _, ok := props[f]; !ok {
			t.Fatalf("config.schema.json 缺字段 %s: %v", f, props)
		}
	}
	if secret, _ := props["api_secret"].(map[string]any); secret["x-secret"] != true {
		t.Fatalf("api_secret 应标 x-secret: %v", props["api_secret"])
	}
	if !strings.Contains(fenceAfter(t, out, "README.md"), "配置字段") {
		t.Fatal("README.md 应含配置字段表骨架")
	}
	if n := len(h.api.recorded()); n != 0 {
		t.Fatalf("plugin_scaffold 应零 REST 调用，实际 %d", n)
	}
}

// TestPluginScaffoldScriptJS ⑤script-js 形态：plugin.yaml 入口为 send.js，
// send.js 骨架含 send 契约与返回值三态示例。
func TestPluginScaffoldScriptJS(t *testing.T) {
	h := newHarness(t, stubOK)
	res := h.call("plugin_scaffold", `{"id":"demo-js","name":"脚本渠道","runtime":"script-js"}`)
	mustNoError(t, res)
	out := text(t, res)

	if !strings.Contains(out, "plugins/demo-js/send.js") {
		t.Fatalf("script-js 骨架应生成 send.js:\n%s", out)
	}
	var m map[string]any
	if err := yaml.Unmarshal([]byte(fenceAfter(t, out, "plugin.yaml")), &m); err != nil {
		t.Fatalf("plugin.yaml 不是合法 YAML: %v", err)
	}
	if m["runtime"] != "script-js" || m["entry"] != "send.js" {
		t.Fatalf("plugin.yaml runtime/entry = %v/%v，期望 script-js/send.js", m["runtime"], m["entry"])
	}

	js := fenceAfter(t, out, "send.js")
	for _, term := range []string{
		"function send(msg, config, host)",
		"ok: true",         // 三态① 成功
		"retryable: true",  // 三态② 可重试失败
		"retryable: false", // 三态③ 不可重试失败
		"external_id",
	} {
		if !strings.Contains(js, term) {
			t.Fatalf("send.js 缺 %q:\n%s", term, js)
		}
	}
}

// TestPluginScaffoldWebhookMode ⑥webhook_mode=true：schema 为 webhook 类（endpoint/method），
// 不含示例字段 api_secret；缺省形态则相反（在 ④ 中断言）。
func TestPluginScaffoldWebhookMode(t *testing.T) {
	h := newHarness(t, stubOK)
	res := h.call("plugin_scaffold", `{"id":"demo-hook","name":"Webhook 渠道","runtime":"declarative","webhook_mode":true}`)
	mustNoError(t, res)
	out := text(t, res)

	schema := parseSchemaBlock(t, out)
	props := schema["properties"].(map[string]any)
	if _, ok := props["endpoint"]; !ok {
		t.Fatalf("webhook 形态 schema 缺 endpoint: %v", props)
	}
	method, _ := props["method"].(map[string]any)
	if method == nil {
		t.Fatalf("webhook 形态 schema 缺 method: %v", props)
	}
	if _, ok := method["enum"]; !ok {
		t.Fatalf("method 应有 enum 下拉: %v", method)
	}
	if _, ok := props["api_secret"]; ok {
		t.Fatalf("webhook 形态不应含 api_secret: %v", props)
	}
}

// TestPluginScaffoldIDValidation ⑦id 校验与入参校验：大写 id 拒绝（与管理面一致）。
func TestPluginScaffoldIDValidation(t *testing.T) {
	tests := []struct {
		name    string
		args    string
		wantErr string
	}{
		{
			name:    "大写 id 拒绝",
			args:    `{"id":"My-Plugin","name":"演示","runtime":"declarative"}`,
			wantErr: "id 必须匹配 ^[a-z][a-z0-9-]{1,63}$（与管理面一致）",
		},
		{
			name:    "纯大写 id 拒绝",
			args:    `{"id":"DEMO","name":"演示","runtime":"declarative"}`,
			wantErr: "id 必须匹配 ^[a-z][a-z0-9-]{1,63}$（与管理面一致）",
		},
		{
			name:    "id 缺失",
			args:    `{"name":"演示","runtime":"declarative"}`,
			wantErr: "id 必填",
		},
		{
			name:    "name 缺失",
			args:    `{"id":"demo","name":"","runtime":"declarative"}`,
			wantErr: "name 必填（插件显示名，建议中文）",
		},
		{
			name:    "runtime 非法",
			args:    `{"id":"demo","name":"演示","runtime":"lua"}`,
			wantErr: "runtime 必须是 declarative 或 script-js",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, stubOK)
			res := h.call("plugin_scaffold", tt.args)
			mustError(t, res, tt.wantErr)
			if n := len(h.api.recorded()); n != 0 {
				t.Fatalf("校验失败不应发 REST 请求，实际 %d", n)
			}
		})
	}
}

// —— 断言辅助 ——

// fenceAfter 取以 marker 结尾的 "## " 标题之后第一个代码块（不含围栏）的内容。
// 只认标题行：避免命中文件内容里的同名文本（如 plugin.yaml 里的 entry: declarative.yaml）。
func fenceAfter(t *testing.T, out, marker string) string {
	t.Helper()
	rest := out
	for {
		i := strings.Index(rest, marker)
		if i < 0 {
			t.Fatalf("结果缺少 %q 段:\n%s", marker, out)
		}
		lineStart := strings.LastIndex(rest[:i], "\n") + 1
		lineEnd := i + len(marker)
		if strings.HasPrefix(rest[lineStart:], "## ") && (lineEnd == len(rest) || rest[lineEnd] == '\n') {
			return firstFence(t, rest[lineEnd:], marker)
		}
		rest = rest[i+len(marker):]
	}
}

// firstFence 取文本里第一个代码块（不含围栏）的内容。
func firstFence(t *testing.T, s, marker string) string {
	t.Helper()
	start := strings.Index(s, "```")
	if start < 0 {
		t.Fatalf("%q 标题后没有代码块", marker)
	}
	s = s[start+3:]
	if nl := strings.Index(s, "\n"); nl >= 0 {
		s = s[nl+1:] // 跳过语言标记行
	}
	end := strings.Index(s, "\n```")
	if end < 0 {
		t.Fatalf("%q 的代码块未闭合", marker)
	}
	return s[:end]
}

// parseSchemaBlock 解析 config.schema.json 代码块并断言是合法 JSON 对象。
func parseSchemaBlock(t *testing.T, out string) map[string]any {
	t.Helper()
	raw := fenceAfter(t, out, "config.schema.json")
	var schema map[string]any
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		t.Fatalf("config.schema.json 不是合法 JSON: %v\n%s", err, raw)
	}
	return schema
}
