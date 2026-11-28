---
title: 表达式与数据流
description: 工作流里所有取值都走同一套环境：表达式用 expr-lang，模板用 Go text/template，节点输出用 nodes.<id> 引用。
---

# 表达式与数据流

> 工作流里"判断、取值、算一个数、拼一段文案"全部有统一入口。读完这页你能写出正确的条件、把上游输出接进下游，并知道为什么某个表达式会返回 `nil`。

## 两套语法，一个环境

| 用在哪 | 语法 | 例子 |
|---|---|---|
| `condition.expr`、`switch.expr`、`transform.expr`、`loop.over`、`loop.count`、`wait-until.expr`、`dedup_key_expr`、策略里的 `when` | [expr-lang](https://expr-lang.org/)（类 C 表达式） | `payload.severity == 'P1' && priority == 'urgent'` |
| `template.template`、`send.template`、插件里的 `payload_template` / `topic_template` | Go `text/template` | `{{ .payload.title }}` |

两者共享同一份上下文变量：

| 变量 | 类型 | 说明 |
|---|---|---|
| `payload` | object | 消息负载，`notify` 的 `payload` 原样传入 |
| `variables` | object(string→string) | 消息的字符串键值对 |
| `params` | object | 入参：payload 派生值 → 显式 `params` 覆盖 → `spec.params` 默认值补缺 |
| `priority` | string | `low` / `normal` / `high` / `urgent` |
| `target` | array | 接收方数组 `[{kind,id}]` |
| `item` | any | 循环当前项；不在循环里时为 `nil` |
| `index` | number | 循环下标；不在循环里时为 `0` |
| `nodes` | object | 上游节点输出，键是节点 ID |

## 引用上游输出

```text
nodes.<节点id>.<字段>            // 对象输出取字段
nodes.<节点id>.output.<字段>     // 等价写法
nodes.<节点id>                   // transform 的输出是裸值，直接引用
```

各节点的输出形状（细节见各节点页）：

| 节点 | 输出 |
|---|---|
| `condition` | `{"result": true}` |
| `switch` | `{"value": "P1"}` |
| `transform` | 表达式结果本身（对象、数组或标量） |
| `template` | `{"text": "渲染后的文案"}` |
| `script` | 脚本 `return` 的值（`apply` 为 true 时 `payload`/`variables` 键被消费） |
| `send` | `{"delivery_id": "out_…", "external_id": "…", "text": "…"}` |
| `delay` | `{"duration": "5m", "wake_at_ms": 1764...}` |
| `wait-until` | `{"waited": true, "until": "2026-12-01T09:00:00+08:00"}` |
| `loop` | `{"iteration": 3}` |
| `break` | `{"break": true}` |
| `merge` | `k=0`：按前驱 ID 归并的 map；`k>0`：`{succeeded, failed, k, total}` |
| `error-handler` | `{"error": "…", "failed_node": "s2", ...失败节点输出}` |

::: tip 什么时候能引用？
只有**已经执行完**的上游节点才有输出。引用一个还没跑到、或走了另一条分支的节点，得到的是 `nil`——不是报错。这是最常见的"条件写对了但结果不对"的原因。
:::

## 表达式速查

```text
// 布尔
priority == 'urgent'
payload.severity in ['P0', 'P1']
payload.retry_count >= 3 && payload.region != 'cn-north'

// 存在性与空值
payload.title != nil && payload.title != ''
has(payload, 'deadline')

// 数字与长度
len(payload.recipients) > 0
len(payload.recipients)
nodes.transform1.total * 2

// 字符串
lower(payload.service) == 'billing'
payload.title contains '超时'
payload.env matches '^prod-'

// 三元
payload.severity == 'P0' ? 'immediate' : 'normal'

// 列表
payload.recipients[0]
filter(payload.recipients, #.enabled)
map(payload.recipients, #.email)
```

几个容易踩的点：

1. **字符串引号**：JSON 里用单引号写表达式，避免转义：`"expr": "payload.env == 'prod'"`。
2. **数字都是浮点**：JSON 数字解析成 `float64`，`payload.count == 3` 通常没问题，但涉及精确比较时先 `int(...)`。
3. **不存在的字段返回 `nil` 而不是报错**：表达式编译期允许未定义变量（为了支持动态 JSON），所以拼错字段名只会在运行期表现成"条件永远为假"。注意**链式取不存在的中间对象会失败**（如 `nodes.missing.text` 会报 nil 解引用），模板里同理。**用干跑核对每个节点的输出**。
4. **`&&` / `||` 而不是 `and` / `or`**：expr-lang 用 C 风格运算符。
5. **`contains` 是操作符，`contains()` 不是函数**：写 `payload.title contains '超时'`。

## 模板速查

模板是 Go `text/template`，两种取值写法等价：

```text
{{ .payload.title }}          // 点号形式（推荐，明确是上下文）
{{ payload.title }}           // 裸名形式（注册为零参函数）
```

可用函数：

| 函数 | 作用 | 例子 |
|---|---|---|
| `json` | 把值编码为 JSON 文本 | `{{ json .payload }}` |
| `default` | 空值兜底 | `{{ default .payload.title "无标题" }}` |
| `lower` / `upper` | 大小写 | `{{ upper .payload.env }}` |
| `trim` | 去首尾空白 | `{{ trim .payload.content }}` |

控制结构照常可用：

```text
【{{ default .priority "normal" }}】{{ .payload.title }}

{{ range .payload.items }}
- {{ .name }}：{{ .status }}
{{ end }}

{{ if .payload.url }}详情：{{ .payload.url }}{{ end }}
```

缺失的键会以零值参与渲染（`missingkey=zero`）：map 里没有的键渲染成 `<no value>` 或空串，不会让节点失败。**渲染语法错误**才会让节点失败。

::: warning 模板里没有转义
模板输出是纯文本，直接进消息。要发 Markdown 就自己写 Markdown 标记；不要在模板里拼 JSON（用 `json` 函数，别手写引号）。
:::

## 一个完整例子：分级 + 渲染 + 发送

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    {
      "id": "t1",
      "type": "transform",
      "with": { "expr": "{ 'level': payload.severity == 'P0' ? '紧急' : '一般', 'count': len(payload.items) }" }
    },
    {
      "id": "c1",
      "type": "condition",
      "with": { "expr": "nodes.t1.level == '紧急'" }
    },
    {
      "id": "tpl1",
      "type": "template",
      "with": {
        "template": "【{{ nodes.t1.level }}】{{ .payload.title }}\n影响 {{ nodes.t1.count }} 项"
      }
    },
    { "id": "s1", "type": "send", "with": { "channel": "ch-sms" } },
    { "id": "s2", "type": "send", "with": { "channel": "ch-dingtalk" } }
  ],
  "edges": [
    { "from": "t1", "to": "c1" },
    { "from": "c1", "to": "tpl1", "when": "true" },
    { "from": "tpl1", "to": "s1" },
    { "from": "c1", "to": "s2", "when": "false" }
  ]
}
```

注意 `t1` 的输出是对象（裸值），所以下游写 `nodes.t1.level`；而 `tpl1` 的输出是 `{"text": "..."}`，如果要在 `send` 里用它，写 `nodes.tpl1.text`。

## 调试表达式

| 手段 | 做什么 |
|---|---|
| `POST /v1/admin/workflow/validate` | 只编译不执行：拦语法错误 |
| `POST /v1/admin/routes/{id}/dry-run` | mock 执行整条流程，返回每个节点的输出预览（含表达式求值结果） |
| `GET /v1/admin/runs/{id}` | 看真实运行里每个节点的输出，定位是哪个节点算错了 |
| 加一个 `transform` 探针 | 想知道 `payload` 到底长什么样，就插一个 `{"expr": "payload"}` 的 transform，干跑看输出 |

## 下一步

- 节点参数怎么填：[节点手册](/workflow/nodes/)
- 循环里的 `item`/`index`：[loop 循环](/workflow/nodes/loop)
- 用脚本做更复杂的计算：[script 脚本](/workflow/nodes/script)
- 整体模型：[工作流总览](/workflow/)
