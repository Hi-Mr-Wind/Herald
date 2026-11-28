---
title: 发出第一条通知
description: 只用 curl 走完登录、建渠道、建路由、发消息、查投递与结果回调，并说清 202 与幂等键各自保证什么。
---

# 发出第一条通知

> 目标：不打开控制台，用 API 把一条消息从「入队」走到「终态」，并用回调收到结果。
> 前置：Herald 已在 `http://127.0.0.1:8080` 跑起来（见[快速开始](/guide/quickstart)）；本机有 `curl` 与 Node（只在第 2 步起接收端时用到）。

## 1. 登录，拿到会话 token

```bash
BASE=http://127.0.0.1:8080
TOKEN=$(curl -sS -X POST "$BASE/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
echo "$TOKEN"
```

```json
{ "token": "9f8e…（64 位十六进制）", "username": "admin", "must_change_password": true }
```

`must_change_password` 为 `true` 时先改密（改密会作废当前会话，改完重新登录）：

```bash
curl -sS -X POST "$BASE/v1/auth/change-password" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"old_password":"123456","new_password":"herald-2026"}'
```

::: tip PowerShell
`$TOKEN = (Invoke-RestMethod -Method Post -Uri "$BASE/v1/auth/login" -ContentType 'application/json' -Body '{"username":"admin","password":"123456"}').token`
:::

**你应该看到**：`echo "$TOKEN"` 打印 64 位十六进制串；接下来任何管理 API 都不返回 `401`。

## 2. 起一个本机接收端

后面的 webhook 投递和结果回调都发到它，方便你直接看到平台「真的发出去了」。

```js
// hook.js —— node hook.js
const http = require('http');
http.createServer((req, res) => {
  let body = '';
  req.on('data', (c) => (body += c));
  req.on('end', () => {
    console.log(`[${req.url}]`, body.slice(0, 160));
    res.writeHead(204).end(); // 2xx 即视为送达
  });
}).listen(3000, '127.0.0.1', () => console.log('listening on :3000'));
```

## 3. 建渠道

渠道 = 插件 + 一份配置。这里用官方声明式插件 `webhook`，把 JSON 信封 POST 到上面那个接收端。

```bash
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "id": "ch-demo",
    "provider_id": "webhook",
    "name": "本机接收端",
    "config": { "endpoint": "http://127.0.0.1:3000/hook", "method": "POST", "timeout_ms": 3000 }
  }'
```

响应就是渠道对象（201）：`id` / `provider_id` / `name` / `config` / `enabled` / `version` / `created_at` / `updated_at`。

## 4. 建路由

路由 = 一组渠道 + 投递策略。不写策略时默认 `fanout`（全部发一遍）。

```bash
curl -sS -X POST "$BASE/v1/admin/routes" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{ "id": "r-demo", "name": "演示路由", "channel_ids": ["ch-demo"] }'
```

## 5. 发一条消息

```bash
curl -sS -i -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "route_id": "r-demo",
    "app_id": "tutorial",
    "idempotency_key": "first-1",
    "payload": { "title": "hello Herald", "content": "第一条通知" }
  }'
```

响应状态 `202 Accepted`：

```json
{ "message_id": "msg_01J…", "status": "queued", "created": true }
```

**202 的确切含义**：消息已写入 outbox（与业务写入同事务的待投递表），**这一刻还没有发给任何人**。之后由 worker 认领、调用插件、按重试策略推进。所以「发成功了吗」这个问题，只能靠投递记录或回调回答——这也是[核心概念](/guide/concepts)里那条「202 不等于已送达」。

## 6. 用同一个幂等键再发一次

```bash
curl -sS -i -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-demo","app_id":"tutorial","idempotency_key":"first-1","payload":{"title":"重复提交"}}'
```

返回 `200`（不是 `202`），响应体是 `{"message_id":"msg_01J…","created":false}`：ID 与第一次相同，也没有产生任何新投递。

幂等键的作用域是 `app_id × idempotency_key`，不传 `app_id` 时缺省为 `_`。它保护的是「上游超时后重发」这类场景：把订单号、事件 ID 这类稳定值放进键里，重发永远安全。它**不**保护接收方：平台是至少一次投递，对端仍可能收到重复消息。

## 7. 读这条消息的投递明细

```bash
curl -sS "$BASE/v1/messages/msg_01J…" -H "Authorization: Bearer $TOKEN"
```

