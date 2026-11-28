---
title: script 脚本
description: "在 goja 沙箱里跑一段 JS 做纯计算，返回值即节点输出；apply:true 可把结果写回消息上下文。"
---

# script · 脚本

> 一条表达式写不下的数据处理，用 script：一段 JS 函数体，只算数，不碰网络和宿主能力。

**输出**：`return` 的值（必须 JSON 可序列化）；`null` / `undefined` / 没有 `return` → `{}`。

## 在画布上怎么配

[![script 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/script.jpg)](/shots/nodes/script.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **脚本**：写 JS 函数体（可 `return`），保存时会编译检查。
- **应用到消息**：勾选等于 `with.apply`，返回的 `payload`/`variables` 会写回消息。

## 什么时候用

- 需要局部变量、分支、循环、累积（如按 `level` 汇总工单数）。
- 字符串处理比一条表达式更啰嗦：截断、正则、格式化时间。
- 要**改消息内容**：给标题加标记、重算 `variables`（配合 `apply: true`）。
- 要给下游 `loop` 准备一个算出来的列表或次数。
- 不适合：调 HTTP、加密、读环境变量、渲染文案——沙箱没有这些能力，文案用 [template](/workflow/nodes/template)，一条表达式能搞定就用 [transform](/workflow/nodes/transform)。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `with.source` | string | 是 | — | JS 函数体（可写 `const` / `let` / `return`）；**保存期编译检查** |
| `with.timeout_ms` | int | 否 | `2000` | 单次执行超时毫秒；`0` = 取默认；合法区间 `0..30000` |
| `with.apply` | bool | 否 | `false` | 仅 script 支持；值必须是 JSON 布尔字面量 `true` / `false` |

`source` 为空、编译不过，或 `timeout_ms` 越界，保存期就 400：

```text
script 节点 "s1" 缺少 with.source
节点 "s1": 脚本编译失败: SyntaxError: ...
script 节点 "s1" 的 with.timeout_ms 非法: 必须在 0..30000（0=缺省 2000）
节点 "c1"（condition）不支持 with.apply（仅 script 节点支持）
script 节点 "s1" 的 with.apply 必须为布尔值（true/false）
```

::: warning 这是纯计算沙箱
script 节点与 send 背后的插件脚本运行时是两套边界：**不注入** `http` / `crypto` / `template` / `host` 等任何宿主函数，只做数据处理，结果供下游引用。需要外部能力请走插件或 Webhook 渠道。
:::

## 沙箱：只有只读绑定

每次执行都建一个**全新 goja VM**（无跨执行状态、VM 不逃逸）；`source` 按内容全局缓存编译结果，同源码只编译一次。VM 里注入的绑定与[表达式](/workflow/expressions)环境同形：

| 绑定 | 内容 |
|---|---|
| `payload` / `variables` | 消息负载与字符串变量 |
| `params` / `priority` / `target` | 入参与显式参数、优先级、接收方数组 |
| `item` / `index` | `loop` 当前项与下标（顶层为 `null` / `0`） |
| `nodes` | 已执行节点的输出（`nodes.<id>.<字段>`） |

- 绑定是 env 的 JSON 拷贝，再深冻结成只读全局——脚本改不到宿主数据，改写会抛 `TypeError`。
- 源码包在 `"use strict"` 的函数体里执行，所以顶层可以直接 `return`，未声明就赋值会抛错。
- `eval` 与 `Function` 已被移除；`while (true)` 这类失控代码由超时强制中断（`vm.Interrupt`，JS 的 `try/catch` 捕获不到）。

## 最小示例

```json
{ "id": "s1", "type": "script", "with": { "source": "const items = payload.items || []; return { total: items.length, first: items[0] ? items[0].name : null };", "timeout_ms": 800 } }
```

payload 为 `{"items":[{"name":"磁盘扩容"},{"name":"证书续期"}]}` 时，`s1` 输出：

```json
{ "total": 2, "first": "磁盘扩容" }
```

## 输出与下游引用

返回值就是节点输出，落 `node_run.output`，断点续跑后照样可引用（已 `succeeded` 的节点不重跑）：

| 返回值 | 下游怎么写 |
|---|---|
| 对象 | `nodes.s1.total`（等价 `nodes.s1.output.total`） |
| 数组 | `nodes.s1[0]` |
| 标量 | `nodes.s1` |

以下情况直接让节点失败（走 `error` 边或运行失败）：

- 返回函数、循环引用、`NaN` / `Infinity` 等**不可 JSON 序列化**的值 → `脚本返回值不可 JSON 序列化: …`
- 序列化后超过 **64KB** → `脚本输出过大: … 字节 > 65536 字节上限`
- 递归过深（调用栈上限 1024 层）→ `脚本调用栈溢出（疑似无限递归）: …`

## apply：把脚本结果写回消息

默认 `apply: false` = 纯计算：返回值原样成为节点输出，哪怕里面有叫 `payload` 的业务字段也不会被吞。只有当 `apply: true` **且**返回值对象含 `payload` / `variables` 键时才写回：

| 返回值 | 行为 |
|---|---|
| 含 `payload` 键 | **整体替换**消息 payload（保留原字段请自行 `...payload` 展开） |
| 含 `variables` 键 | **整体替换**消息 variables（同上，用 `...variables`） |
| 两键都无 | 无操作：不写库、不动上下文，返回值照旧是节点输出 |
| `apply` 缺省 / `false` | 纯计算，两个键就是普通业务字段 |

**形状约束**（违反 → 节点失败，不写库不动上下文）：`payload` 必须是 JSON 对象（`null` / 数组 / 标量拒绝）；`variables` 必须是字符串值 map（值非字符串，含 `null`，拒绝）。apply 需要消息锚点：运行没关联消息时报 `apply 需要消息锚点（运行未关联消息）`。写入顺序是先落库再覆盖本运行 env，所以写库失败时上下文不变，`error` 边可以兜底。

**生效范围与历史**：

- 被消费的 `payload` / `variables` 不再出现在节点输出里（`nodes.<id>` 只剩其他键）；要读生效后的值直接用 `payload` / `variables` 绑定。
- 下游一切消费方立即看到新值：表达式、脚本绑定、`send` 的模板，以及**真正发出去的内容**（worker 从消息记录构造消息）。
- 消息记录同步更新；**首次 apply** 把原值快照进 `metadata` 的 `__original_payload` / `__original_variables`（JSON 文本，键已存在则不覆盖），可审计恢复。
- 作用域是**消息级**：`fanout` 分支里的 apply 影响后续所有发送；`loop` 内按迭代生效（每次迭代在上一次结果上继续）。
- 并发 apply 是 **last-write-wins**（后写覆盖，不合并）；写库失败 = 节点失败。

示例 A，给消息加标记再发送（后续 `send` 与渠道侧看到的就是新标题）：

```json
{ "id": "x1", "type": "script", "with": { "apply": true, "source": "return { payload: { ...payload, title: payload.title + '【P1】' }, variables: { ...variables, marked: 'true' }, tagged: true };" } }
```

`nodes.x1.tagged` 是 `true`，但 `nodes.x1.payload` 不存在——它已被消费成消息上下文。

示例 B，计算收件人列表交给下游 `loop`（只是数据，不需要 `apply`）：

```json
[
  { "id": "x2", "type": "script", "with": { "source": "const list = payload.recipients || []; return { recipients: list, count: list.length };" } },
  { "id": "l1", "type": "loop", "with": { "over": "nodes.x2.recipients", "as": "item", "maxIterations": 20, "body": ["s9"] } }
]
```

片段省略了 body 成员 `s9` 与 `l1 → s9` 的 `body` 边。`with.target` 是字面量、不接受表达式，所以 loop 里逐项做的是"逐项渲染/逐项发送到该渠道的接收方"；要换人得靠渠道侧的默认接收方，或分多条渠道。

## 完整示例

```json
{
  "trigger": { "type": "api" },
  "limits": { "maxScriptMs": 3000 },
  "nodes": [
    { "id": "x1", "type": "script", "with": { "apply": true, "timeout_ms": 1500, "source": "return { payload: { ...payload, title: payload.title + '【已分诊】' }, variables: { ...variables, triage: 'auto' }, marked: true };" } },
    { "id": "s1", "type": "send", "with": { "channel": "ch-dingtalk", "template": "[{{.variables.triage}}] {{.payload.title}}" } },
    { "id": "s2", "type": "send", "with": { "channel": "ch-email", "template": "{{.payload.title}}\n{{.payload.content}}" } },
    { "id": "eh1", "type": "error-handler" }
  ],
  "edges": [
    { "from": "x1", "to": "s1" },
    { "from": "s1", "to": "s2" },
    { "from": "s2", "to": "eh1", "when": "error" }
  ]
}
```

`apply` 之后 `s1` 的模板读到的是新 `payload.title` 与新 `variables.triage`；`s2` 失败时走 `eh1`，`nodes.eh1` 里能读到 `error` 与 `failed_node`。`limits.maxScriptMs: 3000` 只收紧不放宽：本节点实际生效 1500ms，改小 limit 会连 1500 一起压下去。

## 行为细节与坑

- **超时优先级**：`with.timeout_ms`（`0` 取 2000）先按 30000 封顶，再被 `limits.maxScriptMs`（`0` = 不限）收紧；limits 越界是 400：`limits.maxScriptMs 必须在 0..30000（0 表示不限，只收紧不放宽）`。到点强制中断，节点失败 `脚本执行超时: …`，不会自动重试。
- **输出大小与递归**：64KB 上限、1024 层调用栈，都按节点失败处理，不会打崩进程；引擎侧 panic 也会被 recover 成节点失败。
- **执行被取消**：运行取消时中断脚本，错误文案是 `脚本执行被取消: …`。
- **运行级 deadline 另算**：脚本超时是节点级护栏；整个运行还受 `limits.deadline` 约束——节点执行前与每一轮推进都会检查。
- **每次全新 VM，但编译缓存共享**：别把状态写在脚本里指望下一次执行还在——跨节点传值只能靠输出与 `payload` / `variables`。
- **`nodes` 只有已执行的节点**：引用还没跑的节点得到 `undefined`，接着取属性就抛错；顺序按 `spec.nodes` 与边来保证。
- **apply 的崩溃窗口**：落库与节点记录落账之间若崩溃，续跑按 at-least-once 语义可能重复应用一次（与 send 的动态展开同款窗口）。
- **干跑**：dry-run 只同步内存里的 `payload` / `variables`，不写消息记录，方便先看预览。
- **出边标签**：script 的出边只能是**空标签**或 `error`；`error` 边的目标必须是 [error-handler](/workflow/nodes/error-handler)。

## 相关

- [表达式与数据流](/workflow/expressions)
- [transform 数据映射](/workflow/nodes/transform)
- [loop 循环](/workflow/nodes/loop)
- [error-handler 错误处理](/workflow/nodes/error-handler)
