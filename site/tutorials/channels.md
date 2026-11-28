---
title: 接入一个渠道
description: 用四份真实配置接入 webhook、钉钉群机器人、SMTP 邮件与 hosted SSE 渠道，逐个试发验收，并管好密钥与版本。
---

# 接入一个渠道

> 目标：把四种真实渠道接进来并各自试发成功；读完后你会配 `config`、会读试发报告、知道配错时错在哪。
> 前置：服务已启动；先执行 `BASE=http://127.0.0.1:8080`、`TOKEN=<登录拿到的 token>` 两个赋值（见[发出第一条通知](/tutorials/first-notification)第 1 步）。

## 0. 这份教程用到的四个渠道

渠道 = 一个插件 + 一份配置（可选一份默认接收方）。`config` 的形状完全由插件的 `config.schema.json` 决定，字段说明见[官方渠道清单](/plugins/official)。

| 渠道 ID | 插件 | 用途 |
|---|---|---|
| `ch-hook` | `webhook` | 声明式 HTTP 推送 |
| `ch-ding` | `dingtalk-robot` | 钉钉群机器人（加签） |
| `ch-mail` | `email` | SMTP 邮件 |
| `ch-inapp` | `stream-sse` | hosted SSE，客户端实时订阅 |

`config` 里除了插件字段，还可以放四个平台级可选键：`rate_per_sec`、`rate_burst`、`breaker_failures`、`breaker_cooldown_s`，以及 `default_target`（不传 `targets` 时用它）。

## 1. webhook：最通用的一个

```bash
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "id": "ch-hook",
    "provider_id": "webhook",
    "name": "本机回显",
    "config": {
      "endpoint": "http://127.0.0.1:3000/hook",
      "method": "POST",
      "auth": "Bearer demo-token",
      "headers": { "X-Biz": "release" },
      "timeout_ms": 3000
    }
  }'
```

| 字段 | 说明 |
|---|---|
| `endpoint` | 必填，接收消息的 HTTP(S) 地址 |
| `method` | `GET` / `POST` / `PUT` / `PATCH` / `DELETE`，缺省 `POST` |
| `auth` | 写进 `Authorization` 头的值（`x-secret`），空则不发送该头 |
| `headers` | 附加请求头（字符串键值），同名时以插件内置头为准 |
| `timeout_ms` | 单次请求超时，不能超过插件上限 10000 ms |

**验证**（真实发一条，不可撤销）：

```bash
curl -sS -X POST "$BASE/v1/admin/channels/ch-hook/test" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"payload":{"title":"试发","content":"webhook 验收"}}'
```

```json
{ "ok": true, "request": "POST http://127.0.0.1:3000/hook\nAuthorization: ***\nContent-Type: application/json\nX-Biz: release\n\n{…渲染后的 body…}", "response": "HTTP 204\n" }
```

`request` 是多行摘要（方法、URL、渲染后的头、截断的 body），`Authorization` 与名字含 token/secret/key 的头打码为 `***`；`response` 是状态码 + 正文前缀。够你判断「发到哪、对端回了什么」。

常见错误：对端 5xx 或 429 会被判为可重试（`retryable_when: status >= 500 || status == 429`），于是进重试而不是立刻失败；4xx 其余情况直接失败。`auth` 注意别写成裸 token——插件只把它原样塞进 `Authorization` 头，`Bearer` 前缀要自己带。

## 2. 钉钉群机器人：加签模式

钉钉群设置 → 自定义机器人 → 安全设置勾「加签」，把 Webhook 与加签密钥（`SEC` 开头）一起填进来；脚本会用它们生成 `timestamp` 与 `sign` 附加到 URL。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "id": "ch-ding",
    "provider_id": "dingtalk-robot",
    "name": "运维群",
    "config": {
      "webhook": "https://oapi.dingtalk.com/robot/send?access_token=REPLACE_ME",
      "secret": "SECREPLACE_ME"
    }
  }'
```

| 字段 | 说明 |
|---|---|
| `webhook` | 必填，含 `access_token` 的完整地址 |
| `secret` | 加签密钥（`x-secret`）；关键词模式或 IP 白名单模式留空 |

**验证**：

```bash
curl -sS -X POST "$BASE/v1/admin/channels/ch-ding/test" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"payload":{"title":"试发","content":"钉钉验收"}}'
```

群里有消息、`ok: true`，就算通了。

常见错误：

- **签名错**：机器人开了加签但 `secret` 留空，或把 `SEC` 开头那串截断了。对端会返回 `sign not match` 一类错误，`response` 里有原文；
- **关键词未命中**：机器人用「自定义关键词」而非加签时，消息正文必须包含关键词；
- **频控**：单个机器人约 20 条/分钟，超了返回 410102 / 130101 这类错误码，表现为对端 4xx/5xx 后进重试。

## 3. SMTP 邮件

```bash
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "id": "ch-mail",
    "provider_id": "email",
    "name": "值班邮箱",
    "config": {
      "host": "smtp.example.com",
      "port": 587,
      "username": "bot@example.com",
      "password": "REPLACE_ME",
      "from": "bot@example.com",
      "tls": "starttls",
      "default_target": "oncall@example.com"
    }
  }'
