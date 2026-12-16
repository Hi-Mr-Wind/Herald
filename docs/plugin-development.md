# 协议插件开发指南

> **本文读者**：想给 Herald 增加一种新通知方式的人（自定义协议、厂商推送、社区渠道）；
> 读完能独立写出、调试并打包发布一个 declarative 或 script-js 插件。
> 规范细节见 [specs/plugin-spec.md](specs/plugin-spec.md)；本篇是**上手教程 + 参考手册**。
> 官方插件源码（`plugins/` 目录）是十份活教材，建议对照阅读。

## 0. 插件是什么、不是什么

插件 = **一种新的通知方式（Provider）**：只负责"怎么发"——构造请求、签名、解析响应。

**插件不做的事**（由内核引擎统一执行，ADR-0001）：
路由选择、重试次数与退避、聚合去重、限流熔断、死信。发送失败时你只需回答
"这次失败值不值得重试"（`retryable`），重试由引擎决定。

一个插件安装后成为一个 **Provider 类型**（用户命名，如 `oppo-push`），用户再基于它
建 N 个**渠道**（不同配置/凭证/目标），路由通过渠道引用它。

## 1. 选哪条实现路径

| 路径 | 适用 | 例子 |
|---|---|---|
| **declarative（零代码）** | 一个 HTTP 请求就能发出去的协议 | webhook 类、钉钉/飞书/企微机器人 |
| **script-js（脚本）** | 需要签名、多步请求、复杂响应解析 | 厂商推送、带 HMAC 的短信网关、QQ 机器人 |
| ~~builtin~~ | 不使用（官方插件也不走特权通道） | — |

**先试 declarative，不够用再升级 script-js**——两者共用 `plugin.yaml` 与
`config.schema.json`，升级只换入口文件，渠道/路由引用完全不动。

## 2. 从零写一个 declarative 插件（15 分钟）

以钉钉群机器人为例（官方 `plugins/dingtalk-robot/` 即此实现）。

### 2.1 目录结构

```
plugins/dingtalk-robot/
├── plugin.yaml            # 清单（必填）
├── declarative.yaml       # declarative 入口（必填）
├── config.schema.json     # 渠道配置表单定义（必填）
└── README.md              # 说明（强烈建议）
```

发布时打包成 `.heraldplugin`（zip，上述文件在包根或单个顶层目录内）。

### 2.2 plugin.yaml（清单）

```yaml
id: dingtalk-robot          # 唯一标识；安装时用户可改名
name: 钉钉群机器人            # 中文名（插件列表显示）
version: 1.0.0              # 语义化版本；升级必须严格更高
author: Herald
description: 钉钉群自定义机器人推送：向钉钉群机器人 Webhook 发送文本消息。
runtime: declarative        # declarative | script-js
entry: declarative.yaml     # 入口文件
mode: outbound              # outbound=主动外调 | hosted=平台是服务端（WS/SSE）
capabilities: [text]        # 渠道富能力声明
permissions:
  http: true                # 需要出站 HTTP
  # crypto: [hmac-sha256]   # 需要签名函数时声明
  # smtp: true              # 需要发邮件时声明
  hosts: []                 # 出站域名白名单；空=不限域名（部署级 SSRF 策略兜底）
limits:
  timeout_ms: 5000          # 单次发送超时
```

### 2.3 declarative.yaml（请求怎么构造）

```yaml
request:
  method: POST                        # 模板：支持 {{ .config.* }}
  url: "{{ .config.webhook }}"        # 从渠道配置取地址
  headers:
    Content-Type: application/json
  body_template: |
    {"msgtype":"text","text":{"content": {{ json (default .msg.payload.content (default .msg.payload.title "通知")) }}}}
response:
  success_when: "status == 200 && json != nil && json.errcode == 0"
  retryable_when: "status >= 500 || status == 429"
  # external_id: "{{ .response.json.request_id }}"   # 可选：对端返回的业务 ID
```

