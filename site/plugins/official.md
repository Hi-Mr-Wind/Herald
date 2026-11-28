---
title: 官方渠道清单
description: Herald 的 10 个官方渠道插件：协议、runtime、能力、真实配置字段、凭证获取路径、curl 建渠道示例与常见错误。
---

# 官方渠道清单

> 这 10 个渠道都是 `.heraldplugin` 包（内核零内置渠道，ADR-0004），与社区插件同格式、同权限、同安装流程。本页给每个渠道的真实配置字段、凭证从哪拿、怎么建渠道、怎么验证。

## 总表

| 渠道（插件 id） | 协议 | runtime | 能力 | 适合场景 |
|---|---|---|---|---|
| 钉钉群机器人 `dingtalk-robot` | HTTPS webhook | script-js | text/markdown/card | 国内团队群告警，可用加签 |
| 飞书群机器人 `feishu-robot` | HTTPS webhook | script-js | text/markdown/card | 飞书团队，要原生卡片 |
| 企业微信群机器人 `wecom-robot` | HTTPS webhook | script-js | text/markdown | 企微群通知，图片降级为链接 |
| 邮件 `email` | SMTP | script-js | text/markdown/attachment | 正式通知、带附件、留档 |
| 通用短信 `sms-generic` | HTTPS（HMAC 签名） | script-js | text | 强触达；按网关文档改签名串 |
| QQ 机器人 `qq-bot` | HTTPS（官方 API v2） | script-js | text | QQ 群（`group_openid`）主动消息 |
| Webhook `webhook` | HTTPS | declarative | text | 接自家服务、任意自定义端点 |
| MQTT 发布 `mqtt-generic` | MQTT publish | script-js | text | 设备、边缘、内部消息总线 |
| SSE 订阅流 `stream-sse` | SSE（平台是服务端） | hosted | text/markdown/card | 产品站内信、前端 EventSource |
| WebSocket 订阅流 `stream-ws` | WS（平台是服务端） | hosted | text/markdown/card | 实时看板、长连接客户端 |

统一约定：先装插件（`POST /v1/admin/plugins`，请求体是 zip 字节）再建渠道（`POST /v1/admin/channels`，body `{id, provider_id, name, config}`，`id` 满足 `^[a-z][a-z0-9-]{1,63}$`），然后用 `POST /v1/admin/channels/{id}/test` 试发。下面的 `$BASE` 是 `http://127.0.0.1:8080`，`$TOKEN` 是 `POST /v1/auth/login` 返回的 Bearer token。

## 钉钉群机器人 dingtalk-robot

向钉钉群自定义机器人发文本或 markdown；卡片降级进 markdown（图片内嵌、按钮变链接）。

| 字段 | 必填 | 说明 |
|---|---|---|
| `webhook` | 是 | 机器人 Webhook 地址，含 `access_token` |
| `secret` | 加签模式必填 | 加签密钥（`SEC` 开头），`x-secret`；关键词/IP 白名单模式留空 |

`capabilities: [text, markdown, card]`，`permissions: {http, crypto: [hmac-sha256]}`，`limits.timeout_ms: 5000`。勾了加签时脚本自动把 `timestamp` 与 `sign` 拼到 URL。

获取凭证：
1. 群主/管理员进目标群 → 群设置 → 智能群助手 → 添加机器人 → 选「自定义」创建；
2. 安全设置勾「加签」（或关键词 / IP 白名单）；
3. 复制 Webhook 地址，勾了加签的话同时复制密钥（`SEC` 开头）。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-dingtalk","provider_id":"dingtalk-robot","name":"告警群","config":{"webhook":"https://oapi.dingtalk.com/robot/send?access_token=xxx","secret":"SECxxx"}}'
```

验证与常见错误：试发会真发一条（样例 payload 为 `title`/`content`）；`errcode` 非 0 多为加签或关键词不匹配，检查 `secret` 是否真填了、关键词是否出现在正文里；机器人约 20 条/分钟频控，插件按 HTTP 状态决定可重试性。

## 飞书群机器人 feishu-robot

向飞书群自定义机器人发文本或 interactive 卡片，元素顺序固定 markdown → img → action。

| 字段 | 必填 | 说明 |
|---|---|---|
| `webhook` | 是 | 机器人 Webhook 地址 |
| `secret` | 签名校验模式必填 | 签名密钥，`x-secret`；关键词/IP 白名单留空 |

`capabilities: [text, markdown, card]`，`permissions: {http, crypto: [hmac-sha256]}`，超时 5000ms；响应兼容新版 `{"code":0}` 与旧版 `{"StatusCode":0}`。

获取凭证：
1. 目标群 → 群设置 → 群机器人 → 添加机器人 →「自定义机器人」；
2. 填名称/描述，安全设置勾「签名校验」（或关键词 / IP 白名单）；
3. 复制 Webhook 地址，勾了签名校验的话同时复制签名密钥。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-feishu","provider_id":"feishu-robot","name":"飞书告警","config":{"webhook":"https://open.feishu.cn/open-apis/bot/v2/hook/xxx","secret":"xxx"}}'
```

