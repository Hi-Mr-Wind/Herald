---
title: 节点一览
description: Herald 工作流的 13 种已实现节点：一句话作用、输出形状、按用途分组、执行模型与选型决策表。
---

# 节点一览

> 这是节点手册首页。读完你能回答两个问题：某个需求该用哪个节点；一个节点跑完会给下游留下什么形状的数据。
>
> 每个节点页都配了一张**控制台实拍**：选中节点后的画布与右侧配置表单，照着填即可。

**先说结论**：能用 `send` + `condition` 解决的，别上 `fanout` + `merge`；能用 `merge` 的 `k` 判定的，别在 `script` 里自己数。节点越少，断点续跑和排障越省事。

## 13 种节点

| type | 一句话作用 | 输出形状 | 文档 |
|---|---|---|---|
| `send` | 把消息交给一个渠道实例，可等回执 | `{"delivery_id", "text"?}`，`await` 到终态后补 `external_id` | [send](/workflow/nodes/send) |
| `condition` | 布尔判断，二选一出边 | `{"result": <bool>}` | [condition](/workflow/nodes/condition) |
| `switch` | 按字符串值多路分流 | `{"value": "命中的 case 键"}` | [switch](/workflow/nodes/switch) |
| `transform` | 表达式求值造新数据 | 表达式结果（任意 JSON） | [transform](/workflow/nodes/transform) |
| `template` | Go 模板渲染一段文案 | `{"text": "渲染后的文案"}` | [template](/workflow/nodes/template) |
| `script` | 在 goja 沙箱里跑 JS 做计算 | `return` 值（`undefined`/`null` → `{}`） | [script](/workflow/nodes/script) |
| `loop` | 串行迭代 body 子图 | `{"iteration": N}`，`break` 跳出时带 `broken: true` | [loop](/workflow/nodes/loop) |
| `break` | 达成目的即跳出所属循环 | `{"break": <bool>}` | [break](/workflow/nodes/break) |
| `fanout` | 把多条入边并成一份数据再分发 | payload / 前驱 output / `{"<前驱id>": <output>}` | [fanout](/workflow/nodes/fanout) |
| `merge` | 汇合分支；`k>0` 时定数提前放行 | `k=0` → 前驱归并 map；`k>0` → `{"succeeded","failed","k","total"}` | [merge](/workflow/nodes/merge) |
| `delay` | 等固定时长后继续 | `{"duration", "wake_at_ms"}` | [delay](/workflow/nodes/delay) |
| `wait-until` | 等到某个时刻（含每天某时刻） | 等待中 `{"until","wake_at_ms"}`；完成 `{"waited":true,"until"}` 或 `{"waited":false}` | [wait-until](/workflow/nodes/wait-until) |
| `error-handler` | 失败兜底分支的入口 | `{"error", "failed_node", …失败节点输出}` | [error-handler](/workflow/nodes/error-handler) |

`ai.*`（summarize/translate/classify/generate）、`subflow`、`wait-ack` 目前**尚未实现**，不在当前节点集内。

## 按用途分组

| 分组 | 节点 | 你用它做什么 |
|---|---|---|
| 控制流类 | `condition` `switch` `loop` `break` `merge` `error-handler` | 决定谁执行、执行几次、失败往哪走 |
| 数据类 | `transform` `template` `script` `fanout` | 造值、渲染文案、把多路输入并成一份 |
| 时间类 | `delay` `wait-until` | 挂起运行，到点续跑 |
| 投递类 | `send` | 真正把消息交给渠道 |

两个节点是两栖的：`merge` 在 `k=0` 时是纯数据汇合、`k>0` 时是定数判定；`fanout` 归在数据类，但它同时是"分叉从这里开始"的标记。

## 执行模型