要点：
- **模板**是 Go text/template，数据上下文：`.msg`（消息）与 `.config`（渠道配置）；
  可用函数：`json`（值→JSON 文本，安全嵌入）、`default v 兜底`、`lower/upper/trim`。
- **表达式**用 expr-lang：空值判断是 `json != nil`（不是 null）。环境：`status`（响应码）、
  `text`（响应体）、`json`（解析后的 JSON，非 JSON 为 nil）。
- `success_when` 为假 → 失败；`retryable_when` 决定"值不值得重试"（可省略，缺省不重试）。

### 2.4 config.schema.json（渠道配置表单）

**管理台的"新建渠道"表单由此文件自动生成**——写好它，用户就得到中文友好表单：

```json
{
  "type": "object",
  "required": ["webhook"],
  "properties": {
    "webhook":  { "type": "string", "title": "机器人 Webhook 地址",
                  "description": "钉钉群设置 → 自定义机器人 → 复制 Webhook 地址" },
    "secret":   { "type": "string", "title": "加签密钥", "x-secret": true,
                  "description": "机器人安全设置选“加签”时填写（暂未参与签名，留作扩展）" },
    "msg_type": { "type": "string", "title": "消息类型", "enum": ["text"],
                  "default": "text", "description": "目前仅支持纯文本" }
  }
}
```

字段约定：`title`=表单标签、`description`=灰色说明、`default`=预填、`enum`=下拉、
`x-secret: true`=密码框（加密存储、日志脱敏）、`x-ui: "textarea"|"code"`=大输入框。
object/array 类型字段会渲染成"高级 JSON"框。

**平台级可选键**（不进 schema、插件不感知，见 [api.md](api.md) 的渠道 `config`）：
`default_target`（消息没带 `targets` 时的接收方）、`rate_per_sec`/`rate_burst`（限流）、
`breaker_failures`/`breaker_cooldown_s`（熔断）。按 `msg.target` 定位接收方的插件
（邮件/短信/QQ/MQTT…）应让用户在渠道里填 `default_target`——这样"渠道 = 固定接收方"
与渠道试发都不必再传 target。

## 3. script-js 插件（脚本路径）

`plugin.yaml` 改 `runtime: script-js`、`entry: send.js`，并在 permissions 声明所需能力。

### 3.1 契约

```js
// send.js —— 全局函数 send，同步语义；宿主负责并发/超时/重试
function send(msg, config, host) {
    // msg     = { target, targets: [{kind,id}], payload, variables, priority }
    // config  = 渠道配置（config.schema.json 的实例）
    // host    = 宿主能力函数（按 permissions 注入，未声明的不存在）
    return { ok: true, external_id: "req_123" };
    // 失败：{ ok: false, retryable: true|false, error: "原因" }
}
```

返回值语义：`ok` 成败；`retryable` **只回答"这次失败值不值得重试"**（5xx/超频→true，
参数错/鉴权错→false）；`external_id` 对端业务 ID（对账用）。JS 抛异常=适配器 bug（不可重试）；
脚本超时会被宿主中断并按可重试处理。

### 3.2 host 能力函数（按 permissions 注入）

| 函数 | 权限 | 说明 |
|---|---|---|
| `host.http.get/post/put/del/request(url, opts)` | `http` | **碰网络的唯一出口**。opts 支持 headers/json/body/timeoutMs；返回 `{status, text, json, headers}` |
| `host.crypto.hmac_sha256(key, s)` / `hmac_sha256_base64` / `hmac_sha1` / `hmac_sha1_base64` / `sha256` / `sha256_base64` / `sha1` / `base64_encode/decode` | `crypto` | 签名与摘要计算，返回 hex / base64 |
| `host.crypto.hmac(alg, key, msg, opts)` | `crypto` | 通用 HMAC：`alg` 取 `sha1`/`sha256`；`opts.key_encoding` 取 `utf8`（默认）/`hex`/`base64`；`opts.output_encoding` 取 `hex`（默认）/`base64`/`base64url`。腾讯云 TC3 需把上一轮 HMAC 的原始字节（base64）作为下一轮密钥 |
| `host.render(tpl, data)` | `render` | 模板渲染（函数同 declarative） |
| `host.smtp.send({server:{host,port,username,password,tls}, from, to, subject, text, html})` | `smtp` | 发邮件，tls: auto/none/starttls/tls（auto 按端口推断） |
| `host.url_encode(s)` | — | URL 百分号编码（签名串拼接常用），始终注入 |
| `host.json.encode/decode`、`host.log(level, msg)`、`host.time.now()` | — | 始终注入（log 自动脱敏） |