```

| 字段 | 说明 |
|---|---|
| `host` / `port` / `from` | 必填；端口常见 25 / 465 / 587 |
| `username` / `password` | 认证走 PLAIN；`username` 留空表示不认证 |
| `tls` | `auto`（缺省，按端口推断）/ `none` 明文 / `starttls` 升级加密 / `tls` 隐式 TLS |

收件人取消息的 `targets` → `target`；都不传时回落到渠道的 `default_target`（上面的 `oncall@example.com`）。

**验证**（会真的投递一封邮件）：

```bash
curl -sS -X POST "$BASE/v1/admin/channels/ch-mail/test" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"payload":{"subject":"Herald 试发","content":"邮件通道验收"}}'
```

常见错误（SMTP 的配置错误基本**不可重试**，会直接进死信，改完配置后要重放）：

- **端口与 TLS 不匹配**：465 是隐式 TLS（`tls: "tls"`），587/25 用 `starttls`。把 465 配成 `starttls` 时服务端在问候前就断开，报 `smtp: 建立会话 …: EOF`；反过来 587 配 `tls` 是 TLS 握手失败。`tls` 留 `auto` 让插件按端口选，错误文本也会直接指出该改成什么；
- **认证被拒**：多数服务要求先加密再认证，`tls: "none"` 下 PLAIN 认证会被拒；
- **发件人与账号不符**：`from` 通常必须等于（或属于）认证账号的域，否则被 SMTP 服务器 reject。

## 4. hosted SSE：客户端实时订阅

`hosted` 档次由内核管传输，插件只声明信封内容。渠道只需配 token 与在线语义。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "id": "ch-inapp",
    "provider_id": "stream-sse",
    "name": "站内信",
    "config": { "token": "sse-demo-token", "require_online": false }
  }'
```

| 字段 | 说明 |
|---|---|
| `token` | 渠道级连接令牌（`x-secret`）；留空 = 不鉴权，慎用 |
| `require_online` | `true` 时在线会话数为 0 视为投递失败（不可重试，进死信）；缺省 `false` |

客户端订阅（浏览器里 EventSource 自动重连，服务端给 `retry: 5000`，并有 15 秒一次 `: ping` 心跳）：

```js
const es = new EventSource('http://127.0.0.1:8080/sse/ch-inapp?token=sse-demo-token');
es.onmessage = (e) => console.log(JSON.parse(e.data)); // {id,title,content,format,attachments,sent_at}
es.onerror = () => console.log('连接断开，EventSource 会自行重连');
```

**验证**：先用上面的客户端连上（或 `curl -N "$BASE/sse/ch-inapp?token=sse-demo-token"`），再试发：

```bash
curl -sS -X POST "$BASE/v1/admin/channels/ch-inapp/test" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"payload":{"title":"站内信试发","content":"客户端应立刻收到"}}'
```

常见错误：没人在线时，`require_online: false` 的渠道仍报 `ok: true`，`external_id` 形如 `online=0`；`require_online: true` 则报 `ok: false` 并进死信。token 不匹配时连接直接被拒（`401`），流不会建立。**hosted 渠道只投在线会话、没有离线补发**，重要通知请另配一条 outbound 兜底（见[路由与投递策略](/tutorials/routing)的 `failover`）。

## 5. 密钥怎么放

插件 schema 里标了 `x-secret` 的字段（`auth`、`secret`、`password`、`token`）是官方标记的敏感字段：控制台按密码框渲染，日志与试发报告会自动打码。但「标了」不等于可以随手粘贴：

- 不要把凭据写进命令行历史；把请求体放文件，用 `curl -d @channel.json`，且该文件别进版本库；
- `GET /v1/admin/channels` 为了渲染编辑表单会带回 `config`。把它当敏感数据对待：贴工单、贴群聊、贴 issue 前先打码。

## 6. 渠道版本与在途消息

- `PUT /v1/admin/channels/{id}` 是全量更新（路径 ID 优先），热生效，`version` 自动 +1；但**消息入队时就把渠道配置固化成快照**（投递行里的 `plugin_version` + `config_snapshot`），改配置只影响之后入队的消息；
- 渠道仍被路由引用时删不掉，会返回 `409 渠道仍被路由引用，请先解除绑定`。

## 你应该看到

| 检查项 | 期望 |
|---|---|
| webhook 试发 | `ok: true`，接收端打印一条含 `payload` 的 JSON |
| 钉钉试发 | 群里出现「Herald 测试消息」或你传入的 `payload` |
| 邮件试发 | 收件箱收到主题为 `subject`（缺省用 `title`）的邮件 |
| SSE 试发 | 已连接的客户端收到 `event: message`，`data` 可 `JSON.parse` |

## 如果卡住了

1. 创建渠道返回 `400 渠道配置校验失败: …`：按提示补必填字段，或把枚举值改成 schema 允许的值（如 `tls` 只接受 `auto`/`none`/`starttls`/`tls`）。
2. 试发 `ok:false` 但 `request` 看着没问题：先看 `response` 里的状态码与正文前缀，再判断是对端拒绝还是网络不可达。
3. 渠道创建报 `插件 xxx 未安装`：`GET /v1/admin/plugins` 核对插件 ID 与启用状态，插件要放在 `plugins.dir`（缺省 `./plugins`）。
4. 试发成功但正式消息失败：比对两者的 `target`——试发缺省用 `default_target`，正式消息可能带了不同的 `targets`。更多排障路径见[排障：干跑、运行记录与死信](/tutorials/observability)。

## 下一步

- 用这四个渠道组合出六种策略：[路由与投递策略](/tutorials/routing)
- 字段级定义与错误码：[完整 API 参考](/api/reference)
- 各渠道的富消息降级规则：[消息格式规范](/reference/message-format)
