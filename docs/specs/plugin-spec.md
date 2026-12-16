# 插件包规范（Plugin Package Spec）

> **本文读者**：写插件或实现插件加载器的开发者；
> 读完能按规范产出合法的 `.heraldplugin` 包，并明确插件与内核的职责边界。

| | |
|---|---|
| 版本 | v0.2（草案） |
| 状态 | Draft |
| 关联 | [ADR-0001](../adr/0001-plugin-boundary-provider-only.md)、[ADR-0002](../adr/0002-embedded-script-runtime.md)、[ADR-0004](../adr/0004-zero-built-in-channels.md) |
| 代码 | `internal/plugin/runtime.go`、`internal/core/provider.go` |

## 0. 目标与边界

**目标**：第三方以"一个包"的形式贡献新的通知方式（自定义协议、厂商推送、社区渠道），
安装即用、热生效、不改内核代码、不重启服务。

**边界（最重要的一条）**：插件 = 新的通知方式（Provider），**只负责"怎么发"**
—— 构造请求、签名、解析响应。插件 **不包含** 路由、重试、聚合、限流、降级等调度策略：
那些由内核的 Pipeline/Policy 引擎统一执行。插件失败时通过 `retryable` 声明
"这次失败值不值得重试"，重试次数与间隔永远由引擎决定。

这样分工的原因：社区贡献者能安全地贡献"几十行协议适配"，但碰不到平台的可靠性承诺。

## 1. 术语

| 术语 | 含义 |
|---|---|
| **Plugin（插件）** | 一个插件包，安装后成为一种 Provider 类型 |
| **Provider** | "一种通知方式"的协议适配器，核心接口见 `core.Provider` |
| **Channel（渠道）** | Provider 的一个配置实例（凭证 + 默认目标 + 选项），一个 Provider 可有 N 个 Channel |
| **Target（接收方）** | 手机号 / 邮箱 / chat_id / 用户组，与渠道无关 |
| **Host（宿主）** | 内核提供给脚本的能力函数集合（http / crypto / render …） |
| **Capability（能力）** | 渠道富能力声明（markdown / 卡片 / 附件 …） |

## 2. 插件包结构

```
my-plugin/
├── plugin.yaml            # 清单（必填）
├── send.js                # 入口脚本（runtime=script-js 时必填）
├── declarative.yaml       # 声明式驱动描述（runtime=declarative 时必填）
├── config.schema.json     # 渠道配置的 JSON Schema（必填）
├── README.md              # 使用说明（强烈建议）
└── icon.svg               # 图标（可选，≤ 32KB）
```

发布物为上述目录的 zip 包，扩展名 `.heraldplugin`，顶层包含唯一目录。

## 3. plugin.yaml

```yaml
id: oppo-push                 # 唯一标识，安装时用户可命名（见 §3.1）
name: OPPO Push               # 显示名
version: 1.2.0                # 语义化版本
author: someone
description: OPPO 厂商消息推送
runtime: script-js            # builtin | declarative | script-js
entry: send.js                # runtime=script-js/declarative 的入口文件
config_schema: config.schema.json
mode: outbound                # outbound | hosted（见 §9）
capabilities: [text, markdown]
permissions:                  # 权限声明（见 §8）
  http: true
  crypto: [hmac-sha256]
  hosts: ["api.push.oppomobile.com"]
limits:
  timeout_ms: 5000
  max_steps: 200000
  max_depth: 64
```

### 3.1 命名与冲突

- `id` 在**安装时**确定（用户命名），规则：`^[a-z][a-z0-9-]{1,63}$`；
- 同 `id` 再次安装：同版本 → 拒绝（重复安装）；更高版本 → 升级；更低版本 → 拒绝；
- 升级时在途投递继续使用旧版本的**配置快照**，新投递用新版本；
- 卸载前必须先禁用或迁移引用它的 Channel，存在引用时拒绝卸载。

### 3.2 runtime 类型

| runtime | 说明 | 备注 |
|---|---|---|
| `declarative` | 纯配置 HTTP 驱动（§7），零代码 | 覆盖 80% 的 webhook 类协议；已实现 |
| `script-js` | goja（ES）入口脚本（§5） | 已实现：宿主函数/沙箱/试发齐备 |
| `hosted` | hosted 声明（`hosted.yaml`：transport/auth/envelope，见 §9） | 已实现：SSE/WS 在线推送 |
| `builtin` | 内核注册的 Go 实现 | 保留位，官方也不应使用（ADR-0004） |
| `script-starlark` / `script-lua` | 预留，实现同一契约 | 未承诺时间表 |

## 4. Message 与 SendResult（脚本边界的数据形状）

