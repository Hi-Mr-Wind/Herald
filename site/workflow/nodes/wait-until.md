---
title: wait-until 定时等待
description: 等到某个具体时刻（绝对时刻、每天的时间点或表达式算出的时刻）再继续，等待跨重启可续跑。
---

# wait-until · 定时等待

> delay 等"一段时长"，wait-until 等"一个时刻"——到点才往下走，而不是从现在起数多久。

**输出**：目标时刻已过 → `{"waited": false}`；真的等到了 → `{"waited": true, "until": "2026-12-01T09:00:00+08:00"}`

## 在画布上怎么配

[![wait-until 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/wait-until.jpg)](/shots/nodes/wait-until.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **三种模式**：`at`（绝对时刻）/ `daily`（每天几点）/ `expr`（表达式求值成时刻），三选一。
- **时区**：IANA 名，影响 `daily` 与不带偏移的 `at`。
- 跨天等待要把 `limits.deadline` 放大到 24h 以上。

## 什么时候用

- 固定时刻的提醒：等到 `payload.deadline` 再发催办。
- 运行内等到"下一个整点 / 下一个 9 点"，再统一发一批。
- 需要幂等闸门：时刻已过就直接通过（`waited: false`）。`at` 这类固定字面量重复执行不会重复等待；`daily` 每次都会重算下一个时刻。
- 跨天等待（如等到明天 9 点），愿意把 `limits.deadline` 放大到覆盖等待。
- 真正的周期性调度（每天 9 点各触发一次）请用 `schedule` 触发器，见[触发器](/workflow/triggers)。

## 字段

`at` / `daily` / `expr` **三选一必填**，`timezone` 可选。

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `with.at` | string | 三选一 | — | 绝对时刻字面量：`2026-12-01 09:00:00` 或 `2026-12-01T09:00:00`（无偏移，按 `timezone`），也接受 RFC3339 `2026-12-01T09:00:00+08:00`（**带偏移则偏移优先**） |
| `with.daily` | string | 三选一 | — | `HH:MM`，取**下一个**该时刻：今天还没到 → 今天；已过或恰好等于 → 明天 |
| `with.expr` | string | 三选一 | — | 表达式求值为时刻：字符串按 `at` 的两种格式解析，数字按 **unix 秒**（小数截断） |
| `with.timezone` | string | 否 | 系统时区 | IANA 名（如 `Asia/Shanghai`）；作用于 `daily` 与**无偏移**的 `at` / `expr` 字符串 |

静态校验能挡住字面量错误（保存期 400，文案以 `internal/flow/validate.go` 为准）：

```text
wait-until 节点 "w1" 缺少 with.at / with.daily / with.expr（三选一）
wait-until 节点 "w1" 的 with.at / with.daily / with.expr 只能三选一
wait-until 节点 "w1" 的 with.daily 必须为 HH:MM
wait-until 节点 "w1" 的 with.timezone 非法: unknown time zone Asia/Shanghia
wait-until 节点 "w1" 的 with.at 时刻 "2026-12-01" 无法解析（期望 2026-12-01 09:00:00 风格（配 timezone）或 RFC3339 2026-12-01T09:00:00+08:00）
```

## 最小示例

```json
{ "id": "w1", "type": "wait-until", "with": { "at": "2026-12-01 09:00:00", "timezone": "Asia/Shanghai" } }
```

三种写法都指向"等到某个时刻"，选一种：

| 场景 | `with` |
|---|---|
| 等到某个绝对时刻 | `{"at": "2026-12-01T09:00:00+08:00"}` |
| 等到下一个 9 点 | `{"daily": "09:00", "timezone": "Asia/Shanghai"}` |
| 等到数据里给的时刻 | `{"expr": "payload.deadline", "timezone": "Asia/Shanghai"}` |

`expr` 是"等到 payload 里的截止时刻再发"的标准写法，`payload.deadline` 可以是 RFC3339 字符串，也可以是 unix 秒：

```json
{ "id": "w1", "type": "wait-until", "with": { "expr": "payload.deadline", "timezone": "Asia/Shanghai" } }
```

## 输出与下游引用

| 场景 | 节点输出 |
|---|---|
| 目标时刻已过（含恰好等于当前时刻） | `{"waited": false}` |
| 正常等到 | `{"waited": true, "until": "<RFC3339>"}`，`until` 是**解析后**的目标时刻 |
| dry-run | `{"waited": false, "dry_run": true}`（不等待） |

- 下游可引用 `nodes.w1.waited` / `nodes.w1.until`，比如回执里用模板渲染 `{{.nodes.w1.until}}` 表示定时送达的时刻。
- 挂起期间 `node_run.output` 已写 `{"until": "...", "wake_at_ms": 毫秒}`，`GET /v1/admin/runs/{id}` 能看到锚点；续跑时沿用挂起时落账的 `until` 字符串，跨重启与时区渲染都稳定。

## 完整示例

每天早上 9 点发日报：业务在 9 点前触发一次路由，运行内等到下一个 9 点再发。

```json
{
  "trigger": { "type": "api" },
  "limits": { "deadline": "26h" },
  "nodes": [
    { "id": "w1", "type": "wait-until", "with": { "daily": "09:00", "timezone": "Asia/Shanghai" } },
    { "id": "s1", "type": "send", "with": { "channel": "ch-dingtalk", "template": "日报：{{.payload.title}}（{{.nodes.w1.waited}} / {{.nodes.w1.until}}）" } },
    { "id": "s2", "type": "send", "with": { "channel": "ch-email", "template": "{{.payload.title}}" } },
    { "id": "eh1", "type": "error-handler" }
  ],
  "edges": [
    { "from": "w1", "to": "s1" },
    { "from": "s1", "to": "s2" },
    { "from": "s2", "to": "eh1", "when": "error" }
  ]
}
```

等到"下一个 9 点"最多要跨一天，所以 `limits.deadline` 放到 26h。如果目标是"每天 9 点各跑一次"，别用这条：那应该交给 `schedule` 触发器（cron `0 9 * * *`），每次到点新建一次运行。

## 行为细节与坑

- **解析失败 = 节点失败，不挂起**：`expr` 求值报错、结果类型不对（布尔 / 对象）、字符串无法解析成时刻，都直接 `failed`，走 `error` 边或运行失败。
- **已过时刻立即通过**：`at` 已过、或 `expr` 算出过去时刻 → `{"waited": false}` 立刻继续。这让节点天然幂等，也意味着 `loop` 里第二轮执行同一个 `at` 节点通常不会真等。
- **daily 每轮重算**：`daily` 每次都取"下一个该时刻"，所以循环内每轮都会等到下一个 9 点；`at` 是固定字面量，过点后就一直立即通过。
- **等待计入 deadline**：目标时刻晚于运行 `limits.deadline`（缺省 10m）→ 节点失败 `等待到 2026-12-01T09:00:00+08:00 超出运行 deadline（limits.deadline 需覆盖等待时长）`。跨天等待请显式放大（如 `"deadline": "26h"`）。
- **挂起/续跑与 delay 同机制**：未到点 → 节点 `waiting`、运行 `waiting` + `WakeAt`，到期由调度器唤醒；断点续跑以 `node_run` 记录为准，`until` 输出稳定。
- **本轮不阻塞**：一个节点返回 `waiting` 后，运行继续推进其它就绪节点，全部推进完才把运行置为 `waiting`。
- **时区只影响解析**：`timezone` 决定无偏移字符串与 `daily` 的解释；RFC3339 自带偏移时以偏移为准。
- **`expr` 的数字是秒**：`payload.deadline = 1764550800` 表示 unix 秒（不是毫秒）；传毫秒会得到离谱的未来时刻，然后被 deadline 护栏拦下。
- **出边标签**：wait-until 的出边只能是**空标签**或 `error`；`error` 边的目标必须是 [error-handler](/workflow/nodes/error-handler)。

## 相关

- [delay 延迟](/workflow/nodes/delay)
- [触发器](/workflow/triggers)
- [表达式与数据流](/workflow/expressions)
- [error-handler 错误处理](/workflow/nodes/error-handler)