验证与常见错误：卡片渲染要求 `payload.markdown` / `payload.card` 存在，或 `msg.format` 为 `markdown`/`card`——只给 `content` 就是纯文本；签名错时 `code` 非 0（签名校验失败），不可重试，核对 `secret` 后重试一次即可确认。

## 企业微信群机器人 wecom-robot

向企微群机器人 Webhook 发文本或 markdown。企微 markdown 不支持图片语法，`card.image` 降级为 `[图片](url)` 链接。

| 字段 | 必填 | 说明 |
|---|---|---|
| `webhook` | 是 | 形如 `https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxx` |

`capabilities: [text, markdown]`（没有 card），`permissions: {http}`，超时 5000ms。判定不变：`status == 200 && errcode == 0` 成功，`status >= 500 || status == 429` 可重试。

获取凭证：
1. 目标企微群 → 右上角「…」→ 群机器人 → 添加机器人；
2. 新创建一个机器人，填名称/头像；
3. 复制 Webhook 地址（含 `key`）；关键词 / IP 白名单在机器人详情里配置。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-wecom","provider_id":"wecom-robot","name":"企微告警","config":{"webhook":"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxx"}}'
```

验证与常见错误：发 `format: card` 不会失败——只会降级成链接，这是设计行为；`errcode != 0` 通常是 `key` 错或安全设置不满足，不可重试。

## 邮件 email

通过 SMTP 发通知邮件，同时产出 HTML 正文与 text/plain 回退（multipart/alternative）。

| 字段 | 必填 | 说明 |
|---|---|---|
| `host` | 是 | SMTP 服务器，如 `smtp.example.com` |
| `port` | 是 | 端口（number）：465 隐式 TLS，587/25 明文 + STARTTLS |
| `username` | 否 | PLAIN 认证用户名；留空表示不认证 |
| `password` | 否 | 认证密码，`x-secret` |
| `from` | 是 | 发件人地址 |
| `tls` | 否 | `auto` / `none` / `starttls` / `tls`，默认 `auto`（465→隐式 TLS，其余→STARTTLS） |

`capabilities: [text, markdown, attachment]`，`permissions: {smtp, render}`（不引入 http/crypto），超时 15000ms。收件人取 `msg.targets`（多收件人，取各 `id`）→ 回退 `msg.target`；消息没带 targets 时用平台级可选键 `default_target` 兜底，试发同样适用。

获取凭证（菜单名以各服务商控制台为准）：
1. 邮箱服务商控制台开启 SMTP 服务，生成「授权码 / 专用密码」（多数不允许直接用登录密码）；
2. 记下服务器与端口：465 多为隐式 TLS，587/25 用 STARTTLS——别去猜，`tls` 留 `auto` 会按端口自动选；`from` 与认证账号保持一致，否则容易被判垃圾邮件。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-email","provider_id":"email","name":"值班邮件","config":{"host":"smtp.example.com","port":587,"username":"bot@example.com","password":"***","from":"bot@example.com","tls":"starttls","default_target":"oncall@example.com"}}'
```

验证与常见错误：收件人取请求体 `target` → 渠道 `default_target`，两者都没有会直接报「收件人为空」（不发信，也不重试）——这也是管理台试发最常撞到的一条；**TLS 模式错**是最常见的失败：465 配 `starttls` 往往在问候（220）前被断开，报 `smtp: 建立会话 …: EOF`；587/25 配 `tls` 则是 TLS 握手失败。不想记映射就把 `tls` 设成 `auto`，插件与宿主都会按端口推断，并在错误文本里给出提示；SMTP 配置/认证/收件人错误基本不可重试，网络瞬时错误当前也按不可重试处理（保守）。

## 通用短信 sms-generic

带 HMAC-SHA256 签名调 HTTP 短信接口发文本。**协议细节是示例**：接真实网关前按其文档改 `send.js` 的参数表与签名串拼接规则。