沙箱：超时中断、调用深度、输入大小限制；`hosts` 白名单限制出站域名（含重定向复验）。

### 3.3 完整示例：带签名的短信网关（官方 sms-generic 精简版）

```js
function send(msg, cfg, host) {
    var timestamp = host.time.now();
    var phone = msg.target;
    var content = msg.payload.content || msg.payload.title || "通知";
    // 签名规则按你的网关文档调整
    var sign = host.crypto.hmac_sha256(cfg.app_secret, cfg.app_key + timestamp + phone + content);
    var resp = host.http.post(cfg.endpoint, {
        json: { app_key: cfg.app_key, timestamp: timestamp, phone: phone, content: content, sign: sign }
    });
    if (resp.status >= 500 || resp.status === 429) return { ok: false, retryable: true, error: "HTTP " + resp.status };
    if (resp.json && resp.json.code === 0) return { ok: true, external_id: resp.json.biz_id || "" };
    return { ok: false, retryable: false, error: "HTTP " + resp.status + " " + host.json.encode(resp.json || resp.text) };
}
```

更多范例：`plugins/qq-bot/send.js`（多步：先换 token 再发送）、`plugins/email/send.js`（SMTP 多收件人）。

## 4. outbound 与 hosted

- `outbound`：平台主动外调（HTTP/SMTP/MQTT publish…），走统一的必达语义（重试/死信）；
- `hosted`：平台自己是服务端（WebSocket/SSE 在线推送），"发送"=写给**在线会话**，
  仅在线投递、无离线重试——重要通知建议 hosted + outbound 兜底。

绝大多数插件是 outbound。hosted 插件需实现会话注册（提供 endpoint、会话表读写）。

## 5. 调试闭环

1. **本地装载**：开发目录直接放 `plugins/<id>/`，重启服务即加载（日志列出插件）；
2. **渠道试发**：管理台「渠道 → 新建（选你的插件）→ 保存并试发」，或
   `POST /v1/admin/channels/{id}/test` —— 返回**脱敏后的请求/响应报告**（配错字段一眼可见）；
   接收方与真实投递同语义：请求体 `target` → 渠道配置 `default_target`；按 target 定位
   收件人的插件两者都没有时会失败（报告 `error` 里写明）；
3. **系统日志**页看服务端错误；`GET /v1/messages/{id}` 看每次尝试的错误；
4. 打包安装：目录打 zip → `POST /v1/admin/plugins`（管理台「插件 → 上传安装」），热生效；
5. 常见错误速查：

| 现象 | 原因 |
|---|---|
| 安装报"模板渲染失败" | declarative 模板引用了不存在的配置字段（用 `default` 兜底） |
| 安装报"表达式编译失败" | success_when 用了 `null`（应为 `nil`）或语法错 |
| 试发报"白名单" | hosts 限制了出站域名 |
| 试发超时 | limits.timeout_ms 太小或对端慢 |
| 成功但消息显示失败 | success_when 条件没覆盖对端成功响应的形状（对照试发报告里的响应） |
| 脚本 `host.http` undefined | permissions 未声明 http |

## 6. 打包与发布规则

