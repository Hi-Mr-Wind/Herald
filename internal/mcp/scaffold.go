package mcp

// 插件骨架生成：plugin_scaffold 工具。
// 按 id/name/runtime 生成完整插件文件集（plugin.yaml + declarative.yaml 或 send.js
// + config.schema.json + README.md），内容与 docs/plugin-development.md 规范一致，
// 照抄即通过校验与加载。只生成文本、不写文件、不安装。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// runtime 取值（plugin_scaffold 入参 runtime 的合法值）。
const (
	runtimeDeclarative = "declarative"
	runtimeScriptJS    = "script-js"
)

// pluginScaffoldArgs 是 plugin_scaffold 的入参。
type pluginScaffoldArgs struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Runtime     string `json:"runtime"`
	Description string `json:"description,omitempty"`
	WebhookMode bool   `json:"webhook_mode,omitempty"`
}

// toolPluginScaffold 生成插件骨架（纯 markdown 明文，零 REST 调用）。
func toolPluginScaffold(_ context.Context, _ *Client, args json.RawMessage) (any, error) {
	var a pluginScaffoldArgs
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if err := checkID(a.ID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Name) == "" {
		return nil, errors.New("name 必填（插件显示名，建议中文）")
	}
	if a.Runtime != runtimeDeclarative && a.Runtime != runtimeScriptJS {
		return nil, fmt.Errorf("runtime 必须是 %s 或 %s", runtimeDeclarative, runtimeScriptJS)
	}
	desc := strings.TrimSpace(a.Description)
	if desc == "" {
		desc = a.Name + "推送插件：自定义通知方式（plugin_scaffold 生成的骨架，请补充实际协议说明）。"
	}
	return buildScaffold(a.ID, a.Name, a.Runtime, desc, a.WebhookMode), nil
}

// buildScaffold 组装完整插件文件集（markdown 代码块包裹的多文件文本）。
func buildScaffold(id, name, runtime, desc string, webhookMode bool) string {
	entry := "declarative.yaml"
	entryLang := "yaml"
	if runtime == runtimeScriptJS {
		entry = "send.js"
		entryLang = "js"
	}
	dir := "plugins/" + id + "/"

	var b strings.Builder
	fmt.Fprintf(&b, "# 插件骨架：%s（%s）\n\n", id, name)
	fmt.Fprintf(&b, "以下 %d 个文件可直接落盘到 `%s`（目录名必须与 id 一致），重启服务即完成本地装载；"+
		"打包发布见 plugin_dev_guide topic=publish。\n\n", 4, dir)

	writeFenced(&b, dir+"plugin.yaml", "yaml", scaffoldPluginYAML(id, name, runtime, desc))
	writeFenced(&b, dir+entry, entryLang, scaffoldEntry(runtime, id))
	writeFenced(&b, dir+"config.schema.json", "json", scaffoldConfigSchema(name, webhookMode))
	writeFenced(&b, dir+"README.md", "markdown", scaffoldREADME(id, name, desc, runtime, entry, webhookMode))

	b.WriteString("## 下一步\n\n")
	b.WriteString("1. 按目标协议改写入口文件（对照 plugin_dev_guide topic=declarative / script-js，" +
		"宿主能力函数见 topic=host-functions）；\n")
	fmt.Fprintf(&b, "2. 落盘后在管理台「渠道 → 新建（选 %s）→ 保存并试发」验证（channel_test），"+
		"失败对照 plugin_dev_guide topic=debug 的常见错误表；\n", id)
	b.WriteString("3. 需要安装到其他实例：打包 .heraldplugin 用管理台上传，或提交 Git 仓库后用 plugin_install。\n")
	return b.String()
}

// writeFenced 输出一个 markdown 代码块（## 标题 + 语言围栏代码块）。
func writeFenced(b *strings.Builder, path, lang, content string) {
	fmt.Fprintf(b, "## %s\n\n```%s\n", path, lang)
	b.WriteString(content)
	if !strings.HasSuffix(content, "\n") {
		b.WriteString("\n")
	}
	b.WriteString("```\n\n")
}