| 字段 | 必填 | 说明 |
|---|---|---|
| `endpoint` | 是 | 短信网关 HTTP(S) 接口地址 |
| `app_key` | 是 | 应用标识，参与签名 |
| `app_secret` | 是 | 应用密钥，`x-secret`，HMAC 的 key |
| `sign_name` | 否 | 短信签名/通道名；示例参数表预留未用 |

`capabilities: [text]`，`permissions: {http, crypto: [hmac-sha256], render}`，超时 5000ms。示例签名：`sign = HMAC-SHA256(app_secret, app_key + timestamp + phone + content)`，hex 小写 64 字符，`timestamp` 为 RFC3339 串。

获取凭证：短信服务商控制台 → 创建应用/子账号 → 拿 `app_key` 与 `app_secret` → 报备签名与模板 → 读接口文档确认签名串规则。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-sms","provider_id":"sms-generic","name":"短信告警","config":{"endpoint":"https://sms.example.com/send","app_key":"ak","app_secret":"***","sign_name":"Herald"}}'
```

验证与常见错误：收件人取请求体 `target` → 渠道 `default_target`，都没有时手机号为空、网关必然拒收；成功判定是 `resp.json.code == 0`，`external_id` 取 `resp.json.biz_id`；**签名不对**最常见且各家差异大（参数排序、空值剔除、时间戳到秒、base64 而非 hex）——改 `send.js` 的拼接规则，别改平台。

## QQ 机器人 qq-bot

向 QQ 群（`group_openid`）发文本主动消息（官方 API v2）。

| 字段 | 必填 | 说明 |
|---|---|---|
| `app_id` | 是 | 机器人应用 AppID |
| `client_secret` | 是 | 应用密钥，`x-secret`，用于换 token |
| `access_token` | 否 | 直接给 token 则跳过换取，`x-secret` |
| `api_base` | 否 | API 基地址，默认 `https://api.bot.qq.com` |

`capabilities: [text]`，`permissions: {http, render, hosts: ["api.bot.qq.com"]}`，超时 5000ms。两步发送：`POST {api_base}/app/getAppAccessToken` 换 token（配了 `access_token` 则跳过）→ `POST {api_base}/v2/groups/{group_openid}/messages`。

获取凭证：
1. 进 QQ 开放平台（`q.qq.com`）创建机器人应用，在应用详情拿 AppID 与 AppSecret（即 `client_secret`）；
2. 配置沙箱/正式环境，把机器人加到目标群，取该群的 `group_openid` 作为消息目标（`target`）。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-qq","provider_id":"qq-bot","name":"QQ 群","config":{"app_id":"102xxxxx","client_secret":"***"}}'
```

验证与常见错误：`err_code=40034100` = 主动消息超频（60 次/分钟），可重试；`err_code=40054003` = 机器人不在群，不可重试；`hosts` 只放行 `api.bot.qq.com`，用 `api_base` 指向本地假服务会被白名单挡住（改测试副本或部署侧白名单）。

## Webhook webhook

把消息渲染成 JSON 信封发到任意 HTTP(S) 端点——declarative 的最小型实现，大多数自定义协议可以直接用。

| 字段 | 必填 | 说明 |
|---|---|---|
| `endpoint` | 是 | 接收消息的 HTTP(S) 端点 |
| `method` | 否 | `GET`/`POST`/`PUT`/`PATCH`/`DELETE`，默认 `POST` |
| `auth` | 否 | 写入 `Authorization` 头的值（如 `Bearer xxx`），`x-secret`；留空不发该头 |
| `headers` | 否 | 附加请求头（object，键值均为字符串），同名时以内置头为准 |
| `timeout_ms` | 否 | 单次请求超时，只能小于插件上限 10000ms |

`capabilities: [text]`（透传通道不渲染，能力表只列 text），`permissions: {http}`，超时上限 10000ms。请求体是信封 `{"id","target","payload","variables"}`；`2xx` 成功，`status >= 500 || status == 429` 可重试。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-hook","provider_id":"webhook","name":"自建网关","config":{"endpoint":"https://example.com/hook","method":"POST","auth":"Bearer xxx","timeout_ms":5000}}'
```

验证与常见错误：试发报告里的 body 是插件渲染出的真实 JSON，复制去 `curl` 你的端点即可复现；成功但平台记失败 → 你的端点返回了非 `2xx`；`endpoint` 渲染为空会直接报 `渲染 request.url: 结果为空`。

## MQTT 通用发布 mqtt-generic