- `.heraldplugin` = zip；文件在包根或**单个顶层目录**内；单文件 ≤4MB、总数 ≤200、解压总量 ≤8MB；
- zip-slip（`../`、绝对路径、符号链接）会被拒绝；
- `id` 规则 `^[a-z][a-z0-9-]{1,63}$`；同 id 升级必须**严格更高版本**，同版本拒绝；
- 被渠道引用的插件不能卸载（先迁移渠道）；禁用即时生效且重启后保持；
- 启用签名校验的部署**只装带 SIGNATURE 的包**（官方密钥或 keys/trusted/ 里的公钥），
  打包签名用 `plugesign`（见 §7）；
- 敏感配置一律 `x-secret`，口令永不入日志。

## 7. 插件包签名（供应链）

`.heraldplugin` 支持 **ed25519 签名**：包内多一个 `SIGNATURE` 文件，安装期逐项校验，
防篡改/增删与不受信发布方。启用签名校验后：**上传安装**的未签名包默认拒绝；
**市场来源安装**是从仓库源码现场重打包、天然没有 `SIGNATURE`，默认放行「缺签名」并把
结果标记为 `signed=false`（带签名但校验失败的包仍拒绝）。需要市场来源也强制签名时设
`market.require_signature=true`（见 7.4）。

### 7.1 SIGNATURE 格式

`SIGNATURE` 位于插件根（与 plugin.yaml 同级），JSON：

```json
{
  "algorithm": "ed25519",
  "public_key": "<64 hex，签名公钥>",
  "signature": "<128 hex，ed25519 签名>",
  "files": {
    "plugin.yaml": "<该文件内容的 sha256 hex>",
    "declarative.yaml": "…",
    "README.md": "…"
  }
}
```

- `files` 覆盖**包内除 SIGNATURE 外全部文件**的内容 sha256（路径相对插件根，`/` 分隔）；
- `signature` 覆盖 `files` 清单的 **canonical JSON**：RFC 8259 紧凑序列化（无空白）、
  键按字节序升序、字符串不做 HTML 转义、结尾无换行——签名与校验两侧都按此构造消息，
  第三方实现照此对齐；
- 由于逐文件比对哈希，**改一个字节 / 加一个文件 / 删一个文件**都会被拒；
- 签名只覆盖文件内容（不覆盖 zip 元数据），市场重打包（换压缩/条目顺序）不破坏签名。

### 7.2 签名工具 plugesign

```bash
# 生成密钥对（私钥 0600 落盘）
go run ./cmd/plugesign -genkey -key keys/official.dev.key -pub keys/official.pub

# 打包并签名：目录 → 根布局 .heraldplugin（内含 SIGNATURE）
go run ./cmd/plugesign -key keys/official.dev.key -out dist-plugins/foo.heraldplugin plugins/foo
```

私钥文件为单行 hex（64 hex = 32 字节 seed，或 128 hex = 64 字节完整私钥）；
公钥为单行 64 hex。**私钥务必另行保管、绝不入库**（仓库 .gitignore 已排除
`keys/*.key`）。

### 7.3 信任链（安装期校验）

安装/升级（`POST /v1/admin/plugins` 上传、市场安装）在**落盘前**校验：

1. 验 `SIGNATURE`（ed25519，签名覆盖 files 清单的 canonical JSON）；
2. 文件哈希清单逐项核对（防篡改/增删，流式哈希）；
3. `public_key` 必须命中信任表。

信任表（进程启动时加载，变更需重启）：

| 文件 | 含义 |
|---|---|
| `keys/official.pub` | 官方公钥（随仓库分发，10 个官方插件均由此签） |
| `keys/trusted/<name>.pub` | 第三方公钥（运维放置，每文件一把） |

校验失败的错误含具体原因（`errors.Is` 可判）：未签名（`ErrUnsigned`）/
SIGNATURE 不合法（`ErrBadSignatureFile`）/ 签名与清单不匹配（`ErrBadSignature`）/
文件哈希不符（`ErrHashMismatch`）/ 公钥不受信（`ErrUntrustedKey`）。

