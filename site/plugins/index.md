---
title: 插件体系总览
description: Herald 的渠道为什么是插件、三种 runtime（declarative / script-js / hosted）怎么选、插件从安装到卸载的生命周期与权限模型。
---

# 插件体系总览

> 读完这一页，你能判断一个通知协议该用哪种 runtime 实现、看懂一个 `.heraldplugin` 包里有什么、并知道安装时平台替你校验了什么。

## 为什么渠道是插件

Herald 内核**不内置任何渠道**（ADR-0004）。钉钉、飞书、企业微信、邮件、短信、QQ、Webhook、MQTT、SSE、WebSocket 这 10 个"官方渠道"，和社区插件是**同一套包格式、同一套权限模型、同一个安装流程**——都走 `.heraldplugin` 安装，没有特权后门。

这样切分的收益：

- 加一种通知方式不改内核、不重新编译、不重启（安装即热生效）；
- 插件只负责"怎么发"：构造请求、签名、解析响应；路由、重试、聚合、限流、死信全部由引擎统一执行；
- 插件失败时只回答一个问题——**这次失败值不值得重试**（`retryable`），重试次数与间隔永远由引擎决定。

::: tip 一句话边界
插件 = Provider（一种通知方式）。渠道 = Provider + 一份凭证配置。一个 Provider 可以有 N 个渠道实例。
:::

## 三种 runtime 怎么选

| runtime | 谁来执行 | 你要写什么 | 适合的协议 | 官方例子 |
|---|---|---|---|---|
| `declarative` | 内核内置的通用 HTTP 执行器 | 一份 YAML，不含代码 | 一次 HTTP 请求就能发出去的 | `webhook` |
| `script-js` | goja 沙箱（ES 脚本） | `send.js` | 要签名、换 token、多步请求、复杂响应解析 | `dingtalk-robot` `email` `qq-bot` |
| `hosted` | 内核管传输，插件管内容 | `hosted.yaml`（信封模板） | 平台自己是服务端，客户端来订阅 | `stream-sse` `stream-ws` |

另外两个值只存在于规范里，不要依赖：`builtin`（内核注册的 Go 实现，官方明确不用）与 `script-starlark` / `script-lua`（预留，未承诺时间表）。

**选型顺序**：先试 `declarative`；不够用再升级成 `script-js`——两者共用 `plugin.yaml` 与 `config.schema.json`，升级只换入口文件，渠道配置与路由引用完全不动。

```mermaid
flowchart LR
    A[你的协议] --> B{一次 HTTP 够吗}
    B -- 够 --> C[declarative]
    B -- 不够 --> D{平台是客户端还是服务端}
    D -- 客户端 --> E[script-js]
    D -- 服务端 --> F[hosted]
```

## 插件包长什么样

一个插件目录 = 一份清单 + 一个入口 + 一份配置表单 + 说明文档：

```text
webhook/                  # declarative：入口是 declarative.yaml
├── plugin.yaml           # 清单（必填）：id/version/runtime/entry/mode/capabilities/permissions/limits
├── declarative.yaml      # 请求怎么构造、响应怎么判定
├── config.schema.json    # 渠道配置的 JSON Schema（必填），管理台据此生成表单
└── README.md             # 说明（强烈建议）：字段表 + 使用注意

dingtalk-robot/           # script-js：入口是 send.js
stream-sse/               # hosted：入口是 hosted.yaml
```

可选文件：`icon.svg`（≤ 32KB）。发布包（`.heraldplugin`，即 zip）在插件根多一个 `SIGNATURE`。

`plugin.yaml` 的字段含义，以真实的 `webhook` 为例逐行对照：

```yaml
id: webhook                 # 唯一标识；安装后不可改，目录名必须与它一致
name: Webhook               # 显示名
version: 0.1.0              # 语义化版本；升级必须严格更高
author: herald
description: 通用 HTTP Webhook 推送：把消息以 JSON 信封发到任意 HTTP(S) 端点。
runtime: declarative        # declarative | script-js | hosted
entry: declarative.yaml     # 入口文件（相对插件根）
config_schema: config.schema.json
mode: outbound              # outbound=主动外调 | hosted=平台是服务端
capabilities: [text]        # 渠道富能力声明（见下文「capability 与 format」）
permissions:                # 能力白名单（见下文「权限模型」）
  http: true
  crypto: []
  hosts: []
limits:
  timeout_ms: 10000         # 单次发送超时上限
```

