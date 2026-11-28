---
title: merge 汇合
description: merge 汇合分支：k 缺省时等全部前驱终态并按前驱 id 归并输出；k>0 时成功分支数达到定数即提前放行，失败分支由它出终判。
---

# merge · 汇合

> `merge` 是汇合点：`k` 缺省时等所有入边分支终态再归并输出；`k>0` 时"成功分支数达到 k 就提前成功"，其余分支不再等。

**输出**：`k=0`/缺省 → `{"<前驱id>": <前驱 output>, …}`；`k>0` → `{"succeeded":[…],"failed":[…],"k":N,"total":M}`

`merge` 有两副面孔。`k` 缺省时它是纯数据节点：把几路输出按节点 id 归并成一份 map，与 [`fanout`](/workflow/nodes/fanout) 的多前驱行为同构。`k>0` 时它变成判定节点：给每个分支记成功或失败，并决定这次运行到底算不算过关。

## 在画布上怎么配

[![merge 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/merge.jpg)](/shots/nodes/merge.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **定数 k**：`0`（或留空）= 等全部分支终态；`k>0` = 成功 k 条即提前放行。
- 右侧会列出各条入边可引用的 `nodes.<id>.<字段>`，兜底文案可直接用。
- k 超过入边分支数会被校验拒绝。

## 什么时候用

- 多个渠道发同一条消息，"4 个发出去、3 个成功就算送达"。
- 多分支推进后要在一个点汇总结果，再决定下游（补发、升级、收工）。
- 分支会偶发失败，但单路失败不该直接判整个运行失败（纯数据汇合也用它）。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `with.k` | 整数 | 否 | `0` | 成功定数（quorum）。`0` = 等全部前驱终态；`>0` = 成功分支数 ≥ k 即提前成功 |

`with` 可整体省略（等同 `k: 0`）。校验（400）会拒绝：`k` 为负 → `merge 节点 "m" 的 with.k 不能为负（0=等全部前驱终态）`；`k` 超过入边分支数 → `merge 节点 "m" 的 with.k=3 超过入边分支数 2（定数永不可能达成）`；`k` 写成字符串（如 `"3"`）→ `节点 "m" 的 with 不是合法 JSON`。注意"分支数"按**入边来源节点去重**后算：同一个节点连两条边到同一个 `merge` 只算 1 个分支。

## 两种形态的输出契约

| 形态 | 节点输出 |
|---|---|
| `k=0` / 缺省 | `{"<前驱id>": <前驱 output>, …}`——所有前驱都在，键是节点 id |
| `k>0` | `{"succeeded": [节点id…], "failed": [节点id…], "k": N, "total": M}`，两个列表按节点 id **升序**，`total` = 分支数 |

`k>0` 时输出恰好是这四个键。被跳过、未启动、还在等（`waiting`）的分支两个列表里都不出现——它们既不计入定数，也不进输出。

## 分支状态怎么算

| 分支状态 | 判定 | 计数 |
|---|---|---|
| 成功 | 来源节点 `succeeded` **且** 来源→`merge` 的入边被激活 | 计入 k，列入 `succeeded` |
| 失败 | 来源节点 `failed` | 不计入 k，列入 `failed` |
| 跳过 | 来源节点 `skipped` | 两个列表都不列 |
| 在途 / 未启动 | `waiting` / `running` / 无运行记录 | 两个列表都不列，且**不算终态** |

"入边被激活"是关键：`condition` 走了 `true` 线时，它的 `false` 线即使连到 `merge` 也不算汇入——`merge` 只认真的把数据送过来的那条边。

## 什么时候放行

| 条件 | 行为 |
|---|---|
| 成功分支 ≥ k | **立即成功**，不等其余分支（`waiting` 的也不等） |
| 全部分支终态但成功 < k | **失败**，错误文本形如 `merge 定数未达成: 成功 2 条，要求 3 条（共 4 条分支）`，可接 `error` 边 |
| 成功 < k 且仍有分支非终态 | 节点写 `waiting`，唤醒后重新判定 |
| `k=0` / 缺省 | 等全部前驱终态后再归并（`succeeded`/`failed`/`skipped` 都算终态） |

## 提前放行会跳过什么

k 达成时，执行器还会把"明显不用再跑"的分支记为 `skipped`，省掉多余发送。范围很保守：

- **只跳纯分支节点**：节点尚未开始（没有运行记录），且它的下游闭包最终只汇入本 `merge`。
- **有其它下游就不跳**：节点还连着共享数据节点、共享汇点等"不是本 `merge`"的下游时，一律不跳。
- **已在途的不撤回**：`delay`、`send(await)` 已经在跑的照常跑完，投递照常收尾。
- **记录一旦落账就不重算**：续跑、或后续分支后来成功了，都不会改写已经写下的 `succeeded` / `failed`。

所以"靠 k 省发送"只在有分支还没轮到（被上游 `delay` / `await` 挡着）时成立；全是同步 `send` 时，它们通常在同一轮里已经跑完了。

## 与 error 边配合

- `merge` 自己失败（定数不足）时走它的 `error` 边，目标必须是 [`error-handler`](/workflow/nodes/error-handler)。
- `error-handler` 收到 `{error, failed_node: "m", …}`，并把失败节点（这里就是 `merge`）输出里的 `succeeded` / `failed` / `k` / `total` 一并并入自己的输出——兜底分支可以直接写 `nodes.eh.succeeded`、`nodes.eh.k`。
- 分支失败**不会直接炸运行**：分支没有 `error` 出边、且至少汇入一个 `k>0` 的 `merge` 时，失败被 `merge` 吸收（`output.failed` 就是它们），由 `merge` 落终判。
- 分支**有** `error` 出边时照旧走 error 兜底：兜底优先于定数吸收。

## 最小示例

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "a", "type": "transform", "with": { "expr": "'A'" } },
    { "id": "b", "type": "transform", "with": { "expr": "'B'" } },
    { "id": "m", "type": "merge", "with": { "k": 2 } }
  ],
  "edges": [{ "from": "a", "to": "m" }, { "from": "b", "to": "m" }]
}
```

两条都成功 → 输出 `{"succeeded": ["a","b"], "failed": [], "k": 2, "total": 2}`。

## 完整示例

4 个渠道发同一条告警、3 个成功即算送达。某路失败会被吸收；只剩 2 路成功时 `merge` 失败，兜底分支读定数明细，改发值班短信。

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "s_ding", "type": "send", "with": { "channel": "ch-dingding" } },
    { "id": "s_feishu", "type": "send", "with": { "channel": "ch-feishu" } },
    { "id": "s_wecom", "type": "send", "with": { "channel": "ch-wecom" } },
    { "id": "s_mail", "type": "send", "with": { "channel": "ch-mail" } },
    { "id": "m", "type": "merge", "with": { "k": 3 } },
    { "id": "eh", "type": "error-handler" },
    { "id": "note", "type": "template", "with": { "template": "定数未达成：成功 {{ json .nodes.eh.succeeded }} / 要求 {{ .nodes.eh.k }}，失败 {{ json .nodes.eh.failed }}（共 {{ .nodes.eh.total }} 分支）" } },
    { "id": "s_oncall", "type": "send", "with": { "channel": "ch-sms", "template": "{{ .nodes.note.text }}" } }
  ],
  "edges": [
    { "from": "s_ding", "to": "m" }, { "from": "s_feishu", "to": "m" },
    { "from": "s_wecom", "to": "m" }, { "from": "s_mail", "to": "m" },
    { "from": "m", "to": "eh", "when": "error" },
    { "from": "eh", "to": "note" },
    { "from": "note", "to": "s_oncall" }
  ]
}
```