### 7.4 逃生阀与开关

- `Manager` 选项 `WithSignPolicy(&plugin.SignPolicy{AllowUnsigned: true})` 放行
  **未签名**包（签名包照常校验）；`WithSignPolicy(nil)` 整体关闭校验（开发形态）；
- 未显式配置时取 `plugin.DefaultSignPolicy()`：工作目录存在 `keys/official.pub`
  即启用强制校验，否则不校验（开发/测试兼容）；
- 环境变量 `HERALD_ALLOW_UNSIGNED_PLUGINS=true`（或后续全局设置键）等价于
  `AllowUnsigned`——生产建议保持关闭，只在临时排障时打开；
- `Manager` 选项 `WithMarketUnsignedAllowed(true)` 只放宽**市场来源**的 `ErrUnsigned`
  （对应配置 `market.require_signature=false`）；`market.require_signature=true` 时
  市场来源也必须带有效签名。上传路径不受该开关影响，始终严格。

## 8. 发布前检查清单

- [ ] plugin.yaml：id/name（中文）/version/description 齐全
- [ ] config.schema.json：每个字段有中文 title/description；密钥字段标了 x-secret；required 准确
- [ ] success_when/retryable_when 覆盖对端的成功与典型失败形状（对照真实响应）
- [ ] permissions 只声明真正需要的能力；hosts 尽量收窄
- [ ] limits.timeout_ms 合理（HTTP 一般 3-10s）
- [ ] README.md：配置字段表 + 一个使用注意（频控/签名/配额）
- [ ] 用「渠道试发」验证过成功与失败两条路径
- [ ] 发布包带 `SIGNATURE`（`plugesign` 打包签名，见 §7）；第三方发布方已把公钥交给运维放进 `keys/trusted/`

## 9. 官方插件索引（活教材）

| 目录 | 路径类型 | 覆盖的知识点 |
|---|---|---|
| `plugins/webhook` | declarative | 最小插件、通用 JSON 信封 |
| `plugins/dingtalk-robot` | declarative | 嵌套 JSON 模板、errcode 判定、加签 |
| `plugins/feishu-robot` | declarative | 新旧响应双兼容表达式、加签 |
| `plugins/wecom-robot` | script-js | markdown/text 双形态分支、图片降级 |
| `plugins/email` | script-js | host.smtp、多收件人 targets、错误分类 |
| `plugins/sms-generic` | script-js | host.crypto 签名、响应码映射 |
| `plugins/qq-bot` | script-js | 多步请求（换 token）、hosts 白名单、err_code 映射 |
| `plugins/mqtt-generic` | script-js | host.mqtt 发布、topic/payload 模板 |
| `plugins/stream-sse` | hosted | SSE 在线订阅渠道（会话投递） |
| `plugins/stream-ws` | hosted | WebSocket 在线订阅渠道（会话投递） |

社区短信厂商插件见仓库 `community/`：`aliyun-sms`（RPC HMAC-SHA1）、`tencent-sms`（TC3 链式
HMAC）、`huawei-sms`（X-WSSE + SHA-256）、`qiniu-sms`（Qiniu HMAC-SHA1）、`yunpian-sms`
（表单模板变量）、`netease-sms`（SHA-1 CheckSum），可对照真实厂商签名阅读。

---

## 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [specs/plugin-spec.md](specs/plugin-spec.md) | 插件包规范（契约细节与权限模型） |
| [message-format.md](message-format.md) | 消息格式、能力声明与降级矩阵 |
| [specs/hosted-and-mqtt.md](specs/hosted-and-mqtt.md) | hosted / MQTT 插件的架构与语义 |
| [api.md](api.md) | 安装/试发/生命周期 API |
| [mcp.md](mcp.md) | AI 辅助写插件（`plugin_dev_guide` / `plugin_scaffold`） |
| [security.md](security.md) | 安全说明 |
