# 对接方接入指南（发送消息）

> **本文读者**：只往 Herald 发消息、收结果的业务对接方；
> 读完能用 API Key 完成发送、结果回调、查询与重放，不需要了解管理端。
> 管理端全部 53 个端点（渠道/路由/插件/运维）见 [api.md](api.md)；
> payload 规范与各渠道降级规则见 [message-format.md](message-format.md)。

## 五分钟接入

**1. 拿密钥**：管理台 →「账号与密钥」→ 创建 API Key（`pk_` 开头，**明文只显示一次**，存好）。

**2. 发一条消息**：

```bash
curl -X POST "http://127.0.0.1:8080/v1/notify" \
  -H "Authorization: Bearer pk_xxxxxxxx" \
  -H "Content-Type: application/json" \
  -d '{
    "route_id": "ops-alert",
    "payload": { "title": "磁盘告警", "content": "主机 db-01 磁盘使用率 92%" }
  }'
```

**3. 知道发没发成**：通知是异步的（返回 202 只代表"收到"），推荐加一个 `callback_url`——
每条投递到终态时平台会 **POST 结果给你**（见下文「结果回调」）。

---

## 认证

所有请求带请求头（API Key / 会话 token / 主密钥三种凭据，对接方用 API Key）：

```
Authorization: Bearer pk_xxxxxxxx
```

---

## 发送消息 `POST /v1/notify`

### 字段表（加粗为常用）

| 字段 | 类型 | 说明 |
|---|---|---|
| **`route_id`** | string | **必填**。路由 ID（决定发到哪些渠道、走什么策略/工作流，由平台方配置） |
| **`payload`** | object | **必填**。消息内容，常用键：`title`（标题）、`content`（纯文本，**建议永远带上**，低能力渠道的兜底）、`markdown`（富文本）、`card`（`{image, link}`） |
| **`idempotency_key`** | string | 防重：同 key（同 `app_id` 下）只发一条，重复调用返回原消息 |
| `app_id` | string | 幂等键作用域（多系统对接时各自填自己的，缺省 `"_"`） |
| `format` | string | 消息形态：`text` \| `markdown` \| `card` \| `custom`，驱动渠道渲染与降级 |
| `targets` | array | 收件人 `[{kind, id}]`（如邮件收件人、手机号），不填用路由/渠道默认 |
| `attachments` | array | 附件引用 `[{type: image\|audio\|video\|file\|link, url, name?}]`（只传 URL 不传文件） |
| `variables` | object | 模板变量（渠道配置了模板时用） |
| `metadata` | object | 你自己的标签（追踪号/租户/计费），平台不渲染只透传 |
| `params` | object | 工作流控制参数（覆盖同名 payload 派生值） |
| **`callback_url`** | string | **结果回调地址**（http/https）：每条投递到终态时 POST 结果给你 |
| `callback_events` | array | 订阅哪些事件：`delivery.succeeded` / `delivery.dead` / `all`（缺省全订） |
| **`ttl`** | string | 有效期（如 `1h`、`30m`）：到期未投递按失败落账，不再发送 |
| **`schedule_at`** | string | 定时发送（RFC3339，如 `2026-11-27T09:00:00+08:00`） |
| `priority` | string | `low` \| `normal` \| `high` \| `urgent`（缺省 normal） |
| `dry_run` | bool | **预演不发送**：校验+展开+预览将投递的渠道，零写入 |

### 响应

| 情况 | 状态码 | 响应 |
|---|---|---|
| 已受理 | 202 | `{"message_id":"msg_…","status":"queued","created":true}` |
| 幂等命中 / 去重窗口命中 | 200 | `{"message_id":"msg_…","created":false}`（不会重复发送） |
| dry_run 预演 | 200 | `{"dry_run":true,"preview":{…渠道/定时/提示…}}` |
| 参数错 / 路由不存在 | 400 | `{"error":"原因"}` |
| 未鉴权 | 401 | `{"error":"未登录或凭据无效"}` |

---

## 批量发送 `POST /v1/notify/batch`

一次提交多条消息（**≤100 条/次**）：`messages[]` 里**每条与 `POST /v1/notify` 的 body 同形**
（字段语义、校验、幂等/去重/策略完全一致，逐条独立生效）。

