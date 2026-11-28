---
title: error-handler 错误处理
description: 失败兜底分支的入口：接住 error 边带来的失败上下文，往下做降级、告警或再兜一层。
---

# error-handler · 错误处理

> 它不是 try/catch 里的 `catch`，只是一个**普通节点**：站在 `error` 边的终点，把"谁失败了、为什么失败"变成下游可读的输出。

**输出**：`{"error": "投递 out_… 死信: …", "failed_node": "page"}`（经 `error` 边进入时，还会平铺失败节点的输出键）

## 在画布上怎么配

[![error-handler 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/error-handler.jpg)](/shots/nodes/error-handler.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **没有配置项**：由 `error` 边进入，自动拿到 `error` / `failed_node` 与失败节点输出。
- 从这里往下的空标签边就是降级链：换渠道、发通知、再兜底。

## 什么时候用

- 某个节点可能失败，但你想**降级**而不是让整次运行失败（短信失败 → 改发钉钉）。
- 要把失败原因写成人能读的告警文案。
- 链式兜底：兜底分支自己也可能失败，再接第二个 handler。
- loop body 里的失败要"吸收掉、继续下一轮"，而不是整体失败。
- 想看定数 merge 的失败明细（`succeeded` / `failed` / `k` / `total`）—— 它们会被并进 handler 输出。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| — | — | — | — | **无 `with` 字段**。写了也不会报错，但引擎完全不读它（`execErrorHandler` 只看入边与失败记录）。 |

## 最小示例

`page` 等回执失败 → handler → 降级发钉钉。

```json
{ "id": "onfail", "type": "error-handler" }
```

放进路由的 `workflow`：

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "page", "type": "send", "with": { "channel": "ch-sms-oncall", "await": true } },
    { "id": "onfail", "type": "error-handler" },
    { "id": "fallback", "type": "send", "with": { "channel": "ch-dingtalk-ops" } }
  ],
  "edges": [
    { "from": "page", "to": "onfail", "when": "error" },
    { "from": "onfail", "to": "fallback" }
  ]
}
```

## 输出与下游引用

| 进入方式 | 输出 |
|---|---|
| `error` 边激活 | `{"error": "<失败节点的错误文本>", "failed_node": "<失败节点 id>"}`，并把失败节点的输出键平铺进来（同名 `error` / `failed_node` 除外） |
| 普通空标签、单前驱 | 前驱输出是对象 → 各键平铺；不是对象 → `{"in": <值>}` |
| 普通空标签、多前驱 | `{"<前驱id>": <前驱 output>, …}` |

可引用的键：

| 引用 | 含义 |
|---|---|
| `nodes.onfail.error` | 失败节点的错误文本（不含堆栈） |
| `nodes.onfail.failed_node` | 失败节点的 id |
| `nodes.onfail.succeeded` / `.failed` / `.k` / `.total` | 定数 merge 失败时并入的明细 |

出边只能是空标签或 `error`（继续兜一层）；其它标签 400：`边 onfail→ops 的标签 "ok" 非法（error-handler 出边仅空|error）`。

## 完整示例

短信失败 → 渲染失败原因 → 邮件兜底 → 邮件也失败 → 第二个 handler → 发运维群。两条兜底链各自独立，边标签全部合法。

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "page", "type": "send", "with": { "channel": "ch-sms-oncall", "await": true } },
    { "id": "onfail", "type": "error-handler" },
    { "id": "render", "type": "template", "with": {
      "template": "短信通道失败\n失败节点：{{ .nodes.onfail.failed_node }}\n原因：{{ .nodes.onfail.error }}" } },
    { "id": "mail", "type": "send", "with": {
      "channel": "ch-email-ops", "target": "ops@example.com", "await": true } },
    { "id": "onfail2", "type": "error-handler" },
    { "id": "ops", "type": "send", "with": { "channel": "ch-dingtalk-ops" } }
  ],
  "edges": [
    { "from": "page", "to": "onfail", "when": "error" },
    { "from": "onfail", "to": "render" },
    { "from": "render", "to": "mail" },
    { "from": "mail", "to": "onfail2", "when": "error" },
    { "from": "onfail2", "to": "ops" }
  ],
  "limits": { "deadline": "10m" }
}
```

`render` 的输出同样只是**节点输出**（运行记录与下游引用），邮件正文仍来自消息记录；要让兜底邮件用上这段文案，用 [script](/workflow/nodes/script) 的 `apply: true` 写回 payload。

## 行为细节与坑

- **`error` 边只能指向它**：`error` 边的终点不是 `error-handler` 时校验 400 —— `边 page→s2 是 error 边，目标必须是 error-handler（实际 send）`。反过来，handler 也可以被普通空标签边进入（此时只透传前驱输出），只是那样它就不承担兜底职责了。
- **失败被吸收的前提**：失败节点真的有 `error` 出边。没有 error 边、也不被带 `k` 的 merge 吸收 → 整次运行失败（`节点 page 失败: …`），handler 根本没机会跑。
- **handler 自己几乎不会失败**：它只写一条成功记录；兜底分支失败来自它下游的节点，那次失败再按"有没有 error 边"决定是继续兜还是炸运行。
- **多个分支共用一个 handler 只会执行一次**：`failed_node` 是按 `spec.edges` 顺序第一条被激活的 error 边来源；handler 记录已终态后不会因为别的分支失败而重跑。要按来源分流，靠 handler 后面的 condition / switch。
- **基础设施错误不走 error 边**：数据库写入失败、ctx 取消这类直接中断运行，handler 接不到。
- **loop 内是"按迭代吸收"**：body 节点失败且接了 error 兜底 → 本迭代算已处理、循环继续；兜底分支自身失败 → 双重故障，循环失败（`兜底分支节点 <id> 失败: …`）。
- **别给兜底分支画 `body` 回边**：catch 节点不在 `with.body` 里，带 `body` 标签的边会 400 —— `边 catch→each 的标签 "body" 非法（error-handler 出边仅空|error）`；兜底链排空后自然收尾。
- **同一个 handler 别既兜 loop body 又兜顶层节点**：它会随兜底子图归属该 loop、由 loop 内联执行，顶层不再调度它，顶层的失败会被静默吞掉。
- **兜底分支里可以用 delay**：循环会挂起到期续跑；catch 链里的 `break` 会让循环提前收工。

## 相关

- [send 发送](/workflow/nodes/send)
- [condition 条件](/workflow/nodes/condition)
- [template 文案渲染](/workflow/nodes/template)
- [表达式与数据流](/workflow/expressions)
