---
title: 投递策略规范
description: 六种策略类型的语义、投递节流（延迟/去重/免打扰）、outbox 状态机与限流熔断，以及聚合摘要 digest。
---

# 投递策略规范

> 策略是路由上的声明式配置：**改策略 = 改配置即生效**，且只影响之后入队的消息——在途消息使用入队时的策略快照。

## 两类策略

| 类别 | 决策时机 | 类型 |
|---|---|---|
| **选择类** | 入队时决定发给哪几个渠道 | `fanout` `weighted` `canary` `conditional` |
| **顺序类** | 运行时决定怎么发 | `failover` `quorum` |

两类都能与**投递节流**（`delay` / `dedup_window` / `quiet_hours`）任意叠加。

## 策略 JSON

```json
{
  "type": "failover",
  "order": ["sms-primary", "im-backup", "email-backup"],
  "delay": "0s",
  "dedup_window": "5m",
  "dedup_key_expr": "payload.alert_id",
  "quiet_hours": {
    "start": "22:00",
    "end": "08:00",
    "behavior": "hold",
    "tz": "Asia/Shanghai"
  }
}
```

旧写法 `"strategy": "fanout"`（字符串）继续兼容。时长接受 `"5m"` 字符串或纳秒数值。

## 类型语义

### fanout（缺省）

全部绑定渠道各投一次，互不影响。

- 全成 → 消息 `sent`；部分成 → `partially_sent`；全败 → `failed`。
- 适合：既要 IM 又要邮件、互为备份的常规场景。

### failover

按 `order`（缺省 = `channel_ids` 顺序）串成链：

1. 只有 `seq=0` 就绪；
2. 前一个**彻底失败**（不可重试失败或尝试耗尽）才激活下一个；
3. 任一成功 → 其余全部 `suppressed`，消息 `sent`；
4. 链耗尽且全败 → `failed`。

::: tip failover 和"同时发多家"不是一回事
failover 是省钱的备选链：只有前面的彻底失败才发后面的。要"多路都发、成功一个就够"用 `quorum`。
:::

### weighted

按 `weights`（`channel_id → 权重 > 0`）加权随机，**每条消息选中一个渠道**。跨消息做成本/流量分摊。

被选中的渠道不可用时**报错，不静默换路**——避免"以为在分摊，其实全压在一个渠道上"。

### canary

`percent`% 流量走 `canary` 渠道，其余走 `primary`。灰度验证新网关的标准姿势；配合 `conditional` 可按租户灰度。

### quorum

全部渠道都发，**成功数达到 `k`**（缺省 = 全部）即视为成功，未尝试的剩余任务被抑制。适合"多个通道到一个就行"的强提醒。

### conditional

按序求值 `cases[].when`（表达式），首个为真者取其 `channels`；全假走 `default_channels`。

表达式环境：`payload`、`variables`、`priority`、`target`。

```json
{
  "type": "conditional",
  "cases": [
    { "when": "priority == 'urgent' || payload.severity == 'P1'", "channels": ["sms-primary", "phone-call"] }
  ],
  "default_channels": ["im-daily"]
}
```

## 投递节流（与类型正交）

| 字段 | 语义 |
|---|---|
| `delay` | 全部投递自入队起延迟 N；与请求级 `schedule_at` 取**较晚**者 |
| `dedup_window` | 同去重键在窗口内只放行首条；重复请求返回首条的 `message_id`（`deduped: true`），不产生新投递 |
| `dedup_key_expr` | 去重键表达式，缺省 = `route_id`；环境同 `conditional` |
| `quiet_hours` | 免打扰时段；`behavior` 目前仅 `hold`（挂起到窗口结束）；可跨午夜，`tz` 缺省服务器时区 |

::: warning dedup 与 idempotency 不是一回事
`idempotency_key` 防"同一次请求被提交两次"（调用方视角）；`dedup_window` 防"不同请求在窗口内重复触达"（内容视角）。
:::

## 运行时状态机（outbox 行）