三个渠道成功时 `m` 输出 `{"succeeded":["s_ding","s_feishu","s_wecom"],"failed":[],"k":3,"total":4}`，运行成功，`eh` 走不到（记 `skipped`）。两个成功时 `m` 失败、`failed` 列出失败的两路，`eh` → `note` → `s_oncall` 发出补充通知，文案形如 `定数未达成：成功 ["s_ding","s_feishu"] / 要求 3，失败 ["s_mail","s_wecom"]（共 4 分支）`。

## 循环里的 merge

`merge` 可以放在 `loop` 体内，按迭代落记录、逐迭代独立计数与跳过。

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "l1", "type": "loop", "with": { "count": 3, "body": ["s1", "s2", "d3", "s3", "m"] } },
    { "id": "s1", "type": "send", "with": { "channel": "ch-dingding" } },
    { "id": "s2", "type": "send", "with": { "channel": "ch-feishu" } },
    { "id": "d3", "type": "delay", "with": { "duration": "300ms" } },
    { "id": "s3", "type": "send", "with": { "channel": "ch-sms" } },
    { "id": "m", "type": "merge", "with": { "k": 2 } }
  ],
  "edges": [
    { "from": "l1", "to": "s1", "when": "body" }, { "from": "l1", "to": "s2", "when": "body" }, { "from": "l1", "to": "d3", "when": "body" },
    { "from": "d3", "to": "s3" },
    { "from": "s1", "to": "m" }, { "from": "s2", "to": "m" }, { "from": "s3", "to": "m" },
    { "from": "m", "to": "l1", "when": "body" }
  ]
}
```

每轮向 3 条路各发一次，2 条成功即算本轮达标：`d3` 还在等时 `m` 已按 `k=2` 放行，尚未开始的 `s3` 被记为 `skipped`（每轮省一条短信）；`m → l1` 的 `body` 边表示本轮结束，循环进入下一轮。三轮下来 `s1`/`s2` 各发 3 条、`s3` 一条没发。

## 行为细节与坑

- 分支按**来源节点**去重，同一节点两条边进来仍算一个分支，`total` 也按去重后算。
- `k=0` 的归并 map 里，被跳过或被吸收失败的前驱一样有键，值是该节点的 output（可能为 `null`）。
- 已有失败分支的 `k` merge 必须由它落终判，不会走"无入边激活 → `skipped`"的跳过传播。
- 定数达标依赖"先跑到的分支"；同步节点按定义序推进，想让慢分支被跳过就要让它在别人之后才就绪（上游加 `delay`）。
- 有 `error` 出边的分支失败会先走兜底，运行不因此失败；但该分支记录仍是 `failed`，**照样出现在 `merge` 的 `failed` 列表里**。"吸收"只表示不直接判运行失败，不改写分支状态。

## 相关

- [fanout 扇出](/workflow/nodes/fanout) —— 分支起点，与 `merge` 配对
- [error-handler 错误处理](/workflow/nodes/error-handler) —— `merge` 失败的兜底落点
- [loop 循环](/workflow/nodes/loop) —— 循环体内的 per-iter 定数语义
- [常见模式配方](/workflow/patterns) —— 定数成功、广播补发等组合
