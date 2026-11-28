---
title: 可靠投递模型
description: "为什么不会丢、为什么会重、怎么补救：事务性 outbox 的边界、认领与租约、重试与死信、回调与幂等语义。"
---

# 可靠投递模型

> 一句话：平台把"可靠入队"和"送达"拆成两件事——入队是事务性的，送达是**至少一次**的；中间所有不确定性（崩溃、超时、对端 5xx）由租约、退避、死信、回调兜住。

## 先回答三个问题

| 问题 | 答案 | 主要机制 |
|---|---|---|
| 为什么不会丢？ | 消息与待投递行在**同一个数据库事务**里落库，进程崩溃时数据已在库里 | 事务性 outbox |
| 为什么会重？ | 认领靠租约：实例"失联"（崩溃 / 卡住）后租约过期，任务被别的实例接管；而"对端其实收到了"无法证明 | 租约接管 + 至少一次 |
| 怎么补救？ | 幂等键防重复提交，去重窗口防重复触达，死信可重放，回调把终态推给你 | 幂等 / 死信 / 回调 |

**不承诺 exactly-once**。端到端做不到：最后一次外呼成功、落账前进程崩溃，平台只能重发。对外语义 = at-least-once + 幂等键，接收方仍需容忍重复。

## 入队：一次请求怎么变成 outbox 行

`POST /v1/notify` 只做"可靠入队"。展开路径按路由形态分两条，但都收敛到同一个事务：写 `messages`，再写 `outbox`。

```mermaid
flowchart TD
    R["POST /v1/notify"] --> V["校验路由 / 渠道 / 插件"]
    V --> S["策略解析并固化为快照"]
    S --> DD{"窗口去重命中?"}
    DD -- 是 --> XX["返回首条 message_id<br/>不产生新投递"]
    DD -- 否 --> AT["算最早可投时刻<br/>delay / quiet_hours / schedule_at 取较晚"]
    AT --> WF{"路由带 workflow?"}
    WF -- 是 --> WR["写 message + 建 run<br/>send 节点运行时再展开"]
    WF -- 否 --> SR["策略选渠道<br/>每渠道一行 outbox"]
    WR --> DB[("同事务落库")]
    SR --> DB
```

两条路径的差异，直接决定"什么时刻被固化"：

| | 策略路由 | 工作流路由 |
|---|---|---|
| 入队时写什么 | `messages` 1 行 + `outbox` N 行（N = 选中渠道数） | `messages` 1 行 + `runs` 1 行，**不写** outbox 行 |
| 投递行何时产生 | 入队即展开 | `send` 节点执行时，按节点引用逐个追加（`AppendDeliveries`） |
| 什么被快照 | 策略 JSON + **每个渠道的配置** | **DSL 快照**（`runs.spec`）；渠道配置在 `send` 节点执行那一刻才快照 |
| failover 链 | 入队时按链序落行，`seq=0` 就绪、其余 `waiting` | 由节点图表达先后，不预置 `waiting` 行 |

::: warning 工作流路由的"配置快照"晚一步
"入队时固化快照、在途消息不受配置变更影响"这句话对**策略路由**成立。工作流路由只固化 DSL；一条还在 `delay` 或 `wait-until` 上挂着的运行，等它走到 `send` 节点时才去读渠道配置——此时读到的是**当时**的配置。要"整条链路都按老配置跑"，请在变更前把挂起的运行走完。
:::

::: danger outbox 只覆盖"入队"这一段
插件的外呼不在数据库事务里，也不可能有。所以 `202`（已入队）与"已送达"之间隔着 worker、租约、重试——见[核心概念](/guide/concepts)里"202 不等于已送达"。
:::

## 认领：谁在什么时候发

worker 池每 `poll_interval` 认领一批：`SELECT ... FOR UPDATE SKIP LOCKED` 锁住到期行（`pending` 且 `next_attempt_at <= now`），以及**租约已过期**的 `leased` 行（`lease_until < now`，即崩溃或卡死的实例留下的活），然后逐行 `UPDATE` 置 `leased`、`attempts = attempts + 1`、写 `lease_owner` / `lease_until`。