```text
fanout / quorum:
  pending ──▶ leased ──▶ succeeded
                    ├──▶ pending（重试，指数退避）
                    ├──▶ dead（尝试耗尽）
                    └──▶ suppressed（quorum 达标后抑制）

failover 链:
  pending(seq=0) ──彻底失败──▶ waiting(seq=1) 激活为 pending ──▶ …
                        └─ 任一成功 ──▶ 其余 waiting 全部 suppressed
```

消息聚合（`suppressed` 不参与判定）：

| 情形 | 消息状态 |
|---|---|
| 有在途 | `sending` |
| 全部成功，或"成功 + 存在 suppressed" | `sent` |
| 有成有死 | `partially_sent` |
| 全死 | `failed` |

## 限流与熔断（渠道级，认领前拦截）

- **限流**：`rate_per_sec` / `rate_burst`（令牌桶）。被限流的渠道在**认领前被排除**——不消耗尝试次数、不产生失败记录，只是稍后再试。
- **熔断**：连续失败达 `breaker_failures` → `open`（冷却 `breaker_cooldown_s` 秒）→ `half-open`（放行一次试探）→ 成功闭合 / 失败再开。
- 两者都在引擎层，写在渠道 `config` 里（平台级可选键，插件不感知），改配置即生效；缺省阈值来自全局设置 `breaker_failure_threshold` / `breaker_cooldown_s`。

```json
{
  "id": "ch-sms",
  "provider_id": "sms-generic",
  "name": "短信",
  "config": {
    "endpoint": "https://sms-gw.example.com/send",
    "app_key": "ak_xxx",
    "app_secret": "***",
    "rate_per_sec": 20,
    "rate_burst": 40,
    "breaker_failures": 10,
    "breaker_cooldown_s": 30,
    "default_target": "13800000000"
  }
}
```

## 聚合摘要（digest）

窗口内同组消息合并成一条摘要，专门治告警风暴。**消息级 opt-in**，只支持策略路由（工作流路由返回 400）。

```json
{
  "route_id": "ops-alert",
  "payload": { "alert_name": "db_replica_lag", "title": "主从延迟 42s" },
  "digest": {
    "window": "5m",
    "key": "payload.alert_name",
    "template": "「{{.key}}」窗口内 {{.count}} 条：{{.summary}}"
  }
}
```

| 字段 | 语义 |
|---|---|
| `window` | Go duration，缺省 `5m`；须 > 0 且 ≤ 1h，并受设置项 `digest_max_window_minutes`（缺省 60，0 = 禁用）限制 |
| `key` | 分组表达式（环境同 `conditional`）；空 = 按 route 分组 |
| `template` | 摘要文案模板（Go 模板，可选，缺省内置） |

机制（trailing digest）：

1. **首条即时**：窗口内第一条照常投递，窗口自此刻开启；
2. **后续挂起**：同组消息置 `waiting`，投递行不认领，`next_attempt_at` = 窗口结束；
3. **合并**：窗口结束时把 N 条合成一条摘要消息发到同路由（`title`/`content`/`count`，`variables.digest=true`），原消息置 `suppressed`（`last_error="已并入摘要 <id>"`）；
4. **兜底扫描**：进程重启丢了内存桶也没关系——每 60 秒扫描超窗的 `waiting` 消息直接合并。

摘要模板变量：`{{.key}}` `{{.count}}` `{{.summary}}` `{{.lines}}` `{{.route}}` `{{.window}}`。

## 可观测性

| 指标 | 含义 |
|---|---|
| `notify_received_total` | 收到的发送请求 |
| `delivery_attempts_total{channel,provider,outcome}` | 每次投递尝试 |
| `delivery_duration_seconds` | 投递耗时 |
| `rate_limited_total` | 被限流拦截的次数 |
| `breaker_transitions_total` | 熔断状态迁移 |
| `strategy_suppressed_total{reason}` | 被策略抑制的投递 |

渠道健康度：`GET /v1/admin/channels/{id}/health` 返回熔断器快照与最近结果计数。

## 下一步

- 动手配置六种策略：[路由与投递策略](/tutorials/routing)
- 状态机与重试细节：[可靠投递模型](/architecture/delivery)
- 消息格式与渠道降级：[消息格式规范](/reference/message-format)
