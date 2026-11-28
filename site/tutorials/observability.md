---
title: 排障：干跑、运行记录与死信
description: 按「先预演、再看投递、再看运行、再查死信与指标」的顺序定位通知与工作流问题，并给一张症状速查表。
---

# 排障：干跑、运行记录与死信

> 目标：把「消息没到」这类模糊问题拆成可判定的一步——每条命令都告诉你该看哪个字段，以及那个字段的哪种取值意味着什么。
> 前置条件：`$BASE` / `$TOKEN` 就绪，手上有一个消息 ID、运行 ID 或路由 ID 可以顺着查。

排障顺序不是随便定的，它是**从便宜到贵、从静态到运行时**：先零写入预演排除配置错误，再看投递行的 `last_error`，再看节点级记录定位到具体节点，最后才翻死信、指标、日志、审计。

## 1. 干跑：先确认「本该发给谁」

工作流路由用路由级干跑（内存推演，零写入、不真发）：

```bash
curl -sS -X POST "$BASE/v1/admin/routes/r-alert/dry-run" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"payload":{"severity":"P1","title":"磁盘告警"},"priority":"urgent","variables":{"env":"prod"}}'
```

看三个字段：`status`（`succeeded`/`skipped`/`failed`）、`output_preview`（截断到 512 字节的输出）、`would_send`（`send` 节点将投递的渠道）。走错分支时，先看 `condition` 的 `output_preview` 里 `result` 是不是你以为的布尔值。

普通策略路由用请求级预演：

```bash
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-alert","dry_run":true,"payload":{"title":"预演"}}'
# → 200 {"dry_run":true,"preview":{"workflow":false,"channels":[…],"notes":[…],"scheduled_at":"…"}}
```

`preview.channels[]` 是策略算出来的投递目标；`notes` 会解释延迟、去重窗口、免打扰这些「为什么延后」。

| 你看到的 | 含义 |
|---|---|
| `400 该路由没有工作流定义，无法干跑` | 这条路由是策略路由（或 `workflow` 没保存成功）——改用 `notify` 的 `dry_run:true` |
| `400 干跑失败: flow: 干跑校验失败: …` | 已保存的 DSL 本身不合法，先修 DSL |
| `200` 但某个节点 `status=failed`（`error` 含 `渠道 "ch-x" 不存在`） | 干跑用预览表达失败，不返回 4xx；先修渠道/模板，再看 `error` 原文 |
| `404 记录不存在` | 路由 ID 不存在（`dry-run` 是 `404`，不是 `400`） |

想在干跑里验证兜底边，加 `node_overrides` 把节点模拟成失败：`"node_overrides":{"s-sms":{"mode":"fail","error":"演练"}}`。这时下游 `error-handler` 应该变 `succeeded`。

## 2. 消息详情：每条投递的 `last_error`

`GET /v1/messages/{id}` 是投递层的唯一事实来源：

```bash
curl -sS "$BASE/v1/messages/msg_…" -H "Authorization: Bearer $TOKEN"
```

先看消息级 `status`（`queued`/`sending`/`sent`/`partially_sent`/`failed`，聚合摘要场景还有 `waiting`/`suppressed`），再逐个看 `deliveries[]`：

| 字段 | 怎么读 |
|---|---|
| `status` | `pending` 未开始、`waiting` 挂起（免打扰/摘要窗口/await 等待）、`leased` 正在发、`succeeded` 成功、`dead` 死信、`suppressed` 被策略抑制 |
| `attempts` / `max_attempts` | 已试 / 上限（缺省 5）。`attempts` 顶到上限且 `dead` = 重试已耗尽 |
| `last_error` | 最后一次失败原因，**排障第一眼就看它**；摘要合并时是 `已并入摘要 msg_…`（这不是失败） |
| `external_id` | 对端返回的业务 ID，成功时用它去对方系统对账 |
| `attempt_logs` | 每次尝试的 `ok` / `retryable` / `error` / `external_id`，能区分「一直超时」和「一次 401 后就被判死」 |
| `next_attempt_at` | 下一次重试时刻；`pending` + 未来时刻 = 还在退避 |