- **一次运行 = 入队时固化的 DSL 快照**：改路由不影响在途运行。
- **同一运行内按定义顺序逐个推进**：遇到 `delay`、`wait-until`、`send(await)` 会把该节点挂起，其它就绪节点继续走；全部就绪分支跑完才把运行置为 `waiting`，到期唤醒续跑。所以正确的说法是"分支互不阻塞，但单运行内顺序推进"——**没有并发执行**。
- **`limits.maxParallel` 缺省 16** 是运行级护栏，不是并发度开关：它不会让 `fanout` 的分支变成并发任务。
- **失败语义**：节点失败且没有 `error` 出边、也不被带 `k` 的 `merge` 吸收 → 运行失败。
- **边标签有严格约束**：`condition` → `true`/`false`/`error`；`switch` → case 键/`default`/`error`；`loop` → `body`/`done`/`error`；其余节点 → 空标签/`error`。`error` 边的目标**必须是** `error-handler`。
- **断点续跑以记录为准**：每个节点的输出落在 `node_run.output`，`loop` 的记录按（节点, 迭代）落；重跑不会重复已落账的计算。

## 我该用哪个节点

| 我想要…… | 用…… |
|---|---|
| 按一个值多路分叉（P1/P2/P3 各走一条） | [`switch`](/workflow/nodes/switch) |
| 二选一（是/否、有/无） | [`condition`](/workflow/nodes/condition) |
| 把消息真正发出去 | [`send`](/workflow/nodes/send) |
| 改数据、算一个新字段 | [`transform`](/workflow/nodes/transform)（表达式够用）或 [`script`](/workflow/nodes/script)（要写 JS 逻辑） |
| 渲染一段带变量的文案 | [`template`](/workflow/nodes/template) |
| 等固定时长再继续 | [`delay`](/workflow/nodes/delay) |
| 等到某个时刻 / 每天 9:00 | [`wait-until`](/workflow/nodes/wait-until) |
| 4 个渠道里 3 个成功就算成功 | [`merge`](/workflow/nodes/merge) 的 `with.k: 3` |
| 多路分支推进后再汇总结果 | [`fanout`](/workflow/nodes/fanout) + [`merge`](/workflow/nodes/merge) |
| 重试直到成功、最多 N 次 | [`loop`](/workflow/nodes/loop) + [`break`](/workflow/nodes/break) |
| 遍历列表逐项处理（收件人仍由渠道默认或消息 `targets` 决定） | [`loop`](/workflow/nodes/loop) 的 `with.over` |
| 失败要有降级路径 | [`error-handler`](/workflow/nodes/error-handler) + `error` 边 |

## 常见组合

| 组合 | 结构 | 看 |
|---|---|---|
| 广播 + 汇合 | `fanout` → `send`×N → `merge`（`k` 缺省） | [fanout](/workflow/nodes/fanout) · [merge](/workflow/nodes/merge) |
| 定数成功 + 兜底 | `send`×4 → `merge(k:3)` → `error-handler` → 补发 | [merge](/workflow/nodes/merge) · [error-handler](/workflow/nodes/error-handler) |
| 重试直到成功 | `loop(count:N) { send(await) → break(expr) }` | [loop](/workflow/nodes/loop) · [break](/workflow/nodes/break) |
| 分级路由 | `switch` → 各档一条 `send` | [switch](/workflow/nodes/switch) |
| 定时汇总 | `wait-until(daily)` → `loop(over)` → `send` | [wait-until](/workflow/nodes/wait-until) · [loop](/workflow/nodes/loop) |
| 失败降级 | 节点 `error` 边 → `error-handler` → 降级 `send` | [error-handler](/workflow/nodes/error-handler) |

每个组合的完整 JSON 见[常见模式配方](/workflow/patterns)。

## 下一步

- [表达式与数据流](/workflow/expressions) —— 节点之间怎么引用输出
- [工作流总览](/workflow/) —— DSL 顶层结构与执行生命周期
- [运维与调试](/workflow/debugging) —— 干跑、运行记录、断点续跑排查
- [常见模式配方](/workflow/patterns) —— 可以直接抄的组合