## 一个插件的一生

```mermaid
flowchart LR
    I[安装] --> V[校验清单与签名]
    V --> T[渠道试发]
    T --> E[启用]
    E --> D[禁用]
    D --> E
    E --> U[升级]
    U --> E
    E --> X[卸载]
```

| 动作 | 怎么触发 | 生效方式 | 被拒绝的条件 |
|---|---|---|---|
| 安装 | `POST /v1/admin/plugins`，请求体就是 zip 字节 | 热生效，不重启 | 签名校验失败、清单非法、同版本重复安装（409） |
| 升级 | 同 `id` 重新安装 | 热生效 | 版本不严格更高（拒绝） |
| 启用 / 禁用 | `POST /v1/admin/plugins/{id}/enable` · `/disable` | 热生效；禁用状态持久化（目录内 `.disabled`） | `id` 不存在（404） |
| 卸载 | `DELETE /v1/admin/plugins/{id}` | 热生效 | 仍被渠道引用（409） |
| 列表 / 读 README | `GET /v1/admin/plugins` · `GET /v1/admin/plugins/{id}/readme` | 只读 | — |
| 渠道试发 | `POST /v1/admin/channels/{id}/test` | 真实发一次，返回脱敏报告 | 插件未安装或已禁用（400） |
| 市场 | `/v1/admin/market/*`（resolve / sources / install） | 下载后与上传安装走同一条校验路径 | 见市场接口的错误响应 |

两条容易被忽略的语义：

- **在途消息不受升级影响**：投递任务在入队时绑定"插件 `id@version` + 渠道配置快照"，升级后新消息用新版本，老消息仍按入队时的版本与配置可复现地重跑；
- **开发目录是冷加载**：把目录放进 `plugins/` 只在**启动时扫描**（默认 `./plugins`，可用 `HERALD_PLUGINS_DIR` 改）。要热生效请走安装接口。

## 权限模型

脚本能碰什么由 `plugin.yaml` 的 `permissions` 白名单决定——**未声明的宿主函数在脚本里根本不存在**（拿到的是 `undefined`，不是"调用时被拒"）。

| 权限 | 注入的宿主能力 | 不声明的后果 |
|---|---|---|
| `http: true` | `host.http.get/post/put/del/request`：脚本碰网络的唯一出口，SSRF 防护、`hosts` 白名单、超时、审计都在宿主执行 | 拿不到 `host.http` |
| `crypto: [hmac-sha256]` | `host.crypto.hmac_sha256` / `hmac_sha256_base64` / `hmac_sha1` / `hmac_sha1_base64` / `sha256` / `sha256_base64` / `sha1` / `base64_encode` / `base64_decode` / `hmac`（通用：sha1/sha256、hex/base64 密钥、hex/base64/base64url 输出） | 拿不到 `host.crypto`，签名得自己拼（不推荐） |
| `smtp: true` | `host.smtp.send({server, from, to, subject, text, html})` | 发不了邮件 |
| `mqtt: true` | `host.mqtt.publish({host, port, topic, payload, qos, retain, tls, …})` | 发不了 MQTT |
| `render: true` | `host.render(tpl, data)`：内核模板引擎，函数 `json` / `default` / `lower` / `upper` / `trim` | 拿不到 `host.render` |
| `hosts: [...]` | 出站域名白名单：精确域名或 `*.example.com`，重定向链逐跳复验 | 空列表 = 不限域名，交给部署级 SSRF 策略兜底 |

无论权限如何，这几个函数**始终注入**：`host.url_encode`、`host.json.encode/decode`、`host.log(level, msg)`（宿主负责脱敏）、`host.time.now()`。

配置里的凭证字段用 `x-secret: true` 标记：管理台按密码框渲染，日志与试发报告自动打码（`Authorization` 以及名字含 `token` / `secret` / `key` 的头显示为 `***`）。注意渠道详情接口仍会原样返回 `config`，访问控制要收紧。

## capability 与 format 的匹配

`plugin.yaml` 的 `capabilities` 声明"这个渠道能渲染到什么程度"，消息的 `msg.format` 声明"这条消息最强形态"。两者不匹配**不是错误**——渠道按降级矩阵尽力渲染，最差也会发出 `content` 纯文本。