// scaffoldPluginYAML 生成 plugin.yaml（按 runtime 填 entry/permissions/limits，version 1.0.0）。
func scaffoldPluginYAML(id, name, runtime, desc string) string {
	entry := "declarative.yaml"
	if runtime == runtimeScriptJS {
		entry = "send.js"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "id: %s\n", id)
	fmt.Fprintf(&b, "name: %s\n", yamlQuote(name))
	fmt.Fprintf(&b, "version: 1.0.0\n")
	fmt.Fprintf(&b, "author: your-name\n")
	fmt.Fprintf(&b, "description: %s\n", yamlQuote(desc))
	fmt.Fprintf(&b, "runtime: %s\n", runtime)
	fmt.Fprintf(&b, "entry: %s\n", entry)
	fmt.Fprintf(&b, "config_schema: config.schema.json\n")
	fmt.Fprintf(&b, "mode: outbound\n")
	fmt.Fprintf(&b, "capabilities: [text]\n")
	fmt.Fprintf(&b, "permissions:\n")
	fmt.Fprintf(&b, "  http: true            # 需要出站 HTTP（碰网络的唯一出口）\n")
	fmt.Fprintf(&b, "  crypto: []            # 需要签名时填 [hmac-sha256]，并按需加 render / smtp\n")
	fmt.Fprintf(&b, "  hosts: []             # 出站域名白名单；空 = 不限域名（部署级 SSRF 策略兜底）\n")
	fmt.Fprintf(&b, "limits:\n")
	fmt.Fprintf(&b, "  timeout_ms: 5000      # 单次发送超时\n")
	fmt.Fprintf(&b, "  max_steps: 0\n")
	fmt.Fprintf(&b, "  max_depth: 0\n")
	return b.String()
}

// scaffoldEntry 生成入口文件：declarative.yaml（webhook 示例模板 + 判定）
// 或 send.js（带注释骨架，含返回值三态示例）。
func scaffoldEntry(runtime, id string) string {
	if runtime == runtimeScriptJS {
		return fmt.Sprintf(scaffoldSendJS, id)
	}
	return scaffoldDeclarativeYAML
}

// scaffoldDeclarativeYAML 是 declarative 入口骨架（webhook 示例模板 + 判定）。
// 只引用 endpoint（两形态 schema 都有）与 default 兜底的 method，落盘即编译通过。
const scaffoldDeclarativeYAML = `# declarative.yaml —— 请求怎么构造、响应怎么判定（docs/plugin-development.md §2.3）。
# 模板是 Go text/template：数据上下文 .msg（消息）与 .config（渠道配置），
# 函数 json（值→JSON 文本、安全嵌入）/ default v 兜底 / lower / upper / trim。
# 判定表达式用 expr-lang：status（响应码）/ text（响应体）/ json（解析后 JSON，非 JSON 为 nil）。
# ⚠️ 空值判断是 json != nil（不是 null！）。
request:
  method: '{{ default .config.method "POST" }}'
  url: "{{ .config.endpoint }}"
  headers:
    Content-Type: application/json
  body_template: |
    {"id": {{ json .msg.id }}, "target": {{ json .msg.target }}, "payload": {{ json .msg.payload }}, "variables": {{ json .msg.variables }}}
response:
  success_when: "status >= 200 && status < 300"
  retryable_when: "status >= 500 || status == 429"
  # external_id: "{{ .response.json.request_id }}"   # 可选：取对端业务 ID（对账用）
`

// scaffoldSendJS 是 script-js 入口骨架（含返回值三态示例），%s = 插件 id。
const scaffoldSendJS = `// send.js —— %s 插件入口（script-js）：plugin_scaffold 生成的骨架。
//
// 契约：全局函数 send(msg, config, host)，同步语义；宿主负责并发/超时/重试，
// 脚本内不写重试循环、不创建 goroutine/定时器。
//   msg    = { target, targets: [{kind,id}], payload, variables, priority, format, metadata, attachments }
//   config = 渠道配置（config.schema.json 的实例）
//   host   = 宿主能力函数（按 plugin.yaml permissions 注入，未声明的不存在）
//
// 返回值三态（retryable 只回答「这次失败值不值得重试」）：
//   成功       → { ok: true,  external_id: "req_123" }                    // 对端业务 ID，对账用
//   可重试失败 → { ok: false, retryable: true,  error: "HTTP 502" }      // 5xx / 429 / 超频
//   不可重试   → { ok: false, retryable: false, error: "鉴权失败" }      // 参数错 / 鉴权错
// JS 抛异常 = 适配器 bug（按不可重试处理）；脚本超时由宿主中断并按可重试处理。
function send(msg, config, host) {
    var url = config.endpoint;                            // 推送地址（config.schema.json required）
    var method = (config.method || "POST").toUpperCase(); // HTTP 方法，缺省 POST
    var opts = {
        json: {
            target: msg.target,
            payload: msg.payload,
            variables: msg.variables
        },
        timeoutMs: 5000
    };
    // 鉴权示例：config.api_secret（x-secret 字段，日志脱敏）作 Bearer 令牌，按对端协议改写。
    if (config.api_secret) {
        opts.headers = { Authorization: "Bearer " + config.api_secret };
    }
    var resp = host.http.request(method, url, opts);

    // ① 对端业务成功（按你的协议判定；这里用 2xx + 无错误码）。
    if (resp.status >= 200 && resp.status < 300 && (!resp.json || !resp.json.errcode)) {
        return { ok: true, external_id: (resp.json && resp.json.request_id) || "" };
    }
    // ② 可重试失败：5xx / 429（超频）——重试次数与退避由引擎决定。
    if (resp.status >= 500 || resp.status === 429) {
        return { ok: false, retryable: true, error: "HTTP " + resp.status };
    }
    // ③ 不可重试失败：参数错 / 鉴权错等。
    return {
        ok: false,
        retryable: false,
        error: "HTTP " + resp.status + " " + (resp.json ? host.json.encode(resp.json) : resp.text)
    };
}
`

