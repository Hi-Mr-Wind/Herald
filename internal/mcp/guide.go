package mcp

// 插件开发引导：plugin_dev_guide 工具的内嵌教程文本与执行体。
// 运行时不读文件（stdio 版是独立二进制），教程以 Go 字符串常量内嵌；
// 内容对照 docs/plugin-development.md 改写为速查版，含可复制代码片段。

import (
	"context"
	"encoding/json"
	"fmt"
)

// 教程主题（plugin_dev_guide 入参 topic 的全部合法取值）。
const (
	topicOverview     = "overview"
	topicDeclarative  = "declarative"
	topicScriptJS     = "script-js"
	topicConfigSchema = "config-schema"
	topicHostFns      = "host-functions"
	topicDebug        = "debug"
	topicPublish      = "publish"
)

// guideScaffoldHint 是每个 topic 末尾的固定引导语。
const guideScaffoldHint = "\n\n---\n需要生成插件骨架请调用 plugin_scaffold（入参 id / name / runtime，可选 description / webhook_mode）。"

// guideText 返回指定主题的教程 markdown（topic 为空时取 overview）。
func guideText(topic string) (string, error) {
	if topic == "" {
		topic = topicOverview
	}
	body, ok := guideTopics[topic]
	if !ok {
		return "", fmt.Errorf("未知 topic %q，可选：overview / declarative / script-js / config-schema / host-functions / debug / publish", topic)
	}
	return body + guideScaffoldHint, nil
}

// guideTopics 是主题 → 教程正文（不含末尾引导语）。
var guideTopics = map[string]string{
	topicOverview:     guideOverview,
	topicDeclarative:  guideDeclarative,
	topicScriptJS:     guideScriptJS,
	topicConfigSchema: guideConfigSchema,
	topicHostFns:      guideHostFns,
	topicDebug:        guideDebug,
	topicPublish:      guidePublish,
}

