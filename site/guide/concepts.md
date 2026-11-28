---
title: 核心概念
description: 用七个抽象（Message、Target、Pipeline、Policy、Channel、Provider、Delivery）建立 Herald 的完整心智模型。
---

# 核心概念

> 读完这页，你应该能画出从 `POST /v1/notify` 到对方收到消息的完整链路，并说清每个概念各管什么、改它会影响什么。

## 全景

```mermaid
flowchart TD
    B["业务系统"] -->|"POST /v1/notify<br/>route_id + payload"| N["接入层"]
    N --> M["Message<br/>消息信封"]
    M --> P["Pipeline<br/>（路由 = 退化管道）"]
    P --> Y["Policy<br/>决定发给谁、什么时候发"]
    Y --> C["Channel<br/>渠道实例：插件 + 凭证"]
    C --> V["Provider<br/>协议插件：怎么发"]
    Y --> O[("outbox<br/>待投递任务")]
    O --> W["worker"]
    W --> V
    V --> D["Delivery<br/>每次尝试的记录"]
    D --> R["回调 / 查询 / 死信"]
```

## Message：一次通知请求

消息是**不可变的信封**，业务方唯一的输入。

| 字段 | 说明 |
|---|---|
| `route_id` | 必填。往哪条路由发 |
| `payload` | 结构化负载，规范键 `title` / `content` / `markdown` / `card` / `attachments` |
| `format` | `text`（默认）/ `markdown` / `card` / `custom`，用于匹配渠道能力 |
| `targets` | 接收方数组，优先级高于渠道的默认接收方 |
| `variables` | 字符串键值对，供策略表达式与模板使用 |
| `metadata` | 追踪/计费标签，**不参与渲染**，原样存档 |
| `priority` | `low` / `normal` / `high` / `urgent`，可驱动策略分流 |
| `idempotency_key` | 幂等键，与 `app_id` 组成联合唯一 |
| `ttl` | 有效期；到期仍未投递的任务按失败落账 |
| `schedule_at` | 定时投递，与策略的 `delay`/`quiet_hours` 取较晚者 |
| `callback_url` | 每条投递到终态时 POST 回调 |

消息状态机：

```text
queued → sending → sent | partially_sent | failed
```

`partially_sent` 是 `fanout` 场景的常态：3 个渠道成功 1 个失败。

## Target：接收方

接收方与渠道**解耦**：同一条消息可以发给钉钉群、手机号、邮箱，靠 `Target.Kind` 区分：

| kind | 含义 | 例子 |
|---|---|---|
| `user` | 平台内的用户标识 | `user-42` |
| `phone` | 手机号 | `13800000000` |
| `email` | 邮箱 | `ops@example.com` |
| `chat_id` | 群/会话 ID | `cid_xxx` |
| `group` | 群组 | `ops-team` |
| `raw` | 插件自定义 | `{"topic":"alerts/x"}` 的字符串形式 |

消息没带 `targets` 时，用渠道上配置的 `default_target`。这让你可以"渠道 = 一个固定的接收方"，业务侧完全不用关心收件人。

## Pipeline：管道（路由是它的退化形态）

管道是编排层：节点 + 边，描述"先做什么、再做什么、失败了走哪条边"。