```bash
curl -X POST "http://127.0.0.1:8080/v1/notify/batch" \
  -H "Authorization: Bearer pk_xxxxxxxx" \
  -H "Content-Type: application/json" \
  -d '{
    "messages": [
      { "route_id": "ops-alert", "payload": { "title": "告警 A", "content": "…" } },
      { "route_id": "ops-alert", "idempotency_key": "job-42",
        "payload": { "title": "告警 B", "content": "…" } }
    ]
  }'
```

响应**恒为 200**（207 Multi-Status 语义用「200 + 逐条结果」表达）：

```json
{ "results": [
  { "index": 0, "message_id": "msg_001a…", "created": true,  "deduped": false, "error": null },
  { "index": 1, "message_id": "",         "created": false, "deduped": false, "error": "route_id 必填" }
] }
```

| 字段 | 说明 |
|---|---|
| `index` | 与请求 `messages[]` 下标一一对应（按请求顺序返回） |
| `message_id` | 成功 / 幂等命中 / 去重命中时为对应消息 ID（去重命中 = 首条消息）；失败为空 |
| `created` | true = 新消息已入队；false = 幂等/去重命中或该条失败 |
| `deduped` | true = 被去重窗口抑制（不会重复发送） |
| `error` | 该条失败的中文原因；成功为 `null` |

**部分成功语义**：单条坏字段、路由不存在等只影响**该条**（`error` 非空），
其余条目照常入队——不要因为一个 `error` 重发整批（成功的条已受理）。
请求级错误才整体 400：`messages` 缺失/为空、超过 100 条、body 超 4 MB。

> 注意：`Idempotency-Key` 请求头**不适用于批量**（无法映射到多条），逐条用
> body 里的 `idempotency_key`；`dry_run` 逐条拒绝（预演请逐条走 `POST /v1/notify`）。

---

## 结果回调（推荐）

发消息时带 `callback_url`，**每条投递到达终态**（成功或死信）平台会 POST 一次：

```json
{
  "event": "delivery.succeeded",
  "at": "2026-11-26T18:36:56+08:00",
  "message_id": "msg_001a2176e051101ae832674",
  "message_status": "sent",
  "delivery_id": "out_001a2176e05c0062996d730",
  "channel_id": "ch-demo", "provider_id": "webhook",
  "success": true, "external_id": "req_123",
  "attempts": 1, "max_attempts": 5,
  "last_attempts": [{ "attempt": 1, "finished_at": "…", "ok": true }]
}
```

- `event`：`delivery.succeeded` / `delivery.dead`（死信时 `success:false`、`error` 带最后错误）；
- `last_attempts`：**每次尝试的时间与错误**（重试轨迹）；
- 请求头附 `X-Herald-Event`（事件名）与 `X-Herald-Message-Id`（消息 ID），便于按头分拣；
- 返回 2xx 即视为送达；平台最多尝试 3 次（指数退避，2s 起步、30s 封顶），最终失败仅记日志，
  不影响投递语义；
- 验签：全局设置键 `callback_secret` 非空时，请求头带
  `X-Herald-Signature: sha256=<hex(hmac_sha256(secret, body))>`，请校验后再处理
  （该键当前由运维直接写入设置表）。

### 手动查询（备选）

```bash
curl -H "Authorization: Bearer pk_xxx" "http://127.0.0.1:8080/v1/messages/msg_001a…"
```

返回消息全量明细：状态（`queued/sending/sent/partially_sent/failed`）、每个渠道的投递行、**每次尝试的错误**。

### 失败重放

```bash
curl -X POST -H "Authorization: Bearer pk_xxx" \
  "http://127.0.0.1:8080/v1/messages/msg_001a…/replay"
```

把该消息的死信投递重新入队（修复配置后再放）。

---

## 常见场景

### 富消息（markdown / 卡片 / 附件）

```json
{
  "route_id": "ops-alert",
  "format": "card",
  "payload": {
    "title": "发布完成",
    "content": "v1.2.0 已上线",
    "markdown": "## 发布完成\n- 版本: **v1.2.0**",
    "card": { "image": "https://…/chart.png", "link": "https://…/dashboard" }
  },
  "attachments": [{ "type": "image", "url": "https://…/chart.png", "name": "chart.png" }]
}
```

各渠道自动降级（短信只发 `content` 提纯、邮件转 HTML、钉钉 markdown……），保证 `content` 永远可读；
完整规范键、降级矩阵与 extras 约定见 [message-format.md](message-format.md)。

### 附件上传与引用（`/v1/assets`）

