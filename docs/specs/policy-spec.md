# 投递策略规范（Policy Spec）

> **本文读者**：配置路由策略的平台使用者与实现策略引擎的开发者；
> 读完能选对策略类型、配好节流参数，并理解投递状态机与限流熔断语义。

| | |
|---|---|
| 版本 | v0.2（草案） |
| 状态 | Draft |
| 关联 | [ADR-0001](../adr/0001-plugin-boundary-provider-only.md)（策略归内核） |
| 代码 | `internal/core/policy.go`、`internal/engine/` |

## 0. 原则

策略是**路由的声明式配置**：改策略 = 改配置即生效（只影响新消息，在途消息用
入队时的策略快照）。策略语义全部由引擎执行，插件不可见、不可改（ADR-0001）。

## 1. 两类策略

| 类别 | 时机 | 类型 |
|---|---|---|
| **选择类** | 入队时决定发给哪几个渠道 | `fanout` `weighted` `canary` `conditional` |
| **顺序类** | 运行时决定怎么发 | `failover` `quorum` |

两类可与**投递节流**（delay / dedup_window / quiet_hours）任意叠加。

## 2. 策略 JSON

路由的 `strategy` 字段接受对象（旧的字符串 `"fanout"` 继续兼容）：

```json
{
  "type": "failover",
  "order": ["sms-primary", "im-backup", "email-backup"],
  "delay": "0s",
  "dedup_window": "5m",
  "dedup_key_expr": "payload.alert_id",
  "quiet_hours": { "start": "22:00", "end": "08:00", "behavior": "hold", "tz": "Asia/Shanghai" }
}
```

时长字段接受 `"5m"`/`"30s"` 字符串或纳秒数值。

## 3. 类型语义

### fanout（缺省）
全部绑定渠道并行投递，互不影响。消息聚合状态：全成 `sent`、部分成
`partially_sent`、全败 `failed`。

### failover
按 `order`（缺省 = 路由绑定顺序）串成链：**只有 seq=0 就绪**，前序
**彻底失败**（不可重试失败或尝试耗尽）才激活下一个（`waiting → pending`）；
任一成功即抑制其余（`suppressed`），消息 `sent`。链耗尽且全败 → `failed`。

### weighted
按 `weights`（channel_id → 权重>0）加权随机，**每条消息选中一个渠道**——
跨消息做负载分摊。被选渠道不可用时报错（不静默换路）。

### canary
`percent`% 的流量走 `canary` 渠道列表，其余走 `primary`。灰度验证新渠道的
标准姿势；配合条件路由可做"按租户灰度"。

### quorum
全部渠道并行，**成功数达到 `k`（缺省 = 全部）即视为成功**：抑制未尝试的
剩余任务，消息 `sent`。适合"多通道到达其一即可"的强提醒。

### conditional
按序求值 `cases[].when`（表达式），首个为真者取其 `channels`；全假走
`default_channels`。表达式环境：`payload`、`variables`、`priority`、`target`。
优先级路由就是它的特例：

```json
{
  "type": "conditional",
  "cases": [
    { "when": "priority == 'urgent' || payload.severity == 'P1'", "channels": ["sms-primary", "phone-call"] }
  ],
  "default_channels": ["im-daily"]
}
```

## 4. 投递节流（与类型正交）

| 字段 | 语义 |
|---|---|
| `delay` | 全部投递自入队起延迟 N（与请求级 `schedule_at` 取较晚者） |
| `dedup_window` | 同去重键（`dedup_key_expr` 求值，缺省 route_id）在窗口内只放行首条；重复请求返回首条的 message_id（`deduped: true`），不产生新投递 |
| `quiet_hours` | 免打扰时段。`hold`：窗口内到达的投递推迟到窗口结束放行；可跨午夜，`tz` 缺省服务器时区 |

## 5. 运行时状态机（outbox 行）

```
fanout/quorum： pending ──▶ leased ──▶ succeeded / pending(重试) / dead / suppressed(quorum 达标抑制)
failover 链：   pending(seq=0) ──▶ …彻底失败──▶ waiting(seq=1) 激活为 pending ──▶ …
                                         └─ 任一成功 ──▶ 其余 waiting 全部 suppressed
```

消息聚合（`suppressed` 不参与判定）：有在途 → `sending`；全部成功或
"成功且存在 suppressed"（策略性成功）→ `sent`；有成有死 → `partially_sent`；全死 → `failed`。

## 6. 限流与熔断（渠道级，认领前拦截）

- **限流**：渠道配置 `rate_per_sec`/`rate_burst`（令牌桶）；被限流的渠道
  在 **Claim 前排除**，不烧尝试次数、不产生失败记录；
- **熔断**：连续失败达阈值 → 开路冷却（拒绝投递）→ 半开（放行一次试探）
  → 成功闭合 / 失败再开。状态变化计入指标（`breaker_transition`）；
- 二者都在引擎层，配置变更即生效。

## 7. 可观测性

- Prometheus `/metrics`：`notify_received_total`、`delivery_attempts_total{channel,provider,outcome}`、
  `delivery_duration_seconds`、`rate_limited_total`、`breaker_transitions_total`、
  `strategy_suppressed_total{reason}`；
- OTel span：`notify`（入队）→ `delivery`（每次尝试），attributes 含
  message_id/channel/provider/outcome；
- `GET /v1/admin/channels/{id}/health`：熔断器快照 + 最近结果计数（渠道健康度）。

## 8. 增补记录

