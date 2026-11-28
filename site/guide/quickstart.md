---
title: 5 分钟快速开始
description: 三步跑通 Herald：起服务、拿 token、发一条通知并查到投递结果。详细的发送说明见「调用 API 发送消息」。
---

# 5 分钟快速开始

> 目标只有一个：**把服务跑起来，发出第一条通知，并查到它到底发出去了没有。**
> 只讲最短路径；字段、多语言示例、幂等与回调都在[调用 API 发送消息](/guide/sending)。

## 前置条件

- Go 1.27+；
- PostgreSQL 9.5+（或 MySQL ≥ 8.0）；
- 一个能收 HTTP 请求的地址（可选，用来验证 webhook 渠道）。

## 第 1 步：起服务

```bash
createdb herald
cp config.example.toml config.toml
```

改 `config.toml` 里的两行：

```toml
[db]
driver = "postgres"
dsn = "postgres://postgres:@127.0.0.1:5432/herald?sslmode=disable"
```

启动（表结构自动迁移，官方插件自动加载）：

```bash
go run ./cmd/herald
```

看到 `Herald 已启动` 就够了。控制台：<http://127.0.0.1:8080> ，初始账号 `admin / 123456`（首次登录强制改密）。

## 第 2 步：拿一个 token

```bash
BASE=http://127.0.0.1:8080
TOKEN=$(curl -sS -X POST "$BASE/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
echo "$TOKEN"
```

若返回 `must_change_password: true`，先改密再继续：

```bash
curl -sS -X POST "$BASE/v1/auth/change-password" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"old_password":"123456","new_password":"your-new-password"}'
```

## 第 3 步：建一个渠道 + 一条路由

```bash
# 渠道：官方 webhook 插件，把消息 POST 到任意 HTTP 端点
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"ch-demo","provider_id":"webhook","name":"演示渠道",
       "config":{"endpoint":"https://example.com/hook"}}'

# 路由：默认 fanout，把消息发给上面这个渠道
curl -sS -X POST "$BASE/v1/admin/routes" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"r-demo","name":"演示路由","channel_ids":["ch-demo"]}'
```

## 第 4 步：发一条通知

```bash
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-demo","idempotency_key":"demo-1",
       "payload":{"title":"hello Herald","content":"第一条通知"}}'
```

```json
{ "message_id": "msg_01J…", "status": "queued", "created": true }
```

`202` 只代表**已经可靠入队**，不代表对方已收到。

## 第 5 步：查它到底发出去了没有

```bash
curl -sS "$BASE/v1/messages/msg_01J…" -H "Authorization: Bearer $TOKEN"
```

重点看 `deliveries`：每个渠道一条，带 `status`、`attempts`、`last_error`、`external_id`。投递成功就是 `succeeded`；失败会显示原因并按退避重试。

也可以在控制台 `/#/runs` 页面点开这条消息看同样的内容。

## 就这些

你已经跑通了最小闭环。接下来按需要深入：

| 想做的事 | 去哪 |
|---|---|
| 完整字段、curl/Python/Go/Java/JS 示例、幂等、回调 | [调用 API 发送消息](/guide/sending) |
| 配真实渠道（钉钉/飞书/邮件/短信） | [接入一个渠道](/tutorials/channels) |
| 失败自动改发其他渠道、夜间免打扰 | [路由与投递策略](/tutorials/routing) |
| 按优先级分流、循环、定时 | [写出第一个工作流](/tutorials/workflow-basics) |

## 卡住了

| 现象 | 原因 |
|---|---|
| 启动报 `db.dsn` 缺失 | 没找到配置文件：在仓库根目录执行，或 `--config` 指绝对路径 |
| 登录返回 `must_change_password` 错误 | 初始密码未改，先调 `change-password` |
| `notify` 返回 `路由不存在` | 路由 ID 拼错，或路由被禁用（`GET /v1/admin/routes` 核对） |
| 投递一直 `pending` | 对端不可达，看 `deliveries[].last_error` 与重试时间 |
| 渠道列表是空的 | 插件目录不对：默认 `./plugins`，从仓库根目录启动 |
