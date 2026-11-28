---
title: switch 多路分支
description: 一个表达式求值成字符串，按 case 键匹配出边，没命中走 default——多路分流的正确写法。
---

# switch · 多路分支

> 求一个值，按**边标签**匹配出边：标签就是 case 键，没命中任何 case 才走 `default`。

**输出**：`{"value": "P1"}`（求值结果字符串化后的值）

## 在画布上怎么配

[![switch 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/switch.jpg)](/shots/nodes/switch.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **表达式**：求值为字符串，例如 `payload.severity`。
- 出边标签就是 case 键（本图 `P0` / `P1`），记得画一条 `default` 兜底。

## 什么时候用

- 三路及以上的分类分流（P0 / P1 / P2 / 其他），比串多个 condition 清楚。
- 按上游节点的输出分流：`nodes.classify.label`（AI 分级、script 计算的结果）。
- 按来源、环境、渠道类型分流：`payload.source_type`、`variables.env`。
- 需要一条"其余全部"的兜底边：`default`。
- 只有是非两种走法时用 [condition](/workflow/nodes/condition)，别用 switch 的两个 case 硬凑。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `expr` | string | 是 | — | expr-lang 表达式。缺了校验 400：`switch 节点 "route" 缺少 with.expr`。 |

**没有 `cases` 字段**：DSL 草案里的 `with.cases` 在实现中不存在，case 键就是出边标签（对照 `internal/flow/types.go` 的 `switchWith`）。

求值结果的处理：

| 结果类型 | 转成字符串的规则 | 例子 |
|---|---|---|
| string | 原样 | `"P1"` → `P1` |
| 数字 | 按 `%v` 格式化 | `1` → `1`，`1.5` → `1.5` |
| bool | 按 `%v` 格式化 | `true` → `true` |
| null / 取不到 | 空串 | `""` |

## 最小示例

`payload.severity == 'P0'` 走短信，其余全部走钉钉。

```json
{ "id": "sw", "type": "switch", "with": { "expr": "payload.severity" } }
```

放进路由的 `workflow`：

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "sw", "type": "switch", "with": { "expr": "payload.severity" } },
    { "id": "s_p0", "type": "send", "with": { "channel": "ch-sms-oncall" } },
    { "id": "s_rest", "type": "send", "with": { "channel": "ch-dingtalk-ops" } }
  ],
  "edges": [
    { "from": "sw", "to": "s_p0", "when": "P0" },
    { "from": "sw", "to": "s_rest", "when": "default" }
  ]
}
```

## 输出与下游引用

| 引用 | 含义 |
|---|---|
| `nodes.route.value` | 本次求值并字符串化后的值，断点续跑时按它重放 case 匹配 |
| `nodes.route.output.value` | 等价写法 |

出边标签规则：

| 标签 | 何时激活 |
|---|---|
| case 键（如 `P0`） | 与 `value` **字符串相等** |
| `default` | 没有任何 case 键等于 `value` 时激活 |
| `error` | 节点失败（表达式求值失败等），目标必须是 `error-handler` |

空标签、`body`、`done` 都是 400：`边 route→p0 的标签 "" 非法（switch 出边为 case 键|default|error）`。

## 完整示例

四路分流：P0 走短信并等回执（死信进兜底），P1 走钉钉，P2 走邮件，其余落审计 Webhook。

```json
{
  "trigger": { "type": "api" },
  "params": [
    { "name": "severity", "type": "string", "required": true }
  ],
  "nodes": [
    { "id": "route", "type": "switch", "with": { "expr": "payload.severity" } },
    { "id": "p0", "type": "send", "with": { "channel": "ch-sms-oncall", "await": true } },
    { "id": "p1", "type": "send", "with": { "channel": "ch-dingtalk-ops" } },
    { "id": "p2", "type": "send", "with": {
      "channel": "ch-email-ops", "target": "ops@example.com" } },
    { "id": "other", "type": "send", "with": { "channel": "ch-webhook-audit" } },
    { "id": "onfail", "type": "error-handler" }
  ],
  "edges": [
    { "from": "route", "to": "p0", "when": "P0" },
    { "from": "route", "to": "p1", "when": "P1" },
    { "from": "route", "to": "p2", "when": "P2" },
    { "from": "route", "to": "other", "when": "default" },
    { "from": "p0", "to": "onfail", "when": "error" }
  ],
  "limits": { "deadline": "10m" }
}
```

按 `payload.severity` 的取值，只有一条 case 边被激活；`default` 那一路在命中任 case 时**不会**再跑（不是"额外兜底发送"）。

## 行为细节与坑

- **匹配是字符串相等**：`'P1'` 不会命中标签 `P1`（大小写、空格都不做归一化）。想容错就先在表达式里归一：`upper(trim(payload.severity))`。
- **case 键要唯一**：同一标签写两条边时，两条都会被激活（引擎按标签相等放行，不做唯一性校验）——看起来像"分流"，实际是"两路都发"。
- **`default` 是建议，不是强制**：不写 `default` 时，值不匹配任何 case 就没有边激活，下游按跳过传播，运行仍成功——但你会静默漏掉这一类消息。
- **别用 `default` 当业务取值**：`"when": "default"` 的边在无 case 命中时**总是**激活，即使某条 case 也写着 `default`。
- **求值失败 = 节点失败**：错误形如 `表达式 "…" 求值失败: …`；没有 `error` 边 → 整次运行失败（`节点 route 失败: …`）。
- **数字与布尔会被格式化**：`payload.level` 是数字 `1` 时匹配的是标签 `1` 而不是 `"1"`（两者文本相同，行为一致）；但 `1.0` 格式化成 `1`，别把浮点当枚举值。
- **`with` 整体缺失**：`节点 "route" 缺少 with`。

## 相关

- [condition 条件](/workflow/nodes/condition)
- [send 发送](/workflow/nodes/send)
- [error-handler 错误处理](/workflow/nodes/error-handler)
- [表达式与数据流](/workflow/expressions)