`partially_sent` 是 `fanout` 的常态（3 个渠道成功 1 个失败）；`failed` 是全失败。

## 3. 运行记录：定位到具体节点

```bash
curl -sS "$BASE/v1/admin/routes/r-alert/runs" -H "Authorization: Bearer $TOKEN"
```

响应 `{"items":[…],"total":N,"limit":50,"offset":0}`（`limit` 缺省 50，最大 200）。列表里重点看 `status` 与 `wake_at`：`waiting` + 未来的 `wake_at` 表示在等 `delay` / `wait-until` / `send(await)`。

```bash
curl -sS "$BASE/v1/admin/runs/run_…" -H "Authorization: Bearer $TOKEN"
```

`nodes[]` 的每行是 `{node_id, status, iteration, output, error, started_at, finished_at}`。`iteration` 为 `-1` 是顶层节点，`0/1/2…` 是循环体第几次迭代——同一个 `node_id` 会有多行，这是正常的，别只看第一行。

| 运行侧现象 | 含义 |
|---|---|
| `run.status=failed` 且 `run.error` 有值 | 某个节点失败且没有 `error` 边兜底；`run.error` 形如 `节点 s-sms 失败: …`，直接点名了节点 |
| 节点 `failed`，`error` 含 `投递 out_… 死信: …` | `send(await:true)` 等到投递死信，节点判失败（此时投递层也有一条 `dead`） |
| 节点 `failed`，`error` 含 `merge 定数未达成: 成功 1 条，要求 2 条（共 3 条分支）` | `merge.k` 没达成：分支失败或根本没被激活（condition 没走中不算成功） |
| 节点 `waiting` 且 `wake_at` 不动 | 等到点了但 worker 没在跑；查启动日志与 `queue.workers` |
| 节点 `skipped` | 该分支没被激活（上游 `condition`/`switch` 走了另一边），不是错误 |
| 节点 `failed`，`error` 含 `超出运行 deadline` | 运行总预算（`limits.deadline`，缺省 10 分钟）被等待或执行吃完了 |

## 4. 死信：最后一道网

```bash
curl -sS "$BASE/v1/admin/dead-letters?limit=50&offset=0" -H "Authorization: Bearer $TOKEN"
```

`items[]` 每条是 `{id, message_id, channel_id, provider_id, attempts, max_attempts, last_error, created_at, updated_at}`。`last_error` 是判据：对方 401/403 多半是凭证过期，4xx 是参数或协议不匹配，超时是网络或对端慢。

修复后重放（**按消息整条重放**，真实发送、不可撤销）：

```bash
curl -sS -X POST "$BASE/v1/messages/msg_…/replay" \
  -H "Authorization: Bearer $TOKEN"
# → 200 {"replayed":2}
```

`replayed` 是本次重置为待投递的死信条数（无死信为 0）；非死信的投递行不动，尝试数清零后重新入队。重放会记审计 `message.replay`。控制台在「消息历史」页（`/#/history`）的死信标签页里也能看和重放。

## 5. 指标：先判断「面」再钻「点」

```bash
curl -sS "$BASE/metrics" | head -40
```

Prometheus 文本格式，关键指标：`notify_received_total`、`delivery_attempts_total{channel,provider,outcome}`、`delivery_duration_seconds`、`rate_limited_total`、`breaker_transitions_total`、`strategy_suppressed_total{reason}`。`breaker_transitions_total` 抬头 = 某渠道正在熔断，`delivery_attempts_total{outcome="dead"}` 抬头 = 死信在涨。

管理面汇总更适合回答「谁的锅」：

```bash
curl -sS "$BASE/v1/admin/metrics/summary?window=24h" -H "Authorization: Bearer $TOKEN"
```