```json
// 注入脚本的 msg（format/targets/metadata/attachments 为 v0.2 增补，见文末增补记录）
{
  "target": "138xxxx0000",
  "targets": [{ "kind": "phone", "id": "138xxxx0000" }],
  "format": "text",
  "payload": { "title": "支付超时率 > 5%", "content": "支付超时率 5.2%", "severity": "P1" },
  "variables": { "tenant": "acme" },
  "metadata": { "trace_id": "t-42" },
  "attachments": [{ "type": "image", "url": "https://…/chart.png", "name": "chart.png" }],
  "priority": "high"
}

// 脚本返回值
{
  "ok": true,
  "external_id": "req_abc123",   // 对端 ID，用于对账
  "retryable": false,             // ok=false 时：这次失败是否值得重试
  "error": "HTTP 502: upstream bad gateway"
}
```

`format` 是消息最强形态声明（`text`/`markdown`/`card`/`custom`），渲染与降级规则见
[message-format.md](../message-format.md)；插件只需按能力尽力渲染，降级必有兜底。

## 5. 宿主-脚本契约

脚本入口暴露一个 `send(msg, cfg, host)` 函数（同步语义；宿主管并发与超时）：

```js
function send(msg, cfg, host) {
    const resp = host.http.post(cfg.endpoint, {
        headers: { Authorization: "key=" + cfg.api_key },
        json: {
            to: msg.target,
            title: msg.payload.title,
            body: host.render(cfg.body_tpl, msg),
        },
        timeoutMs: 3000,
    });
    if (resp.status === 200) {
        return { ok: true, external_id: resp.json.request_id };
    }
    return { ok: false, retryable: resp.status >= 500, error: "HTTP " + resp.status };
}
```

### 5.1 宿主函数（按 permissions 注入，未声明即不存在）

| 函数 | 权限 | 说明 |
|---|---|---|
| `host.http.get/post/put/del/request` | `http` | **脚本碰网络的唯一出口**。SSRF 防护、hosts 白名单（含重定向链复验）、超时、审计日志均在宿主执行 |
| `host.render(tpl, msg)` | `render` | 内核模板引擎渲染 |
| `host.crypto.hmac_sha256/hmac_sha256_base64/hmac_sha1/hmac_sha1_base64/sha256/sha256_base64/sha1/base64_encode/base64_decode` | `crypto` | 签名与摘要由宿主实现，脚本不自带密码学。`hmac(alg, key, msg, opts)` 通用入口：`alg=sha1|sha256`，`key_encoding=utf8|hex|base64`，`output_encoding=hex|base64|base64url`（用于 TC3 等链式 HMAC 的原始字节密钥） |
| `host.url_encode(s)` | — | URL 百分号编码，始终注入（签名串拼接常用） |
| `host.smtp.send(opts)` | `smtp` | 邮件发送（net/smtp + PLAIN；tls: auto/none/starttls/tls），口令永不入日志 |
| `host.json.encode/decode` | — | 始终注入 |
| `host.log(level, msg)` | — | 始终注入；宿主负责脱敏（凭证字段不落日志） |
| `host.time.now()` | — | 始终注入 |

### 5.2 契约三原则

1. **同步语义**：脚本不创建 goroutine/定时器；一个 `send()` = 一次渠道适配；
2. **无隐式重试**：脚本内不写重试循环，`retryable` 交给引擎；
3. **超时必达**：ctx 到期宿主中断脚本（goja `Interrupt`），结果按超时失败处理。

## 6. config.schema.json 与自动表单

渠道配置用 JSON Schema 描述，管理界面**据此自动生成配置表单**——这是社区插件
不需要任何定制 UI 的关键。

```json
{
  "type": "object",
  "required": ["endpoint", "api_key"],
  "properties": {
    "endpoint":  { "type": "string", "title": "推送接口地址" },
    "api_key":   { "type": "string", "title": "API Key", "x-secret": true },
    "body_tpl":  { "type": "string", "title": "消息体模板", "x-ui": "textarea" }
  }
}
```

约定扩展字段：`x-secret: true`（加密存储、界面掩码、日志脱敏）、
`x-ui: textarea|code|select`（表单控件提示）。校验失败的配置不允许保存。

## 7. declarative 驱动（零代码路径）

`declarative.yaml` 描述"请求怎么构造、响应怎么判定"，由内核内置的通用 HTTP
执行器运行，无脚本：

```yaml
request:
  method: POST
  url: "{{ config.endpoint }}"
  headers:
    Authorization: "key={{ config.api_key }}"
  body_template: |          # Go template，输入为 msg/config
    {"to": "{{ msg.target }}", "title": "{{ msg.payload.title }}"}
response:
  success_when: "status >= 200 && status < 300"
  external_id: "{{ response.json.request_id }}"
  retryable_when: "status >= 500"
```

表达式语言为 expr-lang：**空值字面量是 `nil`**（如 `json != nil`），表达式内可访问
`status`（响应码）、`text`（响应体）、`json`（解析后的 JSON，非 JSON 为 nil）。

声明式不够用时（多步请求、签名链、复杂解析），把同一渠道升级成 `script-js`，
其余（配置、Channel、路由引用）完全不动。

## 8. 权限与安全模型

