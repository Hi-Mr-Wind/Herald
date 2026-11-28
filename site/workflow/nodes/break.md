---
title: break 跳出循环
description: "在循环体或兜底分支里达成目的就提前收工：loop 输出 {iteration, broken: true}，走 done 线继续下游。"
---

# break · 跳出循环

> 循环体里的"成了就停"出口：执行到它（或它的条件为真）就结束迭代，[loop](/workflow/nodes/loop) 提前成功收工。

**输出**：`{"break": true}`（跳出）或 `{"break": false}`（条件为假，本节点 succeeded 后继续本轮）

## 在画布上怎么配

[![break 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/break.jpg)](/shots/nodes/break.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **表达式**：留空 = 执行到就跳出；填了则求值为真才跳出。
- 它必须放在某个 `loop` 的循环体（或兜底分支）里，画布上回连 loop 的 `body` 边收尾。
- 跳出后 `loop` 提前成功，输出 `{iteration, broken: true}`，走 `done` 线继续。

## 什么时候用

- **重试直到成功**：某轮发成功了，剩下的轮次不必再跑。
- 列表里**找第一个命中项**，命中即停。
- 兜底分支里判定"重试也没用，别再转了"。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `expr` | 表达式 | 否 | 空 = 无条件跳出 | 求值为真则跳出；为假则本节点 succeeded（`{"break": false}`），循环体继续 |

`expr` 用完整表达式环境：`item`/`index`（当前项与轮次）、`nodes.<id>.<字段>`、`payload` 都可以引用；
整个 `with` 也可以不写——`{ "type": "break" }` 就是"执行到即跳出"。

## 定位：只能在循环体或兜底分支里

- 合法位置：某个 loop 的 `with.body` 成员，或该 loop 的兜底分支（`error` 边可达的下游）里的节点。
- 其他位置 → 400：`break 节点 "br" 必须位于 loop 的循环体或兜底分支内`。
- 兜底分支里的 break **不要画回边**：它不是 body 成员，body 回边会 400（`是 body 边，但 … 不是 loop 或 body 成员`）。

## 输出契约

| 情形 | break 输出 | 循环 |
|---|---|---|
| `expr` 缺省 | `{"break": true}` | 立即跳出 |
| `expr` 为真 | `{"break": true}` | 立即跳出 |
| `expr` 为假 | `{"break": false}` | 本节点 succeeded，按出边继续本轮 |
| `expr` 求值失败（非 bool / 引用错误） | 节点失败 | 走 `error` 兜底，否则循环失败 |

## 跳出之后

1. 当前迭代立即结束，**剩余迭代不跑**，也不补跑。
2. loop 输出 `{"iteration": N, "broken": true}`，N = 跳出那一轮的序号（从 1 起算，第 3 轮跳出即 3）。
3. loop 沿 `done` 线继续下游。
4. 兜底分支里的 break 同样让 loop **提前成功**，不是失败。
5. 未执行的轮次没有任何 body 记录——`node_run` 里只有真跑过的 `(节点, 迭代序号)`。

## 出边：没有真实出边

- break 不连接后续逻辑：画了任何出边 → 400（`break 节点 "br" 不能有出边（跳出即收工）`）。
- 唯一例外：body 成员把它 `when: "body"` 的边指回所属 loop，纯作画布上的视觉收尾（校验放行，不产生激活）。
- 与 `done` 线的关系：`done` 是 **loop 的出边**，不是 break 的。break 只负责让 loop 提前收工，
  "循环结束后去哪"由 loop 的 `done` 边决定；break 自己永远不直接连下游。

## 最小示例

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "l1", "type": "loop", "with": { "count": 5, "body": ["s1", "br"] } },
    { "id": "s1", "type": "send", "with": { "channel": "im-ops" } },
    { "id": "br", "type": "break" }
  ],
  "edges": [
    { "from": "l1", "to": "s1", "when": "body" },
    { "from": "s1", "to": "br", "when": "body" },
    { "from": "br", "to": "l1", "when": "body" }
  ]
}
```

`br` 没有 `expr`：第一轮发完就跳出，`l1` 输出 `{"iteration": 1, "broken": true}`，后 4 轮不跑。

## 完整示例：重试直到成功

5 轮「发送（等回执）→ 成功就 break → 失败走兜底 delay 30s 后再来一轮」。

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "retry", "type": "loop", "with": {
        "count": 5, "maxIterations": 5, "body": ["send_try", "br_done"] } },
    { "id": "send_try", "type": "send", "with": {
        "channel": "sms-oncall", "await": true, "target": "oncall-1",
        "template": "{{ .payload.title }}（第 {{ .index }} 次尝试）" } },
    { "id": "br_done", "type": "break", "with": { "expr": "nodes.send_try.delivery_id != ''" } },
    { "id": "eh", "type": "error-handler" },
    { "id": "wait_next", "type": "delay", "with": { "duration": "30s" } },
    { "id": "report", "type": "send", "with": {
        "channel": "im-ops", "template": "循环结束，共 {{ .nodes.retry.iteration }} 轮" } }
  ],
  "edges": [
    { "from": "retry", "to": "send_try", "when": "body" },
    { "from": "send_try", "to": "br_done", "when": "body" },
    { "from": "br_done", "to": "retry", "when": "body" },
    { "from": "send_try", "to": "eh", "when": "error" },
    { "from": "eh", "to": "wait_next" },
    { "from": "retry", "to": "report", "when": "done" }
  ]
}
```

跑起来是这样：

| 轮次 | 发生什么 |
|---|---|
| 成功的一轮 | `send_try` 成功 → 激活 `br_done` → 条件为真 → 跳出；`retry` 输出 `{"iteration": N, "broken": true}` → 沿 `done` 到 `report` |
| 失败的一轮 | `send_try` 失败 → `br_done` 被跳过（失败节点不走空边）→ `eh` 收下失败上下文 → `wait_next` 挂起 30s → 唤醒后本轮收尾、进下一轮 |
| 5 轮全失败 | 循环正常跑完，`retry` 输出 `{"iteration": 5}`（没有 `broken` 键），下游需自行区分"跳出"与"耗尽" |

## 行为细节与坑

- `expr` 为假时 break 是**普通成功节点**：继续沿它的出边走本轮剩余成员；它若是末位成员，本轮自然收尾进下一轮。
- loop 自己的记录是 `succeeded`（跳出是成功收工，不是 `skipped`）；断点续跑按 `(break 节点, 迭代序号)` 记录，已跳出的循环记录是完成态，重跑不会重开循环。
- 与 `delay` / `send(await)` / [wait-until](/workflow/nodes/wait-until) 组合：挂起唤醒后 break 照常生效；
  注意等待时长计入 `limits.deadline`。
- 别把 break 当分支节点用：它没有出边，只能表达"停"，分流用 [condition](/workflow/nodes/condition)。
- 跳出与耗尽都会让 loop 成功；要做"耗尽告警"，在兜底分支里按 `index` 判最后一轮，或读 loop 输出的 `broken` 键（只有跳出时才有）。

## 相关

- [loop 循环](/workflow/nodes/loop)
- [send 发送](/workflow/nodes/send) / [error-handler 错误处理](/workflow/nodes/error-handler) / [delay 延迟](/workflow/nodes/delay)
- [wait-until 定时等待](/workflow/nodes/wait-until) / [表达式与数据流](/workflow/expressions)
