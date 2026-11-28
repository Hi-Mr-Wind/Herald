---
title: send 发送
description: 把消息投递到一个渠道实例：动态展开 outbox 记录，可配文案模板，可用 await 等投递终态。
---

# send · 发送

> 出站只有这一个节点：把一个渠道实例展开成一条投递记录；要确认送达，就用 `await` 等它的终态。

**输出**：`{"delivery_id": "out_…", "external_id": "…", "text": "渲染后的文案"}`

- `external_id` 只在 `await` 成功时出现（渠道返回的回执 id）；
- `text` 只在配了 `with.template` 时出现；
- dry-run 的输出形状不同（`channel` + `dry_run`，没有 `delivery_id`）。

## 在画布上怎么配

[![send 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/send.jpg)](/shots/nodes/send.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **发送渠道**：下拉框里是已就绪的渠道实例（本图 `ch-ding-sign`），不是插件 id。
- **接收方**：留空则用渠道配置的默认目标。
- **等待发送结果**：勾选等于 `with.await`，投递失败会走 `error` 边。

## 什么时候用

- 消息要真正落到某个渠道（钉钉群、飞书、邮件、短信、Webhook、MQTT 主题）——`send` 是唯一的出站节点。
- 升级链要"确认送达再往下走"：`await: true`，投递死信时节点失败，交给 `error-handler` 兜底。
- 同一份 payload 要发到多个渠道：从一个前驱拉出多条空标签边，每条边一个 `send`。分支互不阻塞，但单运行内仍按 `spec.nodes` 顺序推进。
- 想把"这次打算发什么"留在运行记录里：给 `with.template` 一段文案，渲染结果进节点输出的 `text`。
- 只想预览"会发给谁"：干跑时 `send` 不落 outbox，只登记 `would_send`。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `channel` | string | 是 | — | 渠道实例 id（不是插件 id）。缺了校验直接 400：`send 节点 "s1" 缺少 with.channel`。渠道与插件**是否存在不在这里检查**（`Validate` 不查库），运行期才判。 |
| `target` | string | 否 | 空 | 写进投递记录的 `outbox.target`。worker 组装请求时消息自带 `targets` **优先**，否则把它包成一个 `kind: raw` 的接收方。单个字符串，群 id / 邮箱 / 手机号由插件自己解释；**不做模板渲染**。 |
| `template` | string | 否 | 空 | Go `text/template` 语法，函数与上下文同 [template 节点](/workflow/nodes/template)。渲染结果进节点输出的 `text`，**不改变实际投递内容**（见「行为细节与坑」）。渲染失败 = 节点失败。 |
| `await` | bool | 否 | `false` | `true`：节点挂起并轮询这条投递的终态——成功输出 `external_id`，死信则节点失败；`false`：展开投递记录后立即成功，真正送达由 worker 异步完成。 |

## 最小示例

一个节点就能跑通：发到钉钉群并等回执。

```json
{
  "id": "s1",
  "type": "send",
  "with": {
    "channel": "ch-dingtalk-ops",
    "target": "cid_ops_alert",
    "await": true
  }
}
```

它需要的最小上下文：一个渠道实例，和一条把该节点放进 `workflow` 的路由。

```json
{
  "id": "ch-dingtalk-ops",
  "provider_id": "dingtalk-robot",
  "name": "运维告警群",
  "config": { "webhook": "https://oapi.dingtalk.com/robot/send?access_token=…" }
}
```

```json
{
  "id": "r-alert",
  "name": "告警通知",
  "channel_ids": [],
  "workflow": {
    "trigger": { "type": "api" },
    "nodes": [
      { "id": "s1", "type": "send", "with": { "channel": "ch-dingtalk-ops", "await": true } }
    ],
    "edges": []
  }
}
```

## 输出与下游引用

| 引用 | 含义 |
|---|---|
| `nodes.s1.delivery_id` | 投递记录 id（`out_` 前缀），断点续跑就是靠它找终态 |
| `nodes.s1.external_id` | 渠道回执 id，只有 `await` 成功才有；非 await 时下游取到 nil |
| `nodes.s1.text` | `with.template` 的渲染结果，没配模板时不存在 |
| `nodes.s1.output.delivery_id` | 等价写法，`nodes.<id>.output.<字段>` 也能取到 |

`delivery_id` 是排查的入口：拿它查投递记录、看尝试历史与死信原因。

## 完整示例

"发一条告警到钉钉群 + await 确认 + 失败改短信"：`alert` 等回执，成功继续审计，死信走 `error` 边。

```json
{
  "trigger": { "type": "api" },
  "params": [
    { "name": "severity", "type": "string", "required": true }
  ],
  "nodes": [
    { "id": "alert", "type": "send", "with": {
      "channel": "ch-dingtalk-ops", "target": "cid_ops_alert", "await": true } },
    { "id": "audit", "type": "send", "with": { "channel": "ch-webhook-audit" } },
    { "id": "onfail", "type": "error-handler" },
    { "id": "page", "type": "send", "with": { "channel": "ch-sms-oncall" } }
  ],
  "edges": [
    { "from": "alert", "to": "audit" },
    { "from": "alert", "to": "onfail", "when": "error" },
    { "from": "onfail", "to": "page" }
  ],
  "limits": { "deadline": "10m" }
}
```

`alert` 成功 → `audit` 执行；`alert` 死信 → `onfail` 拿到 `error` / `failed_node`，`page` 补一条短信；`alert` 失败时 `audit` 没有 error 边，按跳过传播处理，不会误发。

### 变体：扇出到两个渠道

一个分发点，两条空标签边，两个渠道各发一条。**不写 await**，所以两个 `send` 都只负责把投递记录交出去。

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "split", "type": "fanout" },
    { "id": "ding", "type": "send", "with": {
      "channel": "ch-dingtalk-ops", "target": "cid_ops_alert" } },
    { "id": "mail", "type": "send", "with": {
      "channel": "ch-email-ops", "target": "ops@example.com" } }
  ],
  "edges": [
    { "from": "split", "to": "ding" },
    { "from": "split", "to": "mail" }
  ]
}
```

两个渠道互不阻塞：`ding` 失败不会拦住 `mail`（除非 `ding` 没有 error 边——那样整次运行会失败，见下）。

## 行为细节与坑

- **执行顺序**：先查渠道（不存在 → 节点失败 `渠道 "ch-x" 不存在`）、再查插件是否注册（`插件 "p" 未注册`）、再渲染模板、最后把投递记录追到 `run.message_id` 名下。`channel` 缺失在运行期也会失败（`缺少 with.channel`），校验期先拦一次。
- **`await` 的代价**：节点挂起后每 2 秒轮询一次投递终态；等待计入运行 `limits.deadline`（默认 10m），长等待要放大它。干跑不会真的挂起。
- **死信 = 节点失败**：错误文本形如 `投递 out_… 死信: <最后一次错误>`。失败但没接 error 边、也不被带 `k` 的 merge 吸收 → 整次运行失败（`节点 alert 失败: …`）。
- **模板不是"发出去的内容"**：`with.template` 只渲染进节点输出的 `text`，投递内容由 worker 从消息记录（`payload` / `variables` / `format`）构造。要改出站内容，用 [script](/workflow/nodes/script) 的 `apply: true` 写回 payload，或交给渠道侧配置的模板。
- **重复展开**：每次真实执行都会追加一条投递记录；崩溃发生在"节点记录落账"之前时，重跑会再展开一次（at-least-once）。需要恰好一次的副作用请让业务带幂等键。
- **边标签**：`send` 出边只能是空标签或 `error`，其它标签 400：`边 s1→s2 的标签 "ok" 非法（send 出边仅空|error）`；`error` 边目标必须是 `error-handler`：`边 alert→s2 是 error 边，目标必须是 error-handler（实际 send）`。
- **dry-run 输出**：`{"channel": "ch-dingtalk-ops", "dry_run": true}`，并登记 `would_send`（将投递的渠道 id）；没有 `delivery_id`，下游别在这条路径上引用它。

## 相关

- [template 文案渲染](/workflow/nodes/template)
- [condition 条件](/workflow/nodes/condition)
- [error-handler 错误处理](/workflow/nodes/error-handler)
- [表达式与数据流](/workflow/expressions)
