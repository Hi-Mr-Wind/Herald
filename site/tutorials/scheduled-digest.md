---
title: 定时汇总与延迟发送
description: 用 schedule 触发器每天 9:00 跑一次工作流，用 digest 把窗口内的重复告警合并成一条摘要，并分清 wait-until 与 delay。
---

# 定时汇总与延迟发送

> 目标：让 Herald 自己按点干活——一条每天 9:00 触发的工作流，和一条把窗口内同组告警合并成一条摘要的策略路由。
> 前置条件：Herald 已启动，`$BASE` / `$TOKEN` 就绪，已有一个能收消息的渠道（下例用 `ch-dingtalk`，建法见[写出第一个工作流](/tutorials/workflow-basics)）。

## 1. schedule 触发器：每到点 = 一次运行

工作流的触发器写在 `spec.trigger` 里。`schedule` 是**真调度**（robfig/cron 标准解析 + 后台计时），不是占位配置——保存即按 cron 运行。

```json
{
  "trigger": {
    "type": "schedule",
    "config": { "cron": "0 9 * * *", "timezone": "Asia/Shanghai", "input": { "seed": "daily-report" } }
  }
}
```

| 字段 | 必填 | 缺省 | 说明 |
|---|---|---|---|
| `cron` | 是 | — | **5 段**：分 时 日 月 周；支持 `@every 1m`、`@hourly` 等描述符，解析失败 400 |
| `timezone` | 否 | 系统时区 | cron 求值时区（IANA 名，如 `Asia/Shanghai`），非法 400 |
| `input` | 否 | `{}` | 每次触发运行的 payload（JSON object，非 object 400） |

调度语义要记住四条：

1. **每次到点创建一条消息锚点**：payload = `config.input`，并注入变量 `schedule_fired_at`（cron 计划触发时刻，RFC3339），运行锚定这条 `message_id`，历史可查；
2. **错过不补**：计时只排「当前时刻之后的下一个触发点」，进程停机期间错过的点不补跑；
3. **对齐有延迟**：启动时 + 每 60 秒扫描路由，改 `cron` / `timezone` / `input` 会先撤旧计时再建新——所以改完最多 60 秒才生效；
4. **多实例各触发一次**：每个实例都持有自己的计时、每到点各触发一次，不做跨实例去重。要全局只跑一次，就单实例部署，或由外部调度器调 `api` 路由。

## 2. 写一条每天 9:00 的路由

```json
{
  "apiVersion": "herald/v1alpha1",
  "kind": "Pipeline",
  "metadata": { "id": "r-daily-report", "name": "每日运行报告" },
  "spec": {
    "trigger": {
      "type": "schedule",
      "config": { "cron": "0 9 * * *", "timezone": "Asia/Shanghai",
                  "input": { "seed": "daily-report", "title": "每日运行报告",
                             "content": "9:00 例行检查：错误率 0.01%，无未处理死信" } }
    },
    "nodes": [
      { "id": "s-report", "type": "send", "with": { "channel": "ch-dingtalk" } }
    ],
    "edges": []
  }
}
```

::: warning send 的 template 只管节点输出
`send.with.template` 的渲染结果只写进节点输出的 `text`（用于运行记录与预览），**不改变实际发出的内容**——出站内容是消息里的 payload。要改写它，用 [script 的 apply](/workflow/nodes/script) 或直接在 `notify` 的 `payload` 里给。
:::

`trigger.config.input` 就是这次运行的 payload，也直接决定钉钉看到的内容（钉钉取 `payload.content`，缺省回退 `payload.title`）——所以定时报告的内容写在 `input` 里，不用在工作流里拼字符串。想让内容随数据变化（查库存、算成功率），在 `send` 前加一个 `script` 节点、用 `apply: true` 改写 `payload.content`。存成 `daily.json` 后校验并保存：

```bash
{ printf '{"workflow":'; cat daily.json; printf '}'; } > daily-validate.json

curl -sS -X POST "$BASE/v1/admin/workflow/validate" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d @daily-validate.json
# → {"valid":true}

{ printf '{"id":"r-daily-report","name":"每日运行报告","enabled":true,"workflow":'; cat daily.json; printf '}'; } > daily-route.json

curl -sS -X POST "$BASE/v1/admin/routes" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d @daily-route.json
```