| 层 | 措施 |
|---|---|
| 能力 | `permissions` 白名单（http / crypto / render / smtp / hosts），未声明的宿主函数不注入 |
| 出站 | `hosts` 域名白名单（精确或 `*.example.com`，重定向链复验）；空 = 不限域名；内网段防护为部署级策略 |
| 资源 | `limits`：整体超时（timer+Interrupt）已实现、调用深度已实现、输入字节数已实现；`max_steps` 记录暂不强制（goja 无步数钩子，超时兜底） |
| 凭证 | `x-secret` 字段加密存储（KMS/secretbox），日志与 dry-run 输出自动脱敏 |
| 审计 | 每次 send 记录：插件 id@version、channel id、消息 id、结果、耗时 |
| 不可信插件 | 自家/审核过的脚本：进程内沙箱足够；第三方市场插件：L3 进程外执行（后续） |

**信任模型必须在安装时明示**：插件详情页展示 permissions 与 hosts，安装需确认。

## 9. outbound 与 hosted

| mode | 例子 | "发送"语义 | 可靠性 |
|---|---|---|---|
| `outbound` | Webhook、邮件、短信、厂商推送、往外部 MQTT broker publish | 平台主动调协议 | outbox + 重试 + 死信，统一必达语义 |
| `hosted` | WebSocket、SSE、MQTT 网关（平台是服务端） | 写给**在线会话** | 仅在线投递，无离线重试；重要通知建议 hosted + outbound 兜底 |

`hosted` 类型的插件额外实现会话注册（提供 endpoint、会话表读写），
其 `Send` 语义为"写给当前在线会话，返回送达会话数"。MQTT 两种模式都可能，
由 `mode` 字段与配置共同决定。

## 10. 生命周期

```
install → validate → (test-send) → enable ⇄ disable → upgrade → uninstall
```

- 安装/升级/禁用/卸载全部热生效，不重启进程；
- 投递任务在入队时绑定 `插件id@version + 配置快照`，保证在途消息可复现；
- `test-send` / dry-run：用样例消息试发，返回**脱敏后的**原始请求与响应，
  供调试与配置验收；接收方与真实投递同语义（`target` → 渠道配置 `default_target`，
  都没有时按 target 定位收件人的插件以失败报告返回）。

**实现状态**：`.heraldplugin`（zip）经 `POST /v1/admin/plugins` 安装/升级
（同 id 须严格更高版本；zip-slip/符号链接/体积限额全防）；`POST /v1/admin/plugins/{id}/enable|disable`
启停热生效（`.disabled` 标记持久化，重启保持）；`DELETE /v1/admin/plugins/{id}` 卸载
（被渠道引用时 409）；试发端点 `POST /v1/admin/channels/{id}/test` 返回 `TestReport`
（请求头凭证打码、正文 2KB 截断）。

## 11. Capability 清单

`text` · `markdown` · `card` · `attachment` · `scheduled` · `read-receipt`
—— 供模板层选择渲染形态、供 Pipeline 的 send 节点做静态检查
（如对仅支持 text 的渠道排布卡片会直接校验失败）。

## 12. 分发

- v0.1：`.heraldplugin` 文件上传安装、导出备份、CLI 安装；
- 预留：插件 registry（签名 + 校验和 + 版本索引），最后做；
- 官方协议插件（微信/钉钉/QQ/飞书/邮件/短信/Webhook 等）与社区插件
  **同包格式、同安装流程、同权限模型**（ADR-0004）。

## 13. 增补记录

规范发布后的增量契约，实现均已落地，正文已同步；此处留档变更来源：

| 日期 | 增补 | 影响 |
|---|---|---|
| 2026-11-26 | **format / 消息内容模型**：脚本边界 `msg` 增加 `format`/`targets`/`metadata`/`attachments` 字段（正文 §4）；消息格式与降级规则由 [message-format.md](../message-format.md) 规范，capabilities 匹配见 §11 | 插件按 `msg.format` 尽力渲染；旧插件不受影响（新键可忽略） |
| 2026-11-26 | **回调**：投递终态回调（`callback_url`/`callback_events`）属引擎层语义，插件不感知；插件仍只以 `external_id` 参与回调载荷对账（§4 返回值不变） | 无接口变更 |
| 2026-11-26 | **hosted 运行时**：`runtime: hosted` + `hosted.yaml`（transport/auth/envelope/require_online）落地（§3.2/§9），官方 `stream-sse`/`stream-ws` 即此形态 | 承载在线推送渠道 |
| 2026-11-26 | **宿主函数扩充**：`host.crypto.hmac_sha256_base64`、`host.url_encode`（§5.1），钉钉/飞书加签即用 | 旧脚本不受影响 |

## 14. 版本历史

| 版本 | 日期 | 变更 |
|---|---|---|
| v0.1 | 2026-11-25 | 初稿：包结构、宿主契约、权限模型、outbound/hosted |
| v0.2 | 2026-11-26 | 增补记录：msg 全字段形状、hosted 运行时、宿主函数扩充、回调归属澄清 |