```json
{
  "id": "msg_01J…",
  "route_id": "r-demo",
  "idempotency_key": "first-1",
  "priority": "normal",
  "status": "sent",
  "created_at": "2026-11-28T16:40:00+08:00",
  "updated_at": "2026-11-28T16:40:01+08:00",
  "deliveries": [
    {
      "id": "out_01J…", "channel_id": "ch-demo", "provider_id": "webhook",
      "plugin_version": "0.1.0", "status": "succeeded",
      "attempts": 1, "max_attempts": 5,
      "next_attempt_at": "2026-11-28T16:40:00+08:00",
      "attempt_logs": [{ "attempt": 1, "started_at": "…", "finished_at": "…", "ok": true, "retryable": false }]
    }
  ]
}
```

读 `deliveries` 的四个要点：

| 看什么 | 含义 |
|---|---|
| `status` | `pending` 待投 / `waiting` 未激活（failover 后备）或被挂起（免打扰、聚合）/ `leased` 已被 worker 认领 / `succeeded` / `dead` 死信 / `suppressed` 被策略抑制 |
| `attempts` / `max_attempts` | 已经试了几次、上限几次（缺省 5） |
| `next_attempt_at` | 重试中的 `pending` 行在这里给出下次时刻——没有单独的 `retrying` 状态 |
| `last_error` / `attempt_logs` | 最近一次错误、每次尝试的成败与可重试判定 |

webhook 没配 `default_target` 时 `target` 字段整体省略；对端没返回业务 ID 时 `external_id` 也省略。

**你应该看到**：`status` 从 `queued` 变成 `sent`（多等一秒再查），`deliveries` 恰好一行且 `succeeded`。

## 8. 配结果回调

再发一条，这次带 `callback_url`。每条投递到达终态（成功或死信）时平台会 POST 一次。

```bash
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "route_id": "r-demo",
    "idempotency_key": "first-2",
    "callback_url": "http://127.0.0.1:3000/callback",
    "callback_events": ["delivery.succeeded", "delivery.dead"],
    "payload": { "title": "带回调的通知", "content": "看接收端输出" }
  }'
```

接收端会打印类似内容（`X-Herald-Event` / `X-Herald-Message-Id` 也一并带上）：

```json
{
  "event": "delivery.succeeded",
  "at": "2026-11-28T16:41:12+08:00",
  "message_id": "msg_01J…",
  "message_status": "sent",
  "delivery_id": "out_01J…",
  "channel_id": "ch-demo", "provider_id": "webhook",
  "success": true, "attempts": 1, "max_attempts": 5
}
```

三条必须知道的边界：

- 返回任意 2xx 视为送达；平台最多追 3 次（指数退避，2 秒起步、30 秒封顶），最终失败只记日志，**不影响投递结论**；
- 死信事件是 `delivery.dead`，此时 `success` 为 `false` 且带 `error`；
- 全局设置 `callback_secret` 非空时，请求头带 `X-Herald-Signature: sha256=…`（HMAC-SHA256，签名对象是原始 body），线上务必校验。

## 你应该看到（核对清单）

| 检查项 | 期望 |
|---|---|
| 登录 | `token` 非空，后续请求无 `401` |
| 建渠道 | `201`，`version` 为 `1` |
| 建路由 | `201`，`channel_ids` 含 `ch-demo` |
| 首次发送 | `202`，`created: true` |
| 重发 | `200`，`created: false`，`message_id` 与首次相同 |
| 消息详情 | `status: sent`，一条 `succeeded` 投递，`attempts: 1` |
| 接收端 | 两条 POST 日志：`/hook`（投递）与 `/callback`（回调） |

## 如果卡住了

1. `notify` 返回 `400 {"error":"路由 … 不存在"}`：路由 ID 拼错或路由被禁用，`GET /v1/admin/routes` 核对。
2. 投递一直 `pending` 且 `attempts` 不涨：worker 没起来，看启动日志里有没有 worker 报错。
3. 投递 `dead` 且 `last_error` 是连接被拒：接收端没在跑，或 `config.endpoint` 写成了容器内看不到的地址。
4. 回调没到但消息 `sent`：检查 `callback_url` 是否被平台主机访问得到（`127.0.0.1` 只在同机部署时有效）。

更多手段见[排障：干跑、运行记录与死信](/tutorials/observability)。

## 下一步

- 换成真实渠道：[接入一个渠道](/tutorials/channels)
- 换一种投递策略：[路由与投递策略](/tutorials/routing)
- 所有字段与错误码：[完整 API 参考](/api/reference)