- `lease_owner` = `主机名-PID`，实例身份不是配置项，重启即变；
- 每轮最多认领 `workers × 2` 行，再多也用不上（并发由 `workers` 限住）；
- 限流/熔断开路的渠道在**认领时就被排除**（`channel_id NOT IN (...)`），这些行不动状态、不烧尝试次数；
- 认领后必须落账（成功或失败），否则只能等租约过期被接管。

投递行（outbox）状态机——注意**没有 `retrying` 状态**：要重试的行退回 `pending`，用 `next_attempt_at` 表达"什么时候再试"。

```mermaid
stateDiagram-v2
    [*] --> pending
    pending --> leased: worker 认领（attempts+1）
    leased --> succeeded: 插件返回 ok=true
    leased --> pending: retryable 且未耗尽（指数退避）
    leased --> dead: 不可重试 / 尝试耗尽 / 过 TTL
    leased --> suppressed: 策略性抑制（quorum 达标等）
    waiting --> pending: failover 前序彻底失败（ActivateNext）
    waiting --> suppressed: 链上已成功 / quorum 达标 / 并入摘要
    dead --> pending: 重放（attempts 清零）
    succeeded --> [*]
    dead --> [*]
```

`leased` 是关键的一格：它是"有人正在发"的唯一凭据。**`lease` 必须大于 `attempt_timeout`**，否则一条正常的慢请求还没超时，租约就先过期，被第二个实例当成失联任务重新认领——同一条消息并发发两次。配置加载时这条约束是硬校验（`queue.lease` 必须 > `queue.attempt_timeout`，否则启动失败）。

## 重试：指数退避 + 抖动

重试决策完全在引擎（插件只回答 `retryable`，见 [ADR-0001 边界](/architecture/plugins)）。第 `n` 次尝试失败后的等待：

```text
delay(n) = min(base_backoff × 2^(n-1), max_backoff) × (1 ± jitter)
```

- `n` 从 1 开始（首次失败），`jitter` 内置 ±20%，不可配置；
- 抖动是必须的：没有它，一批同一时刻入队的任务会在同一时刻一起重试，把刚恢复的对端再打挂；
- 尝试次数用尽（`attempts >= max_attempts`）或插件声明不可重试 → `dead`；
- 退避只影响 `next_attempt_at`，不占 worker；队列里可以同时躺着大量"等到点"的行。

## 失败分类

| 情形 | 谁判定 | 结果 |
|---|---|---|
| 插件返回 `ok=false, retryable=true`（5xx、超时、连接失败） | 插件声明 | 退避重排，直到尝试耗尽 |
| 插件返回 `ok=false, retryable=false`（4xx、鉴权失败、参数非法） | 插件声明 | 立刻 `dead`，不浪费尝试次数 |
| 插件 `Send` 返回 Go error（宿主层故障，如模板渲染失败） | 引擎 | 按不可重试落账，`dead` |
| 消息已过 `ttl` | 引擎 | 直接 `dead`，不再外呼 |
| 渠道被限流/熔断拦截 | 引擎（认领前 + 发送前双重） | 退回 `pending`、退避 1s、**回退尝试次数** |
| 插件被卸载/未安装 | 引擎 | `dead`（`插件 "x" 未安装`） |
| quorum 已达标后剩下的行 | 引擎 | `suppressed`，不是失败 |

最后一行对应"策略性抑制"：它不计入失败率、不产生死信，消息聚合时也可能被判为成功（见[投递策略规范](/reference/policy)）。

## 死信与重放

`dead` 行不会自动复活。重放是**按消息整体**的：

```bash
# 把这条消息的全部死信投递重置为 pending，attempts 清零
curl -X POST "$BASE/v1/messages/$MSG/replay" -H "Authorization: Bearer $TOKEN"
```

