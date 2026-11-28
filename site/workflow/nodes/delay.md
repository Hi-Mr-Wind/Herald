---
title: delay 延迟
description: 让节点等一段时长（Go 时长字符串）再继续；等待期间运行挂起，到期由调度器唤醒续跑。
---

# delay · 延迟

> delay 只回答一个问题："过多久再往下走"——它不关心现在几点。

**输出**：`{"duration": "5m", "wake_at_ms": 1764300000000}`

## 在画布上怎么配

[![delay 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/delay.jpg)](/shots/nodes/delay.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **时长**：Go 时长字符串，如 `30s` / `10m` / `1h30m`。
- 等待计入运行 `limits.deadline`，跨小时等待要同步放大 deadline。

## 什么时候用

- 告警先压几分钟再发，给噪声一点自愈时间。
- 重试链路里的退避：失败 → delay → 再试一次。
- 让两条发送错开，避免同一秒刷屏。
- 批量操作之间留间隔，别把对方接口打满。
- 需要"到某个时刻"而不是"过多久"→ 用 [wait-until](/workflow/nodes/wait-until)。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `with.duration` | string | 是 | — | Go 时长字符串，如 `500ms` / `90s` / `5m` / `1h30m` |

`duration` 是**字面量**，不做表达式求值：单位支持 `ns` / `us`（`µs`）/ `ms` / `s` / `m` / `h`，可组合（`2h45m`）。负数也能解析，但非正时长立即成功。

`with.duration` 缺失或无法解析 → 保存期 400：

```text
delay 节点 "d1" 缺少 with.duration
delay 节点 "d1" 的 with.duration 无法解析: time: invalid duration "5 min"
```

## 最小示例

```json
{ "id": "d1", "type": "delay", "with": { "duration": "5m" } }
```

只有 delay 一个节点的图能通过校验，但什么也不发。实际用法是接在触发器（或上游节点）后面，下游再接 `send` 或别的节点。

## 输出与下游引用

| 键 | 类型 | 说明 |
|---|---|---|
| `duration` | string | 原样回显 `with.duration` |
| `wake_at_ms` | number | 唤醒时刻，Unix 毫秒 |

- 挂起期间 `node_run.output` 里已经有这两个键，`GET /v1/admin/runs/{id}` 能看到"它准备什么时候醒"。
- 干跑不等待：输出是 `{"duration": "5m", "dry_run": true}`（没有 `wake_at_ms`）。
- 下游可引用 `nodes.d1.wake_at_ms` / `nodes.d1.duration`；直接用 `{{.nodes.d1.wake_at_ms}}` 渲染时间戳。

## 完整示例

```json
{
  "trigger": { "type": "api" },
  "limits": { "deadline": "15m" },
  "nodes": [
    { "id": "c1", "type": "condition", "with": { "expr": "priority == 'urgent'" } },
    { "id": "d1", "type": "delay", "with": { "duration": "5m" } },
    { "id": "s1", "type": "send", "with": { "channel": "ch-dingtalk", "template": "[urgent] {{.payload.title}}" } },
    { "id": "s2", "type": "send", "with": { "channel": "ch-email", "template": "{{.payload.title}}" } },
    { "id": "eh1", "type": "error-handler" }
  ],
  "edges": [
    { "from": "c1", "to": "d1", "when": "true" },
    { "from": "c1", "to": "s2", "when": "false" },
    { "from": "d1", "to": "s1" },
    { "from": "s1", "to": "eh1", "when": "error" }
  ]
}
```

紧急告警先等 5 分钟再发群，普通告警立刻走邮件——两条分支互不阻塞，但同一运行内节点仍按 `spec.nodes` 顺序逐个推进。等待 5 分钟会占掉运行 deadline 的一部分，所以 `deadline` 放到 15m。

## 行为细节与坑

- **挂起与续跑**：到点前节点是 `waiting`、运行也是 `waiting`（带 `WakeAt`，租约释放），到期由调度器唤醒续跑。断点续跑以 `node_run` 记录为准：记录里的 `wake_at_ms` 未到就继续等，到点即成功，输出保持挂起时落账的值。
- **不阻塞别的分支**：一个节点返回 `waiting` 后，本轮继续推进其它就绪节点；全部推进完才把运行置为 `waiting`。
- **等待计入 deadline**：`now + duration` 超过运行 `limits.deadline`（缺省 10m）→ 节点失败 `延迟 5m 唤醒时间超出运行 deadline`。长等待必须放大 `limits.deadline`（例如 `"deadline": "15m"`）。
- **非正时长立即成功**：`0s`、`-5m` 都会成功返回，`wake_at_ms` 是当前时刻的毫秒值——不需要为"可能为 0"特判。
- **duration 不能从数据算**：它不是表达式，`payload.timeout` 这类写法跑不通。要按数据决定等多久，用 [wait-until](/workflow/nodes/wait-until) 的 `expr`。
- **loop 内按迭代等待**：body 里的 delay 每次迭代都会挂起一次、到期续跑；`maxIterations` 与 deadline 都要把总等待时长算进去。
- **dry-run 不等待**：干跑立即成功并带 `dry_run: true`，用来验证接线而不是验证时长。
- **出边标签**：delay 的出边只能是**空标签**或 `error`；`error` 边的目标必须是 [error-handler](/workflow/nodes/error-handler)。

## 相关

- [wait-until 定时等待](/workflow/nodes/wait-until)
- [loop 循环](/workflow/nodes/loop)
- [error-handler 错误处理](/workflow/nodes/error-handler)
- [表达式与数据流](/workflow/expressions)
