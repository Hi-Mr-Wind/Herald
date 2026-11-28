---
title: template 文案渲染
description: '用 Go text/template 把结构化 payload 渲染成一段纯文本，输出 {"text": "…"} 供下游引用或写回消息。'
---

# template · 文案渲染

> 把结构化数据渲染成一段**纯文本**，输出 `text`；文案要不要"发出去"，由下游节点决定。

**输出**：`{"text": "渲染后的文案"}`

## 在画布上怎么配

[![template 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/template.jpg)](/shots/nodes/template.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **模板**：Go `text/template` 语法，`{{ .payload.title }}` 与 `{{ payload.title }}` 等价。
- 右侧「可引用的上游输出」会按当前连线列出现成路径，直接抄。

## 什么时候用

- 需要一段给人读的通知文案，且格式固定：值班通知、日报摘要、升级提醒。
- 文案要拼接多个来源：payload 字段、`variables`、上游节点输出。
- 想在发送前把文案定型并留档（运行记录里能直接看到渲染结果）。
- 文案还要参与后续计算：用 [transform](/workflow/nodes/transform) 统计长度或截断，用 [condition](/workflow/nodes/condition) 做关键字判断。
- 需要的是 markdown / 卡片这类结构化格式时，不要用 template 拼 JSON——用 [script](/workflow/nodes/script) 返回对象。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| `template` | string | 是 | — | Go `text/template` 模板源。缺了校验 400：`template 节点 "render" 缺少 with.template`。 |

**没有 `format` 字段**：DSL 草案 §3 里 template 的 `with.format` 在实现中不存在（对照 `internal/flow/types.go` 的 `templateWith`）。

## 最小示例

一个渲染节点：

```json
{
  "id": "render",
  "type": "template",
  "with": {
    "template": "【值班通知】{{ default .payload.title \"未命名告警\" }}"
  }
}
```

放进路由，并把文案交给 send：

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "render", "type": "template", "with": {
      "template": "【值班通知】{{ default .payload.title \"未命名告警\" }}" } },
    { "id": "s1", "type": "send", "with": {
      "channel": "ch-dingtalk-ops", "template": "{{ nodes.render.text }}" } }
  ],
  "edges": [
    { "from": "render", "to": "s1" }
  ]
}
```

::: warning 引用进的是节点输出，不是出站内容
`s1` 的 `with.template` 把文案引进**它自己的节点输出**；实际发出去的内容仍由消息记录（`payload` / `variables` / `format`）构造。要让出站内容真的变成这段文案，见下面「完整示例」里的 `script apply`。
:::

## 输出与下游引用

| 引用 | 含义 |
|---|---|
| `nodes.render.text` | 渲染出来的字符串 |
| `nodes.render.output.text` | 等价写法 |

模板内部也能反向引用上游：用点号或裸名写法取 `nodes.render.text`、`nodes.classify.label`；`nodes.<id>` 对 map 输出还带一个 `output` 别名，`nodes.<id>.output.<字段>` 同样可读。

## 完整示例

结构化 payload → 一段值班通知 → `apply` 写回消息 → 发钉钉并等回执。

```json
{
  "trigger": { "type": "api" },
  "params": [
    { "name": "severity", "type": "string", "required": true }
  ],
  "nodes": [
    {
      "id": "render",
      "type": "template",
      "with": {
        "template": "【值班通知】{{ default .payload.title \"未命名告警\" }}\n级别：{{ default .payload.severity \"P3\" }}\n来源：{{ default .payload.source \"未知\" }}\n触发：{{ .variables.fired_at }}\n摘要：{{ trim (default .payload.content \"无\") }}"
      }
    },
    {
      "id": "apply",
      "type": "script",
      "with": {
        "apply": true,
        "source": "return { payload: Object.assign({}, payload, { content: nodes.render.text }) };"
      }
    },
    { "id": "deliver", "type": "send", "with": { "channel": "ch-dingtalk-ops", "await": true } },
    { "id": "onfail", "type": "error-handler" }
  ],
  "edges": [
    { "from": "render", "to": "apply" },
    { "from": "apply", "to": "deliver" },
    { "from": "deliver", "to": "onfail", "when": "error" }
  ],
  "limits": { "deadline": "10m" }
}
```

- `render` 用 `default` 兜住缺失字段，用 `trim` 清掉 payload 里多余的空白，并用点号写法取 `variables.fired_at` 这个消息变量（来自 `POST /v1/notify` 的 `variables`）。
- `apply` 是 `script` 节点的 `apply: true`：把渲染结果写回 `payload.content`，后续投递立刻看到新值——这是让文案影响出站内容的通道之一（另一条是渠道侧配置的模板）。
- `deliver` 的 `await` 拿回执；死信由 `onfail` 接住。

## 行为细节与坑

### 可用的函数

| 函数 | 作用 |
|---|---|
| `json` | 任意值编码成紧凑 JSON（map 键按字母序） |
| `default` | 值为 nil 或空串时取兜底 |
| `lower` / `upper` | 转小写 / 大写 |
| `trim` | 去首尾空白 |

```text
{{ json .payload }}                      -> {"title":"磁盘告警"}
{{ default .payload.title "未命名告警" }}  -> 有值取原值，nil 或空串取兜底
{{ upper .priority }}                    -> URGENT
{{ trim .payload.content }}              -> 去掉首尾空白
```

### 两种取值写法

```text
{{ .payload.title }}      点号写法：. 开头，取上下文里的 payload
{{ payload.title }}       裸名写法：payload 被注册成零参函数，等价
{{ .nodes.render.text }}  取上游节点输出
```

上下文包含 `payload`、`variables`、`params`、`priority`、`target`、`item`、`index`、`nodes`；loop body 内还有 `with.as` 指定的绑定名（默认 `item`）。

### missingkey=zero 的真实表现

模板按 `missingkey=zero` 渲染：缺失的**叶子键**不报错，但渲染结果要看值的类型；链式访问到 nil 才会失败。三种情况：

| 场景 | 结果 |
|---|---|
| `payload`（`map[string]any`）里没有 `source` 键 | 原样输出 `<no value>`，要用 `default` 兜 |
| `variables`（`map[string]string`）里没有 `fired_at` 键 | 输出空串 |
| 链式取到 nil 再取字段（`nodes.missing` 不存在，还继续取它的 `text`） | **渲染失败**，节点失败 |

### 其它约束

- **渲染失败 = 节点失败**：错误形如 `渲染模板 render: … nil pointer evaluating interface {}.text`；没有 `error` 边 → 整次运行失败（`节点 render 失败: …`）。
- **校验只解析不求值**：保存时只检查模板语法（`节点 "render": 解析模板 render: …`），不检查 `payload` 里有没有这个键——文案的健壮性靠 `default`。
- **不做 HTML 转义**：用的是 `text/template` 而非 `html/template`，`<b>` 原样输出。
- **模板不是表达式引擎**：写不了 `==`、三元、算术；要算先 `transform` / `script`，把结果当上下文引用。Go 模板的 `if` / `range` / `with` 可以用。
- **空白控制**：在模板标记两侧各加一个减号（Go 的空白裁剪标记）可以去掉多余换行，排多行文案时用它压紧格式。
- **`default` 只挡 nil 与空串**：它作用在取值处，所以要包住取值表达式本身，别在输出后再补。

## 相关

- [send 发送](/workflow/nodes/send)
- [transform 数据映射](/workflow/nodes/transform)
- [script 脚本](/workflow/nodes/script)
- [表达式与数据流](/workflow/expressions)
