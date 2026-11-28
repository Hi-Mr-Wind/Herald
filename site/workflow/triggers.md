---
title: 触发器
description: 工作流可以由 API 调用、cron 定时或 MQTT 消息触发；每次触发都会创建一条消息记录，运行锚定在消息上。
---

# 触发器

> 触发器决定"工作流什么时候开始跑"。当前实现三种：`api`、`schedule`、`mqtt`。
> `webhook` 与 `event` 能通过校验，但还没有订阅入口，属于规划中。

| 类型 | 何时触发 | 每次触发的输入 | 状态 |
|---|---|---|---|
| `api` | 业务调用 `POST /v1/notify` 带上该 `route_id` | `payload` / `variables` / `params` / `priority` / `targets` | 已实现 |
| `schedule` | cron 到点 | `config.input` 作为 payload，并注入 `schedule_fired_at` | 已实现 |
| `mqtt` | 订阅的 topic 收到一条消息 | 消息体按规则映射为 payload，并注入 `mqtt_topic` / `mqtt_qos` / `mqtt_retain` | 已实现 |
| `webhook` | 平台暴露的入站 URL 收到请求 | — | 规划中（校验通过，无入口） |
| `event` | 内部事件（如投递失败） | — | 规划中 |

## api 触发器

最简单也最常用：路由上写了 `trigger: { "type": "api" }`（或者干脆不写），业务侧 `POST /v1/notify` 时就会启动一次运行。

```json
{ "trigger": { "type": "api" } }
```

```bash
curl -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "route_id": "ops-alert",
    "params": { "region": "cn-north" },
    "payload": { "title": "主从延迟", "severity": "P1" },
    "priority": "high",
    "targets": [{ "kind": "phone", "id": "13800000000" }]
  }'
```

进来之后：

- `payload` 就是表达式里的 `payload`；
- 显式 `params` 覆盖 payload 同名派生值，再由 `spec.params` 的默认值补缺；
- `priority` 参与 `condition` 判断，也可以驱动策略分流；
- 每次调用都会创建一条消息记录（运行锚定 `message_id`），所以历史、回调、排障都查得到。

::: tip 幂等是入队层的事
带 `idempotency_key` 的重复调用不会创建第二次运行——它在 `notify` 入口就被拦下了。
:::

## schedule 触发器

到点就跑，真调度（不是占位配置）：启动时与每 60 秒对齐一次路由变更，保存即生效。

```json
{
  "trigger": {
    "type": "schedule",
    "config": {
      "cron": "0 9 * * *",
      "timezone": "Asia/Shanghai",
      "input": { "seed": "daily-report", "window": "1d" }
    }
  }
}
```

| 字段 | 必填 | 默认 | 说明 |
|---|---|---|---|
| `cron` | 是 | — | **5 段** cron（分 时 日 月 周），标准解析，支持 `@every 1s`、`@hourly` 等描述符；解析失败返回 400 |
| `timezone` | 否 | 系统时区 | cron 求值时区（IANA 名，如 `Asia/Shanghai`）；非法返回 400 |
| `input` | 否 | `{}` | 每次触发运行的 payload（JSON 对象，非对象 400） |

行为要点：

1. **每到点 = 一条消息 + 一次运行**，`payload` 为 `config.input`，`variables` 注入 `schedule_fired_at`（本次计划触发时刻，RFC3339）；
2. **错过不补**：只排"当前时刻之后的下一个触发点"，停机期间错过的点不会补跑；
3. **改配置先撤旧再建新**：运行中改 `cron` / `timezone` / `input` 会撤销旧计时并重建；
4. **多实例各触发一次**：每个实例各自持有计时，不做跨实例去重。需要全局只跑一次时，单实例部署，或用外部调度器调 `api` 路由。

::: warning 定时任务的"重复"不是 bug
多实例下同一 cron 会在每个实例各触发一次。要么单实例，要么让下游用幂等键或业务键去重。
:::

与 [wait-until](/workflow/nodes/wait-until) 的分工：`schedule` 是**触发入口**（整个工作流开始），`wait-until` 是**流程中间的等待**（等到某个时刻再继续）。

## mqtt 触发器

订阅一个 topic，**每收到一条消息就启动一次运行**。适合设备上报、边缘事件、跨系统事件通知。

```json
{
  "trigger": {
    "type": "mqtt",
    "config": {
      "host": "broker.internal",
      "port": 1883,
      "topic": "alerts/#",
      "qos": 1,
      "client_id": "herald-alerts",
      "username": "herald",
      "password": "${ENV:MQTT_PASSWORD}",
      "tls": false
    }
  }
}
```

| 字段 | 必填 | 默认 | 说明 |
|---|---|---|---|
| `host` | 是 | — | broker 地址 |
| `port` | 否 | `1883` | broker 端口 |
| `topic` | 是 | — | 订阅主题，支持 `+` / `#` 通配符与 `${ENV:NAME}` 插值 |
| `qos` | 否 | `0` | `0` 或 `1`（QoS1 = 至少一次） |
| `client_id` | 否 | — | MQTT client id |
| `username` / `password` | 否 | — | 支持 `${ENV:NAME}` 插值 |
| `tls` | 否 | `false` | `true` = MQTT over TLS |

### `${ENV:NAME}` 插值

`topic` / `username` / `password` 里出现 `${ENV:NAME}` 时从环境变量解析。解析不到（未设置或为空）：

- 该路由**订阅失败并记日志**；
- 不影响其它路由；
- 下一个 Reconcile 周期（60 秒）会重试。

这让你可以把 broker 密码放进容器 Secret，而不是写进 DSL。

### 消息怎么变成 payload

| 消息体 | 进入 `payload` 的形态 |
|---|---|
| JSON object（`{"k":1}`） | 解析结果直接作为 payload |
| JSON array / 标量（`[1,2]`、`42`） | `{"value": <解析值>}` |
| 非法 JSON / 纯文本 | `{"text": "<原文>"}` |

JSON 解析失败**不算错误**，按 `{"text": …}` 进入运行。同时注入三个变量：`mqtt_topic`、`mqtt_qos`、`mqtt_retain`。

### 去重与多实例

- QoS1 是至少一次：重连/重发可能导致**同一消息被投递多次**；
- Herald **不自动去重**——每条消息是一次独立运行。需要精确一次时，在 payload 里带业务键，用 `dedup_window` 或业务侧幂等处理；
- 同一 topic 被多个实例订阅 = **负载竞争消费**（一条消息只会被一个实例收到一次运行）；
- 同一实例内多条路由订阅同一 topic = 各自独立订阅、各自触发。

## 触发器不是工作流的一部分

触发器写在 `spec.trigger`，不占节点。它的输出（如果有）通过上面说的 payload/variables 注入，而不是通过 `nodes` 引用。

## 选型建议

| 你的场景 | 用哪个 |
|---|---|
| 业务系统发通知 | `api` |
| 每天/每周固定时间发报表 | `schedule` |
| 设备上报、跨系统事件 | `mqtt` |
| 想让外部系统用 HTTP 直接触发工作流 | 暂时用 `api` + 你的网关转调，`webhook` 触发器规划中 |

## 下一步

- 工作流结构：[工作流总览](/workflow/)
- 用 cron 做定时汇总：[定时汇总与延迟发送](/tutorials/scheduled-digest)
- MQTT 作为发送渠道（不是触发器）：[官方渠道清单](/plugins/official#mqtt-generic)