| capability | 含义 | 官方渠道里谁声明了 |
|---|---|---|
| `text` | 纯文本 | 全部 10 个 |
| `markdown` | 富文本（markdown 源文） | 钉钉、飞书、企业微信、邮件、SSE、WS |
| `card` | 图文卡片（图片 / 按钮） | 钉钉、飞书、SSE、WS |
| `attachment` | 附件链接列表 | 邮件 |

`scheduled` 与 `read-receipt` 是规范里预留的能力名，当前没有官方渠道声明。字段级的渲染与降级规则见[消息格式规范](/reference/message-format)——写插件前先读那张矩阵，`send.js` 要对齐它。

## 签名与信任链

生产部署打开签名校验后，**未签名的包默认拒绝**。校验发生在**落盘之前**，顺序是：

1. 验 `SIGNATURE`（ed25519，签名覆盖 `files` 清单的 canonical JSON）；
2. 逐项核对包内文件的 sha256（改一个字节、加一个文件、删一个文件都会被拒）；
3. `public_key` 必须命中信任表。

| 信任锚 | 含义 |
|---|---|
| `keys/official.pub` | 官方公钥；10 个官方插件的包都由它签 |
| `keys/trusted/<name>.pub` | 第三方公钥，运维逐把放置 |

校验失败的哨兵错误可用 `errors.Is` 分辨：`ErrUnsigned`（未签名）、`ErrBadSignatureFile`（SIGNATURE 不合法）、`ErrBadSignature`（签名与清单不匹配）、`ErrHashMismatch`（文件哈希不符）、`ErrUntrustedKey`（公钥不受信）。

逃生阀与开关：

- `keys/official.pub` 不存在 → 不启用签名校验（开发/测试形态，默认行为）；
- `HERALD_ALLOW_UNSIGNED_PLUGINS=true`（或 `WithSignPolicy(&plugin.SignPolicy{AllowUnsigned: true})`）→ 放行未签名包，签名包仍照常校验；
- `WithSignPolicy(nil)` → 整体关闭校验。**生产不要这么干。**

打包签名用 `plugesign`，目录进、带 `SIGNATURE` 的 `.heraldplugin` 出：

```bash
go run ./cmd/plugesign -key keys/official.dev.key -out dist-plugins/foo.heraldplugin plugins/foo
```

私钥务必另行保管、绝不入库（仓库 `.gitignore` 已排除 `keys/*.key`）。

## 选型决策表

| 你的协议 | 选它 | 为什么 |
|---|---|---|
| 收一个 JSON 的 HTTP 端点 | `declarative` | 一个请求就完事，零代码 |
| 厂商推送 / 短信网关（要 HMAC 签名） | `script-js` + `crypto` | 签名串拼接与响应码映射用表达式写不动 |
| 先换 token 再发消息 | `script-js` + `http` | 多步请求，`declarative` 只发一次 |
| 发邮件 | `script-js` + `smtp` | SMTP 不是 HTTP，走 `host.smtp` |
| 发到 MQTT broker | `script-js` + `mqtt` | 长连接由宿主管理，脚本只给 topic 与 payload |
| 客户端订阅、平台推给它 | `hosted` | 心跳、慢消费者、会话表由内核负责 |
| 需要绕过权限或直连内网 | — | 没有这条路，官方插件也走同一条 |

## 边界与坑

- **hosted 没有离线重试**：只投在线会话。`require_online: true` 时无人在线 = 投递失败（不可重试，进死信）；缺省则无人在线也算成功（`external_id: online=N`）。重要通知请 `hosted + outbound` 兜底。
- **hosted 在线表是内存态**：单实例准确；多实例下客户端可能连在别的实例（需要 sticky 或后续的 Redis 广播）。
- **`max_steps` 不强制**：`limits` 里超时、调用深度、输入字节数已生效；`max_steps` 目前只记录（goja 没有步数钩子，靠超时兜底）。
- **目录名必须等于 `id`**：启动扫描时目录名与 `plugin.yaml` 的 `id` 不一致会直接拒绝加载。

## 下一步

- [官方渠道清单](/plugins/official)：10 个官方渠道的配置字段、凭证获取与 curl 示例
- [开发自己的插件](/plugins/development)：从空目录到一个可安装的 `.heraldplugin`
- [核心概念](/guide/concepts)：Provider、渠道、Target 与消息模型的关系
- [插件体系（架构）](/architecture/plugins)：为什么这样切边界、hosted 与 MQTT 的设计取舍
- [消息格式规范](/reference/message-format)：能力声明、降级矩阵与附件约定