附件只传**引用**（URL），文件本体先传平台的附件资产库，再把返回的 URL 放进
`attachments`：

```bash
# 1) 上传文件（multipart，字段名 file；≤5MB；png/jpeg/gif/webp/pdf/txt）
curl -X POST "http://127.0.0.1:8080/v1/assets" \
  -H "Authorization: Bearer pk_xxxxxxxx" \
  -F "file=@chart.png"
# → 201 {"id":"ast_3fa2…","name":"chart.png","mime":"image/png","size":1234,
#        "url":"/v1/assets/ast_3fa2…","created_at":"…"}

# 2) 消息里引用（url 填 <部署域名> + 返回的 url）
```

```json
{
  "route_id": "ops-alert",
  "payload": { "title": "发布完成", "content": "v1.2.0 已上线" },
  "attachments": [
    { "type": "image", "url": "https://push.example.com/v1/assets/ast_3fa2…", "name": "chart.png" }
  ]
}
```

- **内容寻址**：id = `ast_` + 文件 SHA-256 前 32 hex；**同内容重复上传返回原条目**
  （200 而非 201，保留原名原时间）；
- **免鉴权公开读**：`GET /v1/assets/{id}` 不需要鉴权（给前端 `<img>` 直连用），
  内容不可变，响应带 `Cache-Control: public, max-age=31536000, immutable`；
- 上传需鉴权（API Key 即可）；类型白名单以**魔数嗅探**为准（改扩展名无效），
  白名单外 415、超 5MB 413；
- 管理：`GET /v1/admin/assets`（列表分页）、`DELETE /v1/admin/assets/{id}`。

### 定时 + 时效

```json
{ "route_id": "daily-report", "schedule_at": "2026-11-27T09:00:00+08:00",
  "ttl": "2h", "payload": { "title": "日报", "content": "…" } }
```

### 防重复提交

```json
{ "route_id": "order-notify", "app_id": "order-service",
  "idempotency_key": "order-20261126-001", "payload": { … } }
```

同 key 重复调用不会重复发送（返回原 `message_id`）。

### 发前预演（dry_run）

```json
{ "route_id": "ops-alert", "dry_run": true, "payload": { … } }
```

返回将投递的渠道清单、定时与提示（去重/免打扰/TTL），**不产生任何消息**。

### 站内信（前端实时接收）

平台提供 SSE/WS 订阅端点（渠道级 token，由平台方在渠道配置里发放）：

```js
// 浏览器收站内信
const es = new EventSource('https://push.example.com/sse/ch-inapp?token=xxx');
es.onmessage = (e) => renderInboxItem(JSON.parse(e.data));
// data: {id, title, content, format, attachments, sent_at}
```

WS：`new WebSocket('wss://…/ws/ch-inapp?token=xxx')`。断线自动重连（SSE）；仅在线投递，离线兜底请让平台方配工作流兜底链。

---

## 注意事项

| 项 | 说明 |
|---|---|
| 请求体上限 | 单条 `POST /v1/notify` 1 MB、批量 `POST /v1/notify/batch` 4 MB（超过 413） |
| 时间格式 | RFC3339（`2026-11-27T09:00:00+08:00`）；`ttl` 用 Go duration（`30m`/`1h`） |
| payload 兜底 | 永远带 `content` 纯文本——它是最弱渠道（短信/QQ）的救生圈 |
| 附件 | 只传 URL 引用；文件先传平台附件资产库 `POST /v1/assets`（或你自己的对象存储） |
| 幂等键作用域 | 同一 `app_id` 下唯一；不同系统请各自填 `app_id` |
| 异步语义 | 202 = 受理；结果以**回调**或 `GET /v1/messages/{id}` 为准 |
| 批量语义 | 批量响应恒 200，逐条看 `results[].error`；别因单条失败重发整批 |
| 错误格式 | 一律 `{"error":"中文原因"}`，对应状态码见上表 |

---

## 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [api.md](api.md) | 管理端全量 API（字段以该文为准） |
| [message-format.md](message-format.md) | payload 规范键、format、附件与降级矩阵 |
| [mcp.md](mcp.md) | AI 助手经 MCP 发送/查询（`notify_send` 等工具） |
| [plugin-development.md](plugin-development.md) | 平台方扩展新渠道（插件开发） |
| [configuration.md](configuration.md) | 服务部署与鉴权主密钥配置 |
| [security.md](security.md) | 安全说明 |
