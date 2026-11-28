---
title: 工作流总览
description: 一份 JSON DSL 同时表达简单路由与复杂编排：节点、边、表达式、执行与恢复语义。
---

# 工作流总览

> Herald 的路由和复杂流程用**同一个模型**表达：路由是"只有一个 `send` 节点的退化工作流"。
> 这一页讲清 DSL 的结构、执行模型和恢复语义；具体每个节点怎么用，看[节点手册](/workflow/nodes/)。

## 三种入口，一份事实源

```mermaid
flowchart LR
    A["可视化画布<br/>/workflow"] --> D["Pipeline DSL<br/>（JSON）"]
    B["REST API<br/>PUT /v1/admin/routes/{id}"] --> D
    C["AI 生成<br/>自然语言 → DSL"] --> D
    D --> V["flow.Validate<br/>结构 · 图 · 表达式 · 渠道"]
    V --> R["干跑<br/>节点预览 · 零写入"]
    R --> E["引擎执行<br/>快照 · 断点续跑"]
```

画布、API、AI 读写的是**同一份 JSON**。引擎只认 DSL，不认编辑器——所以不存在"画布能配、API 配不出来"的暗角。

## 文档结构

一个工作流可以写成完整文档，也可以只写裸 `spec`（`workflow` 字段会做兼容解析）：

```json
{
  "apiVersion": "herald/v1alpha1",
  "kind": "Pipeline",
  "metadata": { "id": "ops-alert", "name": "运维告警", "version": 3 },
  "spec": {
    "trigger": { "type": "api" },
    "params": [
      { "name": "severity", "type": "string", "required": true }
    ],
    "nodes": [],
    "edges": [],
    "limits": {
      "maxLoopIterations": 100,
      "maxParallel": 16,
      "deadline": "10m"
    }
  }
}
```

| 字段 | 说明 |
|---|---|
| `metadata.id` | 工作流标识；挂在路由上时可以省略（以路由 ID 为准） |
| `metadata.version` | 每次保存 +1，运行绑定入队时的版本快照 |
| `spec.trigger` | `api` / `schedule` / `mqtt`；`webhook`、`event` 通过校验但尚无入口（规划中） |
| `spec.params` | 声明的入参：类型、是否必填、默认值。实际值由 `notify` 的 `params` 与 payload 提供 |
| `spec.nodes` | 节点数组，`id` 在工作流内唯一 |
| `spec.edges` | 有向边，`from` / `to` / `when` |
| `spec.limits` | 运行护栏：迭代上限、单节点超时、总超时（`maxParallel` 字段保留，当前执行模型不产生并发） |

## 节点长什么样

```json
{
  "id": "c1",
  "type": "condition",
  "with": { "expr": "priority == 'urgent'" }
}
```

- `id`：在工作流内唯一，下游用 `nodes.<id>` 引用它的输出。
- `type`：13 种已实现节点之一，见[节点一览](/workflow/nodes/)。
- `with`：节点的全部参数。每个类型的形状由 `internal/flow/types.go` 定义，文档与本页保持一致。

## 边：控制流与数据流的唯一载体

```jsonc
{ "from": "c1", "to": "send_sms", "when": "true" },
{ "from": "c1", "to": "send_im",  "when": "false" }
```

`when` 不是任意字符串，而是**有严格取值域**的标签，校验会逐条检查：

| 来源节点 | 允许的标签 | 含义 |
|---|---|---|
| `condition` | `true` / `false` / `error` | 按求值结果激活一条出边 |
| `switch` | case 键 / `default` / `error` | 按字符串匹配激活 |
| `loop` | `body` / `done` / `error` | 进入循环体 / 循环结束 / 失败 |
| 其它节点 | 空标签 / `error` | 成功走空边，失败走 error |

两条硬规则：

1. **`error` 边的目标必须是 `error-handler` 节点**，否则保存时 400。
2. `body` 边只能在循环体成员之间，或从成员回连所属 `loop`；`done` 边不能指向循环体成员。

## 执行模型

这是最容易误解的部分，请逐条读：

### 1. 按定义顺序推进，不是拓扑并行

一次运行里，引擎反复扫描 `spec.nodes`，按数组顺序执行"所有前驱已落定且入边被激活"的节点。

- 分支之间**互不阻塞**：一条分支在等待时，另一条分支继续跑；
- 但同一时刻只有一个节点在执行——**单次运行内是顺序推进**，不是 goroutine 并发。

所以：把两条 `send` 画成 `fanout` 的两条出边，它们的投递是先后写入 outbox 的；对端看到的到达顺序不保证，但"并发度"不应被当作性能承诺。

### 2. 等待 = 挂起节点，不是阻塞线程

`delay` / `wait-until` / `send(await)` 返回 `waiting` 时：

1. 该节点的记录写入 `node_run`（带唤醒时刻）；
2. 引擎把本次运行置为 `waiting`，`WakeAt` 取所有挂起节点里最早的那个；
3. 到期后调度器重新认领这次运行，从记录继续。