你应该看到 `201` 与路由对象：`workflow` 已落库，`channel_ids` 自动补成 `["ch-dingtalk"]`。此时计时器已经挂上，等到下一个 9:00 就会自己跑。

## 3. 先手动触发一次，确认工作流本身没问题

不要等到明早才发现内容或 cron 写错。对同一条路由 `POST /v1/notify` 会立刻创建一次运行——它绕过 cron，用你给的 payload：

```bash
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-daily-report","idempotency_key":"daily-manual-1","payload":{"seed":"manual","title":"手动验证"}}'
```

你应该看到 `202`，然后用运行记录核对：

```bash
curl -sS "$BASE/v1/admin/routes/r-daily-report/runs" -H "Authorization: Bearer $TOKEN"
curl -sS "$BASE/v1/admin/runs/run_…" -H "Authorization: Bearer $TOKEN"
```

`nodes` 里只有 `s-report` 一条：`status=succeeded` 且输出带 `delivery_id`；消息详情里能看到钉钉渠道的投递行。

::: warning 手动触发不会带 `schedule_fired_at`
这个变量只由 cron 路径注入。手动触发时它不存在，表达式或模板里引用会得到空串——别把它放进给人看的文案（放进 `metadata` 或日志更合适）。
:::

## 4. 让它真的按 cron 跑一次

把 cron 临时改成每分钟，验证计时链路（改完最多 60 秒生效，再加一次触发时间，耐心等两分钟）：

```bash
# 把 daily.json 里的 "cron": "0 9 * * *" 改成 "cron": "@every 1m"，重新拼 body
{ printf '{"name":"每日运行报告","enabled":true,"workflow":'; cat daily.json; printf '}'; } > daily-put.json

curl -sS -X PUT "$BASE/v1/admin/routes/r-daily-report" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d @daily-put.json
```

等一会儿再查 `runs`，你会看到新的运行，且它们的 `input.variables.schedule_fired_at` 有值：

```json
{ "input": { "payload": { "seed": "daily-report", "title": "每日运行报告" },
             "variables": { "schedule_fired_at": "2026-11-28T09:00:00+08:00" } } }
```

验证完记得改回 `0 9 * * *` 再 PUT 一次（同理，撤销也在 60 秒内生效）。

## 5. digest：把窗口内的重复告警合并成一条

定时解决「什么时候发」，digest 解决「一次发多少」。它是 `POST /v1/notify` 上的可选字段，**消息级 opt-in**，不开的请求行为完全不变：

```json
{
  "digest": {
    "window": "5m",
    "key": "payload.alert_name",
    "template": "「{{.key}}」5 分钟内 {{.count}} 条：{{.summary}}"
  }
}
```

| 字段 | 说明 |
|---|---|
| `window` | Go duration（`"5m"` / `"30s"`），缺省 `5m`；须 > 0、≤ 1h，且不超过设置 `digest_max_window_minutes`（缺省 60 分钟） |
| `key` | expr 分组表达式（环境同策略：`payload` / `variables` / `priority` / `target`）；同 key 合并，**留空 = 按 route_id 分组** |
| `template` | 摘要文案（`text/template`，可选，缺省内置）。变量：`.key` `.count` `.summary` `.lines` `.route` `.window` |

校验失败一律 400：`window` 非法/非正/超限（含把 `digest_max_window_minutes` 设成 0 禁用后的请求）、`key` 表达式编译失败、`template` 语法错误。准备一条**策略路由**（不是工作流路由）：

```bash
curl -sS -X POST "$BASE/v1/admin/routes" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"r-alert-policy","name":"告警降噪","strategy":"fanout","channel_ids":["ch-dingtalk"]}'
```

然后连发三条同组告警（只改幂等键与标题）：

```bash
for i in 1 2 3; do
  curl -sS -X POST "$BASE/v1/notify" \
    -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
    -d "{\"route_id\":\"r-alert-policy\",\"idempotency_key\":\"digest-demo-$i\",
         \"payload\":{\"alert_name\":\"cpu_high\",\"title\":\"CPU 高水位 node-$i\"},
         \"digest\":{\"window\":\"2m\",\"key\":\"payload.alert_name\",
                     \"template\":\"「{{.key}}」2 分钟内 {{.count}} 条：{{.summary}}\"}}"
done
```

## 6. 三个阶段的预期