| 字段 | 用途 |
|---|---|
| `totals` | `{sent, retried, dead, suppressed}`：重试率高但 dead 低 = 网络抖动；dead 高 = 渠道或凭证坏了 |
| `success_rate` / `avg_latency_ms` | 全局健康度与延迟趋势 |
| `channels[]` | 按渠道拆开，`success_rate` 最低的那个就是嫌疑渠道 |
| `buckets[]` | 时序桶（`t` 为 Unix 秒），看问题是什么时候开始的 |

`/v1/admin/metrics/summary` 是内存时序汇总，**服务重启后从零累计**；要长期数据就抓 `/metrics` 进 Prometheus。

## 6. 日志：带 request 上下文的现场

```bash
curl -sS "$BASE/v1/admin/logs?limit=100" -H "Authorization: Bearer $TOKEN"
# → {"lines":["…（旧→新）"]}
```

找三类行：访问日志（`method=… path=… status=…`，看 4xx/5xx 的分布与路径）、工作流执行日志（节点失败原因、deadline、触发器到点）、插件/投递日志（重试与死信）。控制台的日志页在 `/#/logs`，内容同源。

日志是环形缓冲（缺省 2000 行），**重启即丢**——需要留证就当场复制，或把 `log_level` 调到 `debug` 复现（热生效）。

## 7. 审计：谁改了什么

```bash
curl -sS "$BASE/v1/admin/audit?limit=50&offset=0" -H "Authorization: Bearer $TOKEN"
```

`items[]` 是 `{id, at, actor, action, target_type, target_id, detail}`。`actor` 为用户名、API Key 名或 `master_key`；`action` 常见值：`notify.send`、`route.update`、`channel.update`、`message.replay`、`plugin.install`、`auth.login`。典型用法：消息突然走错分支时，先看 `route.update` 的最近记录——是不是有人（或某个 AI 的 Key）改过路由。

## 8. 症状 → 先看哪里

| 症状 | 第一个要看的地方 | 常见原因 |
|---|---|---|
| `POST /v1/notify` 返回 400 | 响应 `error` 原文 | `route_id` 必填/不存在/已禁用；路由未绑渠道；`digest` 打到了工作流路由 |
| 消息 `sent` 但对方没收到 | `deliveries[].external_id` 与对端日志 | 对端受理了但没落地；看 `last_error` 与 `attempt_logs` |
| 消息一直 `queued`/`pending` | 启动日志、`queue.workers` | worker 没起来；渠道被熔断或限流挡住（`rate_limited_total` 会涨） |
| 投递 `dead` | `last_error` + `attempt_logs` | 凭证过期（401）、协议不匹配（4xx）、超时（网络/对端慢） |
| 工作流 `failed` | `GET /v1/admin/runs/{id}` 的 `run.error` 与失败节点 | 节点没接 `error` 边；`merge` 定数不足；表达式求值失败 |
| 工作流卡在 `waiting` | `run.wake_at` 与节点的 `wake_at_ms` | 等待未到点；worker 没跑；`limits.deadline` 太小导致等待直接失败 |
| 分支没走到 | 干跑 + `condition` 的 `result` | 表达式写错（`priority` 缺省 `normal`、字段名拼错） |
| 消息被 `suppressed` | 消息 `last_error` | 命中策略去重窗口，或并入了 digest 摘要（后者不是错误） |
| 改配置后没生效 | `route.version` / `channel.version` | 在途消息用的是入队快照；工作流计时最多 60 秒对齐 |

::: tip 把现场一次性抓齐
```bash
curl -sS "$BASE/v1/messages/msg_…" -H "Authorization: Bearer $TOKEN"
curl -sS "$BASE/v1/admin/runs/run_…" -H "Authorization: Bearer $TOKEN"
curl -sS "$BASE/v1/admin/dead-letters?limit=10" -H "Authorization: Bearer $TOKEN"
curl -sS "$BASE/v1/admin/metrics/summary?window=1h" -H "Authorization: Bearer $TOKEN"
```
四份输出基本能覆盖「消息—运行—死信—趋势」四个层面。
:::

相关内容：[工作流总览](/workflow/) 讲执行模型，[运维与调试](/workflow/debugging) 讲编辑器里的调试手段，[API 参考](/api/reference) 给全部端点与错误码。