- 重置后重新走认领与退避，所以"重放"不是"立刻发"，而是"重新排队"；
- `attempts` 清零意味着又是一整轮 `max_attempts` 额度——对方长期不可用时它会再次进死信；
- 死信列表 `GET /v1/admin/dead-letters` 只读摘要列（不含渠道配置快照），全量行走消息详情。

## 幂等键与去重窗口

两个机制经常被混为一谈，它们防的不是同一件事：

| | `idempotency_key` | `dedup_window` / `dedup_key_expr` |
|---|---|---|
| 防什么 | 同一次提交被提交两次（调用方重试、网络抖动） | 不同请求在窗口内重复触达（内容视角） |
| 作用域 | `(app_id, idempotency_key)` 联合唯一 | 表达式算出的键，缺省 = `route_id` |
| 命中后 | 返回**已有** `message_id`，`created=false`，不写任何 outbox 行 | 返回**首条** `message_id`，`deduped=true`，不产生新投递 |
| 时间边界 | 永久（键在库里） | 只在窗口内 |
| 判定位置 | 数据库唯一约束 | 旁路存储（`DedupStore`） |

::: warning 去重窗口目前是进程内状态
`dedup_window` 走 `DedupStore` 接口，但当前只有内存实现，且未接入 Redis。所以**多实例部署时，同一去重键在不同实例上会各自放行一条**。需要严格去重的场景请用 `idempotency_key`（落库、跨实例有效）。
:::

## TTL 与定时

`ttl`、`schedule_at`、策略的 `delay`、`quiet_hours` 是四件不同的事，最终都落到"这行什么时候可被认领"：

- `schedule_at` 与 `delay` / `quiet_hours` 三者取**较晚**者，写进 `outbox.next_attempt_at`；
- `ttl` 是**截止线**：认领到一行时先检查 `created_at + ttl`，已过期就按不可重试失败落账，不浪费一次外呼；
- 免打扰只是把可认领时刻推后，消息状态仍是 `queued`；被聚合摘要挂起的消息才是 `waiting`。

## 回调

每条投递**到达终态**时，若消息带了 `callback_url`，平台异步 POST 一个事件：

| 事件 | 触发 |
|---|---|
| `delivery.succeeded` | 该行成功落账 |
| `delivery.dead` | 该行进入 `dead`（含 TTL 过期、插件缺失） |

重排（`pending`）与策略抑制（`suppressed`）**不回调**——它们不是终态。

载荷（`CallbackEvent`）字段：

| 字段 | 含义 |
|---|---|
| `event` / `at` | 事件名、发生时刻 |
| `message_id` / `delivery_id` | 消息与投递行 ID（重放后 `delivery_id` 不变） |
| `message_status` | 事件发生后的消息聚合状态（尽力读取） |
| `channel_id` / `provider_id` | 渠道与插件 |
| `success` / `external_id` / `error` | 结果、对端 ID、错误文本 |
| `attempts` / `max_attempts` | 该行累计尝试次数与上限 |
| `last_attempts[]` | 尝试轨迹摘要：第几次、结束时刻、`ok`、错误 |

投递细节：请求头带 `X-Herald-Event`、`X-Herald-Message-Id`；设置了全局键 `callback_secret` 时额外带 `X-Herald-Signature: sha256=<hex(hmac_sha256(secret, body))>`，验签用原始 body。

::: danger 回调是"尽力而为"，不是可靠通道
回调自身最多 3 次退避（2s 起、封顶 30s），跑在一个 goroutine 里。**进程在这期间崩溃，回调就丢了**；失败只记日志，不影响投递结论，也不会进死信。要"一定送到你手里"，请把回调接收端做成只做去重入队，并以 `GET /v1/messages/{id}` 为对账兜底。
:::

`callback_url` 会在入队前做 SSRF 校验（拒私网/环回/链路本地，详见[安全模型](/architecture/security)）；`callback_events` 为空表示订阅全部。

## 消息状态机

每条投递落账（成功或失败）后，引擎在**同一事务**里重算消息聚合状态：