| 日期 | 增补 | 影响 |
|---|---|---|
| 2026-11-27 | **聚合摘要（digest）**：`POST /v1/notify` 增加可选 `digest` 字段（`window`/`key`/`template`），窗口内同 key 消息合并为一条摘要发送（trailing digest，详见 §10）；设置键 `digest_max_window_minutes`（缺省 60，0=禁用）、`digest_flush_interval_seconds`（缺省 30） | 消息级 opt-in；新增消息态 `waiting`（挂起）与 `suppressed`（已并入摘要）；摘要消息走原链路（outbox、at-least-once） |
| 2026-11-26 | **投递终态回调**：`POST /v1/notify` 增加 `callback_url`（http/https）与 `callback_events`（`delivery.succeeded`/`delivery.dead`/`all`，缺省全订）。每条投递到达终态（§5 状态机的成功/死信）时 POST `CallbackEvent`（`event/at/message_id/message_status/delivery_id/channel_id/provider_id/success/external_id?/error?/attempts/max_attempts/last_attempts?`）；`callback_secret` 设置键非空时附 `X-Herald-Signature: sha256=<hex(hmac_sha256(secret, body))>`，另附 `X-Herald-Event`/`X-Herald-Message-Id` 头；回调自身最多尝试 3 次（指数退避 2s 起步、30s 封顶），失败仅记日志不影响投递语义。字段名与 `internal/engine/callback.go` 对齐 | 策略/状态机不变；回调是投递终态的旁路通知 |
| 2026-11-26 | **消息 format**：消息级 `format`（text/markdown/card/custom）是渲染声明（[message-format.md](../message-format.md)），不参与策略选择与状态判定 | 无策略语义变更 |

## 9. 版本历史

| 版本 | 日期 | 变更 |
|---|---|---|
| v0.1 | 2026-11-25 | 初稿：选择/顺序两类策略、节流、状态机、限流熔断、可观测性 |
| v0.2 | 2026-11-26 | 增补记录：投递终态回调（事件/验签/重试）、format 归属澄清 |
| v0.3 | 2026-11-27 | 增补 §10 聚合摘要（digest）：消息级 opt-in、trailing digest、消息态扩展 |

## 10. 聚合摘要（digest）

**目的**：窗口内同组消息合并为一条摘要发送，降噪（告警风暴等场景）。消息级
opt-in，不开启的请求行为完全不变；仅支持策略路由（工作流路由返回 400）。

### 10.1 请求字段（`POST /v1/notify`，向前兼容）

```json
"digest": { "window": "5m", "key": "payload.alert_name", "template": "「{{.key}}」窗口内 {{.count}} 条：{{.summary}}" }
```

| 字段 | 语义 |
|---|---|
| `window` | Go duration（`"5m"`/`"30s"`），缺省 `5m`；须 >0 且 ≤1h，且 ≤设置 `digest_max_window_minutes`（缺省 60 分钟） |
| `key` | expr 分组表达式（环境同 §3 conditional：`payload`/`variables`/`priority`/`target`），同 key 合并；空=全部同组合（分组键取 route_id） |
| `template` | 摘要文案模板（`text/template`，可选，缺省内置） |

校验失败 → 400：`window` 非法/非正/超限（含 `digest_max_window_minutes=0`
禁用）、`key` 表达式编译失败、`template` 语法错误。

### 10.2 机制（trailing digest，进程内存桶 + 定时器）

1. **首条即时**：窗口内第一条同 key 消息照常入队投递（不延迟实时性），窗口
   自首条到达时刻开启；
2. **挂起**：后续同 key 消息挂起不投递 —— 消息置 `waiting`（记录在库、可查询，
   语义同 quiet_hours 挂起），全部投递行置 `waiting`（worker 不认领），
   `next_attempt_at` = 窗口结束时刻；元数据记 `digest.*`（key/window/deadline/
   key_expr/template）；
3. **合并**：窗口结束把挂起的 N 条（含各自 payload 摘要行）合并为**一条 digest
   消息**经 Enqueuer 发到同路由：`payload={title, content: 摘要行, count}`、
   `variables.digest=true`（继承首条的 app/route/format/targets/priority，不带
   attachments/callback）；被合并的原消息置 `suppressed`
   （`last_error="已并入摘要 <digest_msg_id>"`，归并不算失败）。摘要消息本身走
   原链路（入 outbox、at-least-once、幂等键防部分失败重发，跳过策略去重窗口）；
4. **兜底扫描**：进程重启丢内存桶 → 每 60s 扫描 `waiting` 且 digest 元数据超窗
   的挂起消息，**直接合并**（与内存桶同一语义，不放行单发）。

窗口外到达的同 key 消息是新窗口首条，照常即时投递。

### 10.3 摘要消息与模板变量

模板变量（`text/template`）：

| 变量 | 含义 |
|---|---|
| `{{.key}}` | 分组键值（key 表达式求值；表达式为空时取 route_id） |
| `{{.count}}` | 被合并条数 N |
| `{{.summary}}` | N 条摘要行以 `；` 拼接 |
| `{{.lines}}` | 摘要行列表（`[]string`） |
| `{{.route}}` | 路由 ID |
| `{{.window}}` | 窗口（如 `5m`） |

摘要行 = 消息 `payload.title`（非空字符串），否则 payload 的紧凑 JSON。
digest 消息 payload：`title`=模板渲染结果、`content`=摘要行换行拼接、
`count`=N。缺省模板：`「{{.key}}」窗口内 {{.count}} 条：{{.summary}}`。

### 10.4 消息态扩展与设置键

- 消息态扩展：`waiting`（挂起未投递，等窗口合并）、`suppressed`（已并入摘要，
  策略性归并不算失败，不参与 §5 聚合重算）；原消息的投递行 `suppressed` 且
  `last_error="已并入摘要 <digest_msg_id>"`。
- 设置键：`digest_max_window_minutes`（缺省 60，0=禁用 digest 功能）、
  `digest_flush_interval_seconds`（缺省 30，内存桶合并周期，兜底扫描固定 60s）。