// toolPluginDevGuide 返回插件开发教程（纯 markdown 明文，零 REST 调用）。
func toolPluginDevGuide(_ context.Context, _ *Client, args json.RawMessage) (any, error) {
	var a struct {
		Topic string `json:"topic,omitempty"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	return guideText(a.Topic)
}

// —— 教程正文（对照 docs/plugin-development.md 改写的速查版）——

const guideOverview = `# 插件开发速查 · overview（插件是什么、选哪条路、目录结构）

插件 = **一种新的通知方式（Provider）**：只负责「怎么发」——构造请求、签名、解析响应。
**插件不做的事**（由内核引擎统一执行）：路由选择、重试次数与退避、聚合去重、限流熔断、死信。
发送失败时你只需回答「这次失败值不值得重试」（retryable），重试由引擎决定。
一个插件安装后成为一个 Provider 类型（用户命名，如 oppo-push），用户基于它建 N 个**渠道**
（不同配置/凭证/目标），路由通过渠道引用渠道。

## 三条实现路径

| 路径 | 适用 | 例子 |
|---|---|---|
| declarative（零代码） | 一个 HTTP 请求就能发出去的协议 | webhook 类、钉钉/飞书/企微机器人 |
| script-js（脚本） | 需要签名、多步请求、复杂响应解析 | 厂商推送、带 HMAC 的短信网关、QQ 机器人 |
| builtin | 不使用（官方插件也不走特权通道） | — |

**先试 declarative，不够用再升级 script-js**——两者共用 plugin.yaml 与 config.schema.json，
升级只换入口文件（declarative.yaml → send.js），渠道/路由引用完全不动。

## 目录结构

` + "```text" + `
plugins/<id>/
├── plugin.yaml            # 清单（必填）
├── declarative.yaml       # declarative 入口（必填；script-js 换成 send.js）
├── config.schema.json     # 渠道配置表单定义（必填）
└── README.md              # 说明（强烈建议）
` + "```" + `

开发期把目录放到 plugins/<id>/ 重启服务即加载；发布时打包成 .heraldplugin
（zip，文件在包根或单个顶层目录内）。目录名必须与 plugin.yaml 的 id 一致。

深入：plugin_dev_guide topic=declarative / script-js / config-schema / host-functions / debug / publish。`

const guideDeclarative = `# 插件开发速查 · declarative（零代码路径，15 分钟上手）

三件套：**plugin.yaml**（清单）+ **declarative.yaml**（请求怎么构造）+ **config.schema.json**（渠道配置表单）。
以钉钉群机器人为例（官方 plugins/dingtalk-robot 即此实现）：

` + "```yaml" + `
# plugin.yaml
id: dingtalk-robot
name: 钉钉群机器人
version: 1.0.0
runtime: declarative
entry: declarative.yaml
mode: outbound
capabilities: [text]
permissions:
  http: true
  hosts: []
limits:
  timeout_ms: 5000
` + "```" + `

` + "```yaml" + `
# declarative.yaml
request:
  method: POST
  url: "{{ .config.webhook }}"
  headers:
    Content-Type: application/json
  body_template: |
    {"msgtype":"text","text":{"content": {{ json (default .msg.payload.content (default .msg.payload.title "通知")) }}}}
response:
  success_when: "status == 200 && json != nil && json.errcode == 0"
  retryable_when: "status >= 500 || status == 429"
` + "```" + `

- **模板**是 Go text/template：数据上下文 .msg（消息）与 .config（渠道配置）；
  函数 json（值→JSON 文本、安全嵌入 body）、default v 兜底、lower / upper / trim。
  引用可能不存在的配置字段务必用 default 兜底（missingkey=zero，缺失键按 nil 渲染）。
- **判定表达式**用 expr-lang：环境是 status（响应码）/ text（响应体）/ json（解析后的 JSON，非 JSON 为 nil）。
  ⚠️ **空值字面量是 nil，不是 null！** 写 ` + "`json != nil`" + `，写 null 会报「表达式编译失败」。
- success_when 为假 → 发送失败；retryable_when 决定「值不值得重试」（可省略，缺省不重试）；
  可选 ` + "`external_id: \"{{ .response.json.request_id }}\"`" + ` 取对端业务 ID（对账用）。`

const guideScriptJS = `# 插件开发速查 · script-js（脚本路径）

plugin.yaml 改 ` + "`runtime: script-js`" + `、` + "`entry: send.js`" + `，并在 permissions 声明所需能力。
契约：全局函数 **send(msg, config, host)**，同步语义；宿主负责并发/超时/重试，
脚本内不写重试循环、不创建 goroutine/定时器。

- msg = { target, targets: [{kind,id}], payload, variables, priority, format, metadata, attachments }
- config = 渠道配置（config.schema.json 的实例）
- host = 宿主能力函数（按 permissions 注入，未声明的不存在，见 topic=host-functions）

返回值语义（三态，retryable **只回答「这次失败值不值得重试」**）：
- 成功：` + "`{ ok: true, external_id: \"req_123\" }`" + `（external_id 为对端业务 ID）
- 可重试失败：` + "`{ ok: false, retryable: true, error: \"HTTP 502\" }`" + `（5xx / 429 / 超频 → true）
- 不可重试失败：` + "`{ ok: false, retryable: false, error: \"鉴权失败\" }`" + `（参数错 / 鉴权错 → false）

JS 抛异常 = 适配器 bug（按不可重试处理）；脚本超时会被宿主中断并按可重试处理。

完整签名示例（带 HMAC 的短信网关，官方 plugins/sms-generic 精简版）：

` + "```js" + `
function send(msg, cfg, host) {
    var timestamp = host.time.now();
    var phone = msg.target;
    var content = msg.payload.content || msg.payload.title || "通知";
    var sign = host.crypto.hmac_sha256(cfg.app_secret, cfg.app_key + timestamp + phone + content);
    var resp = host.http.post(cfg.endpoint, {
        json: { app_key: cfg.app_key, timestamp: timestamp, phone: phone, content: content, sign: sign }
    });
    if (resp.status >= 500 || resp.status === 429) return { ok: false, retryable: true, error: "HTTP " + resp.status };
    if (resp.json && resp.json.code === 0) return { ok: true, external_id: resp.json.biz_id || "" };
    return { ok: false, retryable: false, error: "HTTP " + resp.status + " " + host.json.encode(resp.json || resp.text) };
}
` + "```" + `

多步请求（换 token 再发送）见官方 plugins/qq-bot/send.js；SMTP 多收件人见 plugins/email/send.js。`

const guideConfigSchema = `# 插件开发速查 · config-schema（渠道配置表单）

管理台「新建渠道」表单**由 config.schema.json 自动生成**——写好它，用户就得到中文友好表单，
社区插件零定制 UI。字段约定（JSON Schema + 扩展键）：

| 约定 | 作用 |
|---|---|
| title | 表单标签（建议中文） |
| description | 字段下方灰色说明 |
| default | 预填默认值 |
| enum | 下拉选项 |
| x-secret: true | 密码框：加密存储、界面掩码、日志脱敏（凭证一律标它） |
| x-ui: textarea / code | 大输入框 / 代码框 |
| object / array 类型 | 渲染成「高级 JSON」框 |
| required | 必填字段列表（校验失败不允许保存） |

` + "```json" + `
{
  "type": "object",
  "required": ["webhook"],
  "properties": {
    "webhook":  { "type": "string", "title": "机器人 Webhook 地址",
                  "description": "群设置 → 自定义机器人 → 复制 Webhook 地址" },
    "secret":   { "type": "string", "title": "加签密钥", "x-secret": true,
                  "description": "安全设置选“加签”时填写" },
    "msg_type": { "type": "string", "title": "消息类型", "enum": ["text"],
                  "default": "text", "description": "目前仅支持纯文本" }
  }
}
` + "```" + `

要点：每个字段写中文 title / description；敏感字段必标 x-secret（口令永不入日志）；
required 只列真必填；enum + default 用于枚举字段。declarative 模板与 script-js 的 config
都按此字段名取值，字段改名要同步入口文件。`

const guideHostFns = `# 插件开发速查 · host-functions（宿主能力函数）

host 按 plugin.yaml 的 permissions 注入：**未声明的函数不存在**（访问得 undefined，调用即报错）。
host.json / host.log / host.time / host.url_encode 始终注入。

| 函数 | 权限 | 说明 |
|---|---|---|
| host.http.get / post / put / del / request(method, url, opts) | http | 碰网络的唯一出口。opts 支持 headers / json / body / timeoutMs；返回 {status, text, json, headers} |
| host.crypto.hmac_sha256(key, s) | crypto | HMAC-SHA256，返回 hex 小写 |
| host.crypto.hmac_sha256_base64(key, s) | crypto | HMAC-SHA256 的 Base64（钉钉/飞书加签用） |
| host.crypto.hmac_sha1(key, s) / hmac_sha1_base64(key, s) | crypto | HMAC-SHA1 的 hex / Base64（阿里云、七牛） |
| host.crypto.sha256 / sha256_base64 / sha1 / base64_encode / base64_decode | crypto | 摘要（hex 或原始摘要 Base64）与编解码 |
| host.crypto.hmac(alg, key, s, opts) | crypto | 通用 HMAC：alg=sha1/sha256；opts.key_encoding=utf8/hex/base64；opts.output_encoding=hex/base64/base64url（TC3 链式签名） |
| host.render(tpl, data) | render | 模板渲染（函数同 declarative：json / default / lower / upper / trim） |
| host.smtp.send({server:{host,port,username,password,tls}, from, to, subject, text, html}) | smtp | 发邮件，tls 取 auto / none / starttls / tls |
| host.json.encode / decode | — | 始终注入，JSON 编解码 |
| host.log(level, msg) | — | 始终注入，输出自动脱敏 + 截断 |
| host.time.now() / host.url_encode(s) | — | 始终注入，毫秒时间戳 / URL 编码 |

沙箱：超时中断、调用深度与输入大小限制；permissions.hosts 白名单限制出站域名
（精确匹配或 ` + "`*.example.com`" + ` 后缀，含重定向复验），空 = 不限域名（部署级 SSRF 策略兜底）。

钉钉加签一行示例：` + "`sign = host.crypto.hmac_sha256_base64(secret, ts + \"\\n\" + secret)`" + `，
再用 host.url_encode 拼进 URL 的 timestamp / sign 参数。`

const guideDebug = `# 插件开发速查 · debug（调试闭环）

1. **本地装载**：开发目录直接放 plugins/<id>/，重启服务即加载（启动日志列出插件）；
2. **渠道试发**：管理台「渠道 → 新建（选你的插件）→ 保存并试发」，或
   ` + "`POST /v1/admin/channels/{id}/test`" + ` —— 返回**脱敏后的请求/响应报告**（配错字段一眼可见）；
3. **系统日志**页看服务端错误；` + "`GET /v1/messages/{id}`" + ` 看每次尝试的错误；
4. 打包安装：目录打 zip → 管理台「插件 → 上传安装」（` + "`POST /v1/admin/plugins`" + `），热生效。

常见错误速查：

| 现象 | 原因 |
|---|---|
| 安装报「模板渲染失败」 | declarative 模板引用了不存在的配置字段（用 default 兜底） |
| 安装报「表达式编译失败」 | success_when 用了 null（应为 nil）或语法错 |
| 试发报「白名单」 | hosts 限制了出站域名 |
| 试发超时 | limits.timeout_ms 太小或对端慢 |
| 成功但消息显示失败 | success_when 没覆盖对端成功响应的形状（对照试发报告里的响应） |
| 脚本 host.http undefined | permissions 未声明 http |

调试原则：先用试发报告核对**实际发出的请求**与**对端响应**，再改模板/表达式；
失败路径也要验证一次（retryable 判定是否符合预期）。`

const guidePublish = `# 插件开发速查 · publish（打包与发布）

打包规则：
- .heraldplugin = **zip**；文件在包根或**单个顶层目录**内；
- 单文件 ≤4MB、文件总数 ≤200、解压总量 ≤8MB；
- zip-slip（../ 、绝对路径、符号链接）会被拒绝；
- id 规则 ` + "`^[a-z][a-z0-9-]{1,63}$`" + `；同 id 升级必须**严格更高版本**（同版本拒绝）；
- 被渠道引用的插件不能卸载（先迁移渠道）；禁用即时生效且重启后保持；
- 敏感配置一律 x-secret，口令永不入日志。

安装途径：管理台「插件 → 上传安装」（二进制包）；或 Git 市场源 plugin_install（只用可信仓库）；
开发期 plugins/<id>/ 目录装载只用于调试，发布走打包安装。

发布前检查清单：
- [ ] plugin.yaml：id / name（中文）/ version / description 齐全
- [ ] config.schema.json：每个字段有中文 title / description；密钥字段标了 x-secret；required 准确
- [ ] success_when / retryable_when 覆盖对端的成功与典型失败形状（对照真实响应）
- [ ] permissions 只声明真正需要的能力；hosts 尽量收窄
- [ ] limits.timeout_ms 合理（HTTP 一般 3-10s）
- [ ] README.md：配置字段表 + 一个使用注意（频控 / 签名 / 配额）
- [ ] 用「渠道试发」验证过成功与失败两条路径`
