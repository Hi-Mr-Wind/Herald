---
title: 接入概览
description: Base URL、鉴权、通用约定、端点分组速查，以及一次完整接入的四步与生产检查清单。
---

# 接入概览

> 业务方通常只需要两个端点：`POST /v1/notify` 发消息、`GET /v1/messages/{id}` 查结果。
> 这一页给你全局约定与地图；53 个端点的字段细节见[完整 API 参考](/api/reference)。

## Base URL 与版本

```text
http://127.0.0.1:8080/v1
```

- API 前缀 `/v1`，管理面在 `/v1/admin/*`；
- 控制台、REST API、MCP（`/mcp`）、`/metrics` 共用同一个端口；
- 版本演进通过 `apiVersion`（`herald/v1alpha1` → …）与新增端点完成，破坏性变更会升前缀。

## 鉴权

三种凭据，都是 `Authorization: Bearer <token>`：

| 凭据 | 获取方式 | 适合 |
|---|---|---|
| **会话 token** | `POST /v1/auth/login`（用户名密码） | 控制台、临时脚本 |
| **API Key** | `POST /v1/admin/api-keys`（明文只展示一次） | 业务系统长期调用 |
| **主密钥** | 配置 `auth.master_key` | 服务间调用、应急 |

```bash
TOKEN=$(curl -sS -X POST "$BASE/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
```

::: warning 首次登录必须改密
种子账号 `admin/123456` 首次登录返回 `must_change_password: true`，此时除改密外的管理 API 会被拒绝。先 `POST /v1/auth/change-password`。
:::

## 通用约定

| 约定 | 说明 |
|---|---|
| 请求/响应 | JSON（`Content-Type: application/json`）；上传附件用 `multipart/form-data` |
| 时间 | 一律 RFC 3339，如 `"2026-01-02T15:04:05+08:00"` |
| 时长 | Go 时长字符串：`"30s"` / `"5m"` / `"1h"`，也接受纳秒数值 |
| 错误体 | 所有非 2xx 统一 `{"error": "人类可读的原因"}` |
| 幂等 | `Idempotency-Key` 请求头或 body 的 `idempotency_key`，**body 优先**；作用域 `(app_id, idempotency_key)` |
| 分页 | 列表端点用 `page` / `limit`（或 `offset` / `limit`），响应带总数（以各端点为准备） |
| 删除 | 成功返回 `204`，无响应体 |

状态码语义：

| 码 | 含义 |
|---|---|
| 200 | 查询 / 更新 / 幂等命中 / dry_run |
| 201 | 创建成功 |
| 202 | 已入队（`POST /v1/notify`） |
| 204 | 删除成功 |
| 400 | 校验失败、路由不存在/禁用/缺渠道/缺插件、工作流校验失败 |
| 401 | 缺失 / 无效 / 过期 / 吊销的凭据 |
| 404 | 记录不存在 |
| 409 | ID 冲突、渠道仍被路由引用、插件版本冲突 |
| 500 | 存储或系统错误 |
| 503 | `/mcp` 在设置里被禁用 |

## 端点分组

| 分组 | 典型端点 | 说明 |
|---|---|---|
| [认证](#auth) | `POST /v1/auth/login`、`logout`、`change-password`；`/v1/admin/api-keys` | 会话与密钥 |
| [发送与查询](#notify) | `POST /v1/notify`、`/notify/batch`；`GET /v1/messages/{id}`、`POST …/replay` | 业务主路径 |
| [渠道](#channels) | `/v1/admin/channels`（增删改查）、`…/test`、`…/health` | 渠道实例与试发 |
| [路由与工作流](#routes) | `/v1/admin/routes`、`…/runs`、`…/dry-run`、`/v1/admin/runs/{id}`、`/v1/admin/workflow/validate`、`/v1/admin/workflows/generate` | 路由、运行、干跑、AI 生成 |
| [插件与市场](#plugins) | `/v1/admin/plugins`、`…/enable`、`…/disable`、`…/readme`；`/v1/admin/market/*` | 插件生命周期 |
| [资源与附件](#assets) | `POST /v1/assets`、`GET /v1/assets/{id}`、`/v1/admin/assets` | 引用式附件 |
| [运维与观测](#ops) | `/healthz`、`/metrics`、`/v1/admin/metrics/summary`、`/v1/admin/logs`、`/v1/admin/audit`、`/v1/admin/dead-letters`、`/v1/admin/settings` | 排障与配置 |

## 一次完整接入（四步）

```bash
BASE=http://127.0.0.1:8080
TOKEN=...   # 见上文

# 1) 建渠道
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"ch-ops","provider_id":"webhook","name":"运维 Webhook",
       "config":{"endpoint":"https://example.com/hook"}}'

# 2) 建路由（failover + 5 分钟去重）
curl -sS -X POST "$BASE/v1/admin/routes" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"r-ops","name":"运维告警","channel_ids":["ch-ops"],
       "strategy":{"type":"failover","dedup_window":"5m"}}'

# 3) 干跑预演（零写入，看会打给谁）
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-ops","dry_run":true,"payload":{"title":"hello"}}'

# 4) 真发 + 查回执
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-ops","idempotency_key":"alert-1","payload":{"title":"hello","content":"world"}}'

curl -sS "$BASE/v1/messages/msg_..." -H "Authorization: Bearer $TOKEN"
```

## 生产接入检查清单

- [ ] 用 **API Key** 而不是管理员会话（`POST /v1/admin/api-keys`，按应用签发，可吊销）；
- [ ] 发送必带 **幂等键**（订单号 / 事件 ID），网络重试直接重发；
- [ ] 需要结果时配 **`callback_url`**，并校验 `X-Herald-Signature`（配置了 `callback_secret` 时）；
- [ ] 为有时效的通知设 **`ttl`**，避免过期消息还在投递；
- [ ] 理解 **202 ≠ 送达**，监控要查消息终态或回调；
- [ ] 为每个业务域设 **`app_id`**，幂等域互不干扰；
- [ ] 429 / 503 要指数退避重试，4xx 不要盲目重试（见[错误与重试](/api/errors)）；
- [ ] 定期轮换 API Key，吊销不用的。

## 下一步

- 发消息的全部字段与五种语言客户端：[调用 API 发送消息](/guide/sending)`n- 53 个端点的字段与示例：[完整 API 参考](/api/reference)
- 错误码与重试姿势：[错误与重试](/api/errors)
- 五分钟上手：[发出第一条通知](/tutorials/first-notification)