因此**进程重启不会丢等待**：等待是数据，不是内存里的定时器。

### 3. 跳过与失败是两种终态

- 节点就绪但**没有任何入边被激活**（例如 `condition` 走了另一条分支）→ `skipped`，并沿出边传播；
- 节点执行失败 → `failed`：
  - 有 `error` 出边 → 交给 `error-handler`；
  - 没有 error 边，但汇入一个带 `k` 的 `merge` → 由 merge 出终判；
  - 否则整次运行失败。

### 4. 每个节点输出都持久化

`node_run.output` 是断点续跑的唯一依据。运行重启后：

- 已终态的节点不重跑；
- `waiting` 的节点重新进入等待判定（到点即继续）；
- 引用下游值时，直接读记录里的输出。

### 5. 运行有总时限

`limits.deadline` 默认 10 分钟，覆盖**所有等待**。要等到明天早上 9 点，必须显式放大它：

```jsonc
"limits": { "deadline": "24h" }
```

## 表达式与数据流

所有需要取值的地方（`condition.expr`、`switch.expr`、`transform.expr`、`loop.over`、`wait-until.expr`、`with.template`）共享同一套环境：

| 变量 | 来源 |
|---|---|
| `payload` | 消息负载 |
| `variables` | 消息的字符串键值对 |
| `params` | 入参（payload 派生值 + 显式 `params` + 声明的默认值） |
| `priority` | 消息优先级 |
| `target` | 接收方数组 |
| `item` / `index` | 循环内当前项与下标 |
| `nodes.<id>.<字段>` | 上游节点的输出 |

表达式用 [expr-lang](https://expr-lang.org/) 语法（类 C），模板用 Go `text/template`。详细规则见[表达式与数据流](/workflow/expressions)。

## 一个完整的最小工作流

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "c1", "type": "condition", "with": { "expr": "priority == 'urgent' || payload.severity == 'P1'" } },
    { "id": "s_sms", "type": "send", "with": { "channel": "ch-sms" } },
    { "id": "s_im", "type": "send", "with": { "channel": "ch-dingtalk" } },
    { "id": "h1", "type": "error-handler" }
  ],
  "edges": [
    { "from": "c1", "to": "s_sms", "when": "true" },
    { "from": "c1", "to": "s_im", "when": "false" },
    { "from": "s_sms", "to": "h1", "when": "error" }
  ]
}
```

把它作为路由的 `workflow` 字段提交即可：

```bash
curl -X PUT "$BASE/v1/admin/routes/ops-alert" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "name": "运维告警",
    "channel_ids": ["ch-sms", "ch-dingtalk"],
    "workflow": { "trigger": {"type":"api"}, "nodes": [], "edges": [] }
  }'
```

::: tip 保存前先校验
`POST /v1/admin/workflow/validate` 只做静态检查（结构、图、表达式、渠道存在性），不落库；
`POST /v1/admin/routes/{id}/dry-run` 用 mock Provider 跑一遍，给出每个节点的输入输出预览与将发出的请求。
:::

## 校验会拦下什么

| 检查 | 例子 |
|---|---|
| schema | 节点缺 `with`、`with` 不是合法 JSON、未知节点类型 |
| 图结构 | 孤岛节点、非法边标签、`loop.body` 引用不存在的成员、顶层环 |
| 表达式 | 语法错误（保存期编译检查） |
| 静态语义 | `send` 引用的渠道不存在；`error` 边指向非 `error-handler` |
| 护栏 | `maxLoopIterations` / `deadline` 超出部署上限 |

## 版本与快照

- 每次保存 `version` +1，历史版本可查；
- **一次运行使用入队时的 DSL 快照**——改工作流不影响在途运行；
- `metadata.version` 与运行记录里的 spec 一起，让"这条消息当时是怎么处理的"可复现。

## 当前边界

| 能力 | 状态 |
|---|---|
| `send` `condition` `switch` `transform` `template` `script` `loop` `break` `fanout` `merge` `delay` `wait-until` `error-handler` | 已实现 |
| `ai.summarize` / `ai.translate` / `ai.classify` / `ai.generate` | 规划中（节点会明确报"未实现"） |
| `subflow`（调用另一个工作流）、`wait-ack`（等待人工确认） | 规划中 |
| 嵌套 `loop`（循环体内再放循环） | 不支持，校验期报错 |
| `webhook` / `event` 触发器 | 通过校验，尚无订阅入口 |

## 下一步

- 逐节点学习：[节点手册](/workflow/nodes/)
- 触发器怎么配：[触发器](/workflow/triggers)
- 表达式与模板：[表达式与数据流](/workflow/expressions)
- 照着做一遍：[写出第一个工作流](/tutorials/workflow-basics)
- 常见配方：[模式库](/workflow/patterns)