一个最简单的工作流只有两个节点：

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "c1", "type": "condition", "with": { "expr": "priority == 'urgent'" } },
    { "id": "s1", "type": "send", "with": { "channel": "ch-sms" } },
    { "id": "s2", "type": "send", "with": { "channel": "ch-dingtalk" } }
  ],
  "edges": [
    { "from": "c1", "to": "s1", "when": "true" },
    { "from": "c1", "to": "s2", "when": "false" }
  ]
}
```

**关键约定**：普通路由（只有 `channel_ids` + `strategy`）在引擎里会被当作"只有一个 `send` 节点的退化管道"执行。所以 `route_id` 对业务方永远是同一个入口，简单路由和复杂工作流的差别只体现在路由配置里。

工作流的完整模型见[工作流总览](/workflow/)。

## Policy：怎么发

策略回答四个问题：

1. **发给谁**：`fanout`（全发）/ `failover`（按顺序备选）/ `weighted`（按权重选一个）/ `canary`（灰度）/ `quorum`（k 个成功即成功）/ `conditional`（表达式选）；
2. **什么时候发**：`delay`、`schedule_at`、`quiet_hours`；
3. **要不要去重**：`dedup_window` + `dedup_key_expr`；
4. **失败怎么办**：由队列的重试/死信机制兜底，策略不重复定义。

策略在**入队时固化快照**。改路由不影响已经入队的消息——这是排障时最常见的困惑来源，也是最容易做对的地方。

## Channel：渠道实例

渠道 = 一个插件 + 一份配置 + 可选的默认接收方。

```json
{
  "id": "ch-dingtalk-ops",
  "provider_id": "dingtalk-robot",
  "name": "运维群",
  "config": {
    "webhook": "https://oapi.dingtalk.com/robot/send?access_token=…",
    "secret": "SEC…"
  },
  "enabled": true
}
```

要点：

- `config` 的形状由插件的 `config.schema.json` 决定，控制台据此**自动生成表单**；
- schema 里标了 `x-secret: true` 的字段会被控制台按密码框渲染，插件试发报告与日志里自动打码；但**渠道详情 API 会原样返回 `config`**，请把它当敏感数据对待（用 API Key 控制访问、不要把渠道列表接口暴露给前端）；
- `config` 里还可以放平台级可选键：`default_target`（默认接收方）、`rate_per_sec` / `rate_burst`（限流）、`breaker_failures` / `breaker_cooldown_s`（熔断），插件不感知这些键；
- 渠道有 `version`，每次更新 +1；
- 渠道可单独试发：`POST /v1/admin/channels/{id}/test`。

## Provider：协议插件

插件只回答"这种服务怎么发"，不负责重试、去重、路由——那些是内核的事。

| 档次 | 形态 | 适合 |
|---|---|---|
| `declarative` | YAML 声明请求（URL/方法/头/体/签名占位） | 标准 HTTP 协议 |
| `script-js` | goja 沙箱里的 JS，注入 `http`/`crypto`/`render` | 多步请求、复杂签名、响应解析 |
| `hosted` | 内核管连接，插件只管内容 | SSE / WebSocket 实时推送 |

插件契约见[插件体系](/architecture/plugins)与[开发自己的插件](/plugins/development)。

## Delivery：投递记录

每一条 outbox 行就是一次"要发给某个渠道"的投递任务。它记录：

| 字段 | 用途 |
|---|---|
| `channel_id` / `provider_id` | 发到哪、由谁发 |
| `plugin_version` / `config_snapshot` | 用什么插件版本与配置发的（可复现） |
| `status` | `pending` / `waiting` / `leased` / `succeeded` / `dead` / `suppressed`（重试中的行仍是 `pending`，靠 `next_attempt_at` 表达） |
| `attempts` / `next_attempt_at` | 重试进度 |
| `last_error` / `external_id` | 失败原因、对端返回的 ID |

`GET /v1/messages/{id}` 返回消息 + 全部投递记录，这是排障的**唯一事实来源**。死信就是这个列表里 `status=dead` 的行，可以按消息整体重放。

## 三个容易踩的语义

### 1. 202 不等于已送达

`POST /v1/notify` 返回 `202` 只代表**已可靠入队**。要确认送达，有三条路：查 `GET /v1/messages/{id}`、配 `callback_url`、看控制台。

### 2. 至少一次 = 可能重复

重试、租约超时接管、进程崩溃后恢复，都可能让同一条投递被执行两次。业务侧的幂等键能防"重复提交"，但**接收方仍需容忍重复**（例如用 `external_id` 去重）。

### 3. 配置是快照，不是实时读

消息入队时，策略、渠道配置、工作流 DSL 都会固化为快照。改配置只影响之后入队的消息。需要"改完立刻生效"时，请注意在途消息仍在按旧配置跑。

## 下一步

- 动手跑一遍：[5 分钟快速开始](/guide/quickstart)
- 看工作流怎么编排：[工作流总览](/workflow/)
- 看策略的全部字段：[投递策略规范](/reference/policy)
- 看消息格式与降级规则：[消息格式规范](/reference/message-format)
