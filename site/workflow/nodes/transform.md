---
title: transform 数据映射
description: 一条 expr 表达式算出新值，结果直接成为节点输出（裸值），供 condition、loop 与下游节点引用。
---

# transform · 数据映射

> transform 是工作流里的"赋值语句"：写一条表达式，算出一个值，交给下游。

**输出**：表达式求值结果本身（裸值）——对象、数组或标量，外面**不**包 `output` 层。

## 在画布上怎么配

[![transform 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/transform.jpg)](/shots/nodes/transform.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **表达式**：结果就是节点输出，对象/数组/标量都可以。
- 下游引用写 `nodes.t1`（裸值）；结果是对象时写 `nodes.t1.level`。

## 什么时候用

- 上游输出的字段名与下游要的对不上，需要改名、挑选、拼装。
- 要把几个上游的输出合成一个对象（汇总、计数、取首项、补上下文字段）。
- 只想算一个标量或一个列表，喂给 `condition` 的判断、`loop` 的 `over` / `count`。
- 需要保留结构（对象、数组），而不是一段给人看的文案。
- 逻辑只有一条表达式；一旦要局部变量、循环、多语句，换 [script](/workflow/nodes/script)。

三个节点都"算东西"，分工别弄混：

| 要做的事 | 用哪个节点 | 输出形态 |
|---|---|---|
| 重排字段、拼对象、算标量 | `transform` | 表达式结果本身 |
| 渲染给人看的文案（格式化、拼接、`json` 函数） | [`template`](/workflow/nodes/template) | `{"text": "…"}` |
| 多语句、局部变量、循环、累积 | [`script`](/workflow/nodes/script) | `return` 的值 |

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `with.expr` | string | 是 | — | expr-lang 表达式；求值结果即节点输出 |

只有这一个字段。`with.expr` 缺失或为空串 → 校验报 `transform 节点 "t1" 缺少 with.expr`；表达式编译不过 → 保存期 400（`节点 "t1": …`）。

可用变量就是统一的表达式环境：`payload`、`variables`、`params`、`priority`、`target`、`item`、`index`、`nodes`，完整说明见[表达式与数据流](/workflow/expressions)。

## 最小示例

```json
{ "id": "t1", "type": "transform", "with": { "expr": "{'title': payload.title, 'body': payload.content, 'level': payload.severity}" } }
```

收到的 payload 是 `{"title":"磁盘告警","content":"/data 使用率 95%","severity":"P1"}` 时，`t1` 的输出就是：

```json
{ "title": "磁盘告警", "body": "/data 使用率 95%", "level": "P1" }
```

换一条表达式就是另一种映射：

| 目的 | `with.expr` | 输出 |
|---|---|---|
| 重排 payload | `{'title': payload.title, 'level': payload.severity}` | 对象 |
| 构造汇总对象 | `{'total': len(payload.items), 'first': payload.items[0].name, 'many': len(payload.items) > 1}` | 对象 |
| 从列表取第一项 | `payload.items[0]` | 列表项本身（裸值） |

`{…}` 是 expr-lang 的 map 字面量，键用单引号包起来，省得和 JSON 的双引号打架。

## 输出与下游引用

输出持久化在 `node_run.output`，断点续跑后照样能引用：

| 输出是 | 下游怎么写 | 例子 |
|---|---|---|
| 对象 | `nodes.<id>.<字段>` | `nodes.t1.level` |
| 标量（字符串 / 数字 / 布尔） | `nodes.<id>` | `nodes.t1` |
| 数组 | `nodes.<id>[0]` | `nodes.t1[0].name` |

对象输出还自动带一个 `output` 别名：`nodes.t1.output.level` 与 `nodes.t1.level` 等价。模板里同样按这个路径取值：`{{.nodes.t1.level}}`。

transform 不产出 `text` 键，也不改消息上下文——要改 `payload` / `variables`，用 [script](/workflow/nodes/script) 的 `apply`。

## 完整示例

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "t1", "type": "transform", "with": { "expr": "{'total': len(payload.items), 'first': len(payload.items) > 0 ? payload.items[0].name : '', 'title': payload.title}" } },
    { "id": "c1", "type": "condition", "with": { "expr": "nodes.t1.total > 0" } },
    { "id": "s1", "type": "send", "with": { "channel": "ch-dingtalk", "template": "共 {{.nodes.t1.total}} 项，第一项 {{.nodes.t1.first}}" } },
    { "id": "s2", "type": "send", "with": { "channel": "ch-email", "template": "{{.nodes.t1.title}}：清单为空" } },
    { "id": "eh1", "type": "error-handler" }
  ],
  "edges": [
    { "from": "t1", "to": "c1" },
    { "from": "c1", "to": "s1", "when": "true" },
    { "from": "c1", "to": "s2", "when": "false" },
    { "from": "s1", "to": "eh1", "when": "error" },
    { "from": "s2", "to": "eh1", "when": "error" }
  ]
}
```

这段 spec 可以直接放进 `POST /v1/admin/routes` 的 `workflow` 字段（裸 `spec` 也接受）；`ch-dingtalk` / `ch-email` 需先建好。消息内容类似下面时，`t1.total = 2`、`c1` 走 `true`：

```json
{ "title": "待办", "items": [{ "name": "磁盘扩容" }, { "name": "证书续期" }] }
```

## 行为细节与坑

- **求值失败就是节点失败**：类型不匹配、对 `nil` 取字段、数组越界都会让节点 `failed`，错误落在 `node_run.error`。接了 `error` 边走兜底，否则运行失败；transform 没有重试。
- **只能引用已经跑完的节点**：`nodes.<id>` 里只有已落账的输出。节点未执行或输出里没这个字段时取到 `nil`，继续取字段就会报错。
- **空列表先判长度**：`payload.items[0]` 在空列表上直接失败。示例里的 `len(payload.items) > 0 ? … : ''` 就是这个用途——取首项前先给默认值。
- **数字都是浮点**：来自 JSON 的整数在环境里是 `float64`，比较与算术没问题；需要严格整数时在 [script](/workflow/nodes/script) 里用 `Math.trunc`。
- **干跑会真实求值**：dry-run 只把 `send` / `delay` / `wait-until` 换成模拟，transform 照常计算，所以预览里的输出可以信。
- **别用 transform 拼文案**：结果是数据，不会自动进 `send` 的文案；要文本就用 `template`，再引用 `nodes.t1` 的字段。
- **loop 里注意取值来源**：body 内的 `nodes.<id>` 取该节点迭代号最大的那条记录，通常就是最近一次；同一迭代内请优先用 `item` / `index` 传值。
- **出边标签**：transform 的出边只能是**空标签**或 `error`；`error` 边的目标必须是 [error-handler](/workflow/nodes/error-handler)。

## 相关

- [表达式与数据流](/workflow/expressions)
- [template 文案渲染](/workflow/nodes/template)
- [script 脚本](/workflow/nodes/script)
- [condition 条件](/workflow/nodes/condition)