```mermaid
stateDiagram-v2
    [*] --> queued
    queued --> sending: 首次认领
    sending --> sending: 仍有 pending / leased / waiting 行
    sending --> sent: 全部 succeeded（或 succeeded + suppressed）
    sending --> partially_sent: 有成有死
    sending --> failed: 全死
    [*] --> waiting: 入队即被摘要窗口挂起
    waiting --> suppressed: 原消息并入摘要
    sent --> [*]
    failed --> [*]
```

注意 `waiting` 目前只有一条来路：聚合摘要（`digest`）把同组后续消息挂起，窗口结束后这些原消息被置 `suppressed`（`last_error` 写"已并入摘要 &lt;id&gt;"），摘要消息自己作为一条新消息走完整链路。免打扰不产生 `waiting` 消息，它只推迟 `outbox` 行的可认领时刻。

聚合规则按顺序判定：`suppressed` 行不参与；有在途行 → `sending`；有成功且（无死信 或 存在 suppressed）→ `sent`；有成功也有死信 → `partially_sent`；其余 → `failed`。

## 参数怎么调

七个参数互相咬合，改一个往往要连带动另一个。完整键表见[配置与日志](/guide/configuration)。

| 参数 | 缺省 | 作用点 | 硬约束 / 耦合 | 调错的症状 |
|---|---|---|---|---|
| `workers` | 4 | 并发投递数，每轮最多认领 `workers × 2` 行 | 受数据库连接池与内存约束 | 过大：`Claim` 锁竞争、连接打满，吞吐反而降 |
| `poll_interval` | 200ms | 轮询周期 | 决定空闲队列的最小响应延迟 | 过大：到点的行要等下一轮；过小：空轮询压力 |
| `attempt_timeout` | 15s | 单次外呼上限（同时作为插件上下文截止） | **必须 < `lease`** | 小于对端正常响应时间 → 全部超时重试 |
| `lease` | 60s | 认领后多久算失联 | **必须 > `attempt_timeout`**（启动硬校验） | 太小：同一条被两个实例同时发；太大：崩溃后恢复慢 |
| `max_attempts` | 5 | 每行总尝试次数 | 与退避一起决定"毒消息占位时长" | 过大：长期不可用的渠道积压；过小：瞬断直接进死信 |
| `base_backoff` | 2s | 首次失败后的等待 | 被 `max_backoff` 封顶 | 过小：对端恢复前持续冲击 |
| `max_backoff` | 5m | 退避上限 | 应 ≥ `base_backoff` | 过小：长故障期高频重试 |
| `jitter` | ±20% | 抖动比例 | 内置，不可配置 | —— |

三条经验：对端慢就同时抬 `attempt_timeout` 与 `lease`（保持后者更大）；想更快失败就降 `max_attempts`；想让"崩溃恢复"更快就缩短 `lease`，但必须仍在 `attempt_timeout` 之上。

## 常见误区

- **`202` 不是送达。** 它只代表事务已提交。要确认请查 `GET /v1/messages/{id}`、配 `callback_url`、或看控制台。
- **"至少一次"意味着接收方可能收到两条。** 用 `external_id` 或业务键去重是接收方的责任。
- **失败不回滚消息。** 一条消息的某些投递 `dead` 之后，消息仍可能是 `partially_sent`，不会整体重跑（要重跑用重放）。
- **改配置不影响已入队的行。** 但工作流路由的 `send` 节点是执行时才快照配置（见上文 warning）。
- **限流不是失败。** 被拦截的行会退回 `pending` 且不消耗尝试次数，所以它们永远不会因此进死信——只会晚一点发。
- **死信不是错误日志，是可操作的工作队列。** 修好对端后重放即可，不必重发整条消息。

## 下一步

- 策略语义与状态机的规范定义：[投递策略规范](/reference/policy)
- 插件怎么声明 `retryable`、宿主怎么限时：[插件体系与边界](/architecture/plugins)
- 表结构与部署形态：[存储与部署形态](/architecture/storage)
- 发送 API 与错误码：[API 参考](/api/reference)