把通知发布成一条 MQTT 消息。**只发布**（outbound）：收 MQTT 消息请用工作流的 MQTT 触发器。

| 字段 | 必填 | 说明 |
|---|---|---|
| `broker` | 二选一 | `host[:port]`，可带 `tcp://` / `ssl://` 前缀（ssl/tls/mqtts 前缀隐含 TLS） |
| `host` / `port` | 二选一 | 显式主机与端口，`host` 优先于 `broker` 的解析结果 |
| `client_id` | 否 | 留空由平台生成稳定随机 id（同渠道复用长连接） |
| `username` / `password` | 否 | 鉴权；`password` 为 `x-secret` |
| `tls` | 否 | `true` = MQTT over TLS，默认 `false`；端口缺省 8883（TLS）/ 1883（明文） |
| `topic_template` | 否 | topic 模板（text/template），可用 `msg.target` 等变量，如 `push/` 前缀加目标；留空直接用 `msg.target` |
| `qos` | 否 | `0` 或 `1`（QoS2 不支持），默认 0 |
| `retain` | 否 | 保留消息，默认 false |
| `payload_template` | 否 | payload 模板；留空发信封 `{id,target,format,payload,attachments}` |

`capabilities: [text]`，`permissions: {mqtt, render}`，超时上限 10000ms。成功 `external_id: "<topic>/<qos>"`；错误文案含 `鉴权失败`/`topic 非法`/`QoS` → 不可重试，连接/超时/断线/PUBACK 超时 → 可重试。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-mqtt","provider_id":"mqtt-generic","name":"设备总线","config":{"broker":"ssl://mqtt.example.com:8883","username":"herald","password":"***","tls":true,"topic_template":"push/{{ .msg.target }}","qos":1}}'
```

验证与常见错误：未配 `topic_template` 时 `target` 直接当 topic，订阅端应立刻收到一条；`broker` 简写不支持 IPv6 字面量（改用 `host`/`port`）；topic 为空或非法不可重试。

## SSE 订阅流 stream-sse

hosted 渠道：客户程序 `GET /sse/{channel_id}` 订阅，收实时通知（典型：产品站内信）。

| 字段 | 必填 | 说明 |
|---|---|---|
| `token` | 否 | 渠道级连接令牌，`x-secret`；留空 = 不鉴权（公开渠道，慎用） |
| `require_online` | 否 | `true` 时无人在线 = 投递失败（不可重试，进死信），默认 false |
| `envelope_template` | 否 | 覆盖信封模板（Go template，上下文 `.msg`/`.config`） |

`runtime: hosted`、`mode: hosted`、`capabilities: [text, markdown, card]`、无出站权限。传输由内核负责：`event: message` + `data:` 为 JSON 信封，15s 注释心跳，`retry: 5000` 让 EventSource 自动重连。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-sse","provider_id":"stream-sse","name":"站内信","config":{"token":"s3cret","require_online":false}}'
curl -N "$BASE/sse/ch-sse?token=s3cret"   # 订阅端
```

验证与常见错误：`POST /v1/admin/channels/ch-sse/test` 的报告会列在线/失败会话数与逐会话明细；**无人在线**是最常见的"失败"（`require_online: true` 时进死信），不想这样就把 `require_online` 关掉；端点路径必须与渠道 id 一致（渠道 id 会被注入配置的 `channel` 键）。

## WebSocket 订阅流 stream-ws

hosted 渠道：客户程序 `GET /ws/{channel_id}` 建立 WebSocket 收实时通知。字段与流语义同 SSE——`token`（`x-secret`）、`require_online`（默认 false）、`envelope_template`；差异在传输：文本帧每帧一个 JSON 信封，30s ping/pong，每会话发送缓冲 64 条、满即断开该会话。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"id":"ch-ws","provider_id":"stream-ws","name":"实时看板","config":{"token":"s3cret","require_online":true}}'
```

验证与常见错误：`GET /v1/admin/channels/ch-ws/health` 的 `online` 就是当前在线会话数；客户端不读消息导致缓冲满 → 该会话被断开（设计行为，`failed` 计数但不影响其他会话）；多实例部署时在线表是内存态，客户端可能连在别的实例（需 sticky 或后续 Redis 广播）。

## 相关

- [插件体系总览](/plugins/)：runtime 选型、权限模型、签名与信任链
- [开发自己的插件](/plugins/development)：照着官方插件写一个新的
- [消息格式规范](/reference/message-format)：`payload` 规范形状与降级矩阵