| 阶段 | 消息状态 | 你会看到 |
|---|---|---|
| 窗口内第一条 | `queued → sent` | 照常即时投递，窗口从这一刻开启 |
| 窗口内后续 | `waiting` | 不投递，记录在库可查；投递行 `waiting`，`next_attempt_at` = 窗口结束时刻 |
| 窗口结束 | 原消息 `suppressed` | 合并出一条**摘要消息**投递；原消息投递行 `suppressed`，`last_error` 写着 `已并入摘要 msg_…` |

逐条核对：

```bash
curl -sS "$BASE/v1/messages/msg_…" -H "Authorization: Bearer $TOKEN"
# 窗口内的第 2 条：status=waiting，deliveries[0].status=waiting

curl -sS "$BASE/v1/admin/messages?route_id=r-alert-policy&limit=10" -H "Authorization: Bearer $TOKEN"
# 窗口结束后：两条 suppressed + 一条新的摘要消息
```

摘要消息的内容形态：`payload = {title: 模板渲染结果, content: 摘要行换行拼接, count: N}`，`variables.digest = true`（继承首条的 app / route / format / targets / priority，不带 attachments 与 callback）。摘要消息本身走完整原链路（outbox、at-least-once、幂等键防重复），只是跳过策略去重窗口。进程重启会丢内存里的窗口桶，所以还有一层兜底：每 60 秒扫描 `waiting` 且 digest 元数据已超窗的消息，直接合并。相关设置键是 `digest_max_window_minutes`（缺省 60，**0 = 禁用整个功能**）与 `digest_flush_interval_seconds`（缺省 30，内存桶合并周期）。

::: danger 工作流路由不支持 digest
带 `workflow` 的路由请求 digest 会直接 `400`：`engine: digest 聚合摘要暂不支持工作流路由`。要在工作流里降噪，请在**入口之前**做（业务侧或一条前置的策略路由），不要试图在工作流里挂 digest。
:::

## 7. wait-until 还是 delay

两者都让运行挂起、都计入 `limits.deadline`（缺省 10 分钟），区别只在「怎么算出唤醒时刻」：

| | `delay` | `wait-until` |
|---|---|---|
| 语义 | 等一段**时长** | 等到某个**时刻** |
| 字段 | `duration`（Go duration） | `at` \| `daily` \| `expr` 三选一（+ `timezone`） |
| 到点计算 | `now + duration` | 绝对时刻；`daily: "09:00"` 取下一个该时刻 |
| 目标时刻已过 | 不适用 | **立即通过**，输出 `{"waited":false}` |
| 正常等到 | 输出 `{"duration":…, "wake_at_ms":…}` | 输出 `{"waited":true, "until":"<RFC3339>"}` |
| 典型用途 | 固定间隔（10 分钟确认窗口、重试退避） | 对齐墙上时间（早上 9 点、告警截止时刻） |

```json
{ "id": "w-morning", "type": "wait-until", "with": { "daily": "09:00", "timezone": "Asia/Shanghai" } }
```

选择原则：**间隔固定用 `delay`，对齐钟点用 `wait-until`**。等到远期时刻（比如 `daily` 到明天）必须把 `limits.deadline` 放大到覆盖等待时长（如 `"deadline": "24h"`），否则节点以「等待到 … 超出运行 deadline」失败。

## 如果卡住了

- 保存返回 `400 触发器类型 "…" 非法`：`trigger.type` 只认 `api` / `schedule` / `webhook` / `event` / `mqtt`，其中 `webhook` 与 `event` 尚未接线，别用。
- 保存返回 cron / timezone / input 相关 400：先把 `cron` 换成 `@every 1m` 排除表达式问题，再补 `timezone`。
- 到了点却没运行：路由被禁用、进程期间停过（错过不补）、或改动后还没到 60 秒对齐；查 `GET /v1/admin/routes/{id}` 的 `enabled` 与运行列表。
- digest 请求 400：先看 `window` 是否 ≤ 1h 且 ≤ 设置上限，再看 `key` 表达式能否编译（`payload.alert_name` 这类最稳）。
- 原消息一直是 `waiting`：窗口还没结束，或 `digest_flush_interval_seconds` 未到；超过「窗口 + 60 秒」仍是 `waiting` 就查进程日志。

延伸阅读：[触发器](/workflow/triggers)、[wait-until 节点](/workflow/nodes/wait-until)、[delay 节点](/workflow/nodes/delay)、[投递策略规范](/reference/policy)。