// scaffoldConfigSchema 生成 config.schema.json：
// webhook_mode=true = webhook 类（endpoint/method）；否则 3 个示例字段（含 x-secret）。
// title 用 json.Marshal 做转义，保证产物是合法 JSON。
func scaffoldConfigSchema(name string, webhookMode bool) string {
	nameJSON, _ := json.Marshal(name)
	if webhookMode {
		return fmt.Sprintf(scaffoldSchemaWebhook, nameJSON)
	}
	return fmt.Sprintf(scaffoldSchemaGeneric, nameJSON)
}

const scaffoldSchemaWebhook = `{
  "title": %s,
  "description": "Webhook 类渠道配置：指定推送端点与 HTTP 方法。",
  "type": "object",
  "required": ["endpoint"],
  "properties": {
    "endpoint": {
      "type": "string",
      "title": "推送地址",
      "description": "接收消息的 HTTP(S) 端点，例如 https://example.com/hook。"
    },
    "method": {
      "type": "string",
      "title": "HTTP 方法",
      "description": "缺省 POST，可选 GET/POST/PUT/PATCH/DELETE。",
      "enum": ["GET", "POST", "PUT", "PATCH", "DELETE"],
      "default": "POST"
    }
  }
}`

const scaffoldSchemaGeneric = `{
  "title": %s,
  "description": "示例渠道配置：字段约定见 plugin_dev_guide topic=config-schema。",
  "type": "object",
  "required": ["endpoint"],
  "properties": {
    "endpoint": {
      "type": "string",
      "title": "推送地址",
      "description": "接收消息的 HTTP(S) 端点，例如 https://example.com/hook。"
    },
    "api_secret": {
      "type": "string",
      "title": "API 密钥",
      "description": "对端签发的密钥；x-secret = 加密存储、界面掩码、日志脱敏。",
      "x-secret": true
    },
    "msg_type": {
      "type": "string",
      "title": "消息类型",
      "description": "对端支持的消息形态。",
      "enum": ["text", "markdown"],
      "default": "text"
    }
  }
}`

// scaffoldREADME 生成 README.md（字段表骨架），字段与 schema 形态一致。
func scaffoldREADME(id, name, desc, runtime, entry string, webhookMode bool) string {
	fieldRows := "| endpoint | string | 是 | 推送地址，如 https://example.com/hook |\n"
	if webhookMode {
		fieldRows += "| method | string | 否 | HTTP 方法：GET/POST/PUT/PATCH/DELETE，缺省 POST |\n"
	} else {
		fieldRows += "| api_secret | string（x-secret） | 否 | 对端签发的密钥，加密存储、日志脱敏 |\n"
		fieldRows += "| msg_type | string | 否 | 消息类型：text / markdown，缺省 text |\n"
	}
	return fmt.Sprintf(scaffoldReadmeTpl, name, id, desc, entry, runtime, fieldRows)
}

const scaffoldReadmeTpl = `# %s（%s）

%s

- 模式：outbound；能力：text
- 入口：%s（runtime: %s）
- 权限：http；hosts 留空 = 不限出站域名（部署级 SSRF 策略兜底）

## 配置字段

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
%s
## 使用注意

- 频控 / 签名 / 配额限制按对端协议补充（示例：单机器人 20 条/分钟）。
- 调试走「渠道 → 保存并试发」：返回脱敏后的请求/响应报告，常见错误见
  plugin_dev_guide topic=debug。
- 打包发布前对照 plugin_dev_guide topic=publish 的检查清单。
`

// yamlQuote 给 YAML 标量加双引号并转义（name / description 可含任意字符）。
func yamlQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return `"` + s + `"`
}
