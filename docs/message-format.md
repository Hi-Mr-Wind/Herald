# 消息格式规范（Message Format）

> **本文读者**：构造通知内容的发送方、写渠道插件的开发者；
> 读完能填出在任何渠道都可读的 `payload`，并掌握 format 声明、附件约定与降级规则。

本文是 Herald 结构化消息的**格式规范 + 渲染教程**：发送方按 §1 的规范形状填充
`payload`，渠道插件按 §2 的能力匹配与 §4 的降级矩阵渲染——**降级必有兜底**，
任何渠道都不会因为富格式不支持而发不出消息。

对应代码边界：

- 信封结构：`internal/core/types.go` 的 `core.Message`（`Format` / `Attachments` / `Metadata`）；
- 脚本边界：`msg = {target, targets, format, payload, variables, metadata, attachments, priority}`
  （`plugin-spec.md` §4/§5，声明式模板 `.msg` 同键）；
- 官方插件渲染实现：`plugins/*/send.js`，逐插件支持矩阵见各自 README 的「消息格式支持」。

---

## 1. payload 规范形状

一条消息的 `payload` 是一个 JSON 对象。所有渠道共享下面五个**规范键**
（其余键透传不拦，渠道插件可按需读取）：

| 字段 | 类型 | 语义 | 来源与要求 |
|---|---|---|---|
| `title` | string | 短标题（一行，不超过 ~30 字） | 发送方填；缺省时插件取纯文本首行或"通知" |
| `content` | string | 纯文本正文 | **永远存在**——这是所有降级路径的兜底 |
| `markdown` | string | 富文本正文（markdown 源文） | 可选；存在即触发富渲染 |
| `card` | object | 卡片装饰：`{image?, link?, link_text?, ...}` | 可选；`image`/`link` 为 URL 字符串，`link_text` 为按钮/锚文本（缺省"查看详情"）；`...` 为渠道自定义扩展（见 §5） |
| `attachments` | array | 附件**引用数组**（只传引用不传二进制，见 §3） | 可选；与信封字段 `Message.Attachments` 同形，后者优先 |

### 渲染优先级

> **card > markdown > content/title**

- `card` 不含正文，它携带的是图文装饰（`image`/`link`）；正文源仍是
  `markdown` > `content` > `title` > `"通知"`；
- `markdown` 存在时它取代 `content` 成为富渲染正文（`content` 留作纯文本兜底，
  不重复渲染）；
- 富渲染**触发条件**：`payload.markdown` 或 `payload.card` 存在，或
  `msg.format` 为 `markdown` / `card`。

### 脚本边界里的形状

`msg.attachments`（信封字段）在脚本属性访问时键为 Go 字段名
`Type/URL/Name/MIME/Size`（宿主结构体直通）；`payload.attachments`（JSON 透传）
为小写 `type/url/name/mime/size`。官方插件统一做了大小写归一化，
插件作者按两种拼写兼容读取即可（`a.url || a.URL`），序列化
（`host.json.encode`、模板 `{{ json }}`）后恒为小写 json 标签。

---

## 2. format 字段与渠道能力匹配

`Message.Format`（`msg.format`）是发送方对**这条消息最强形态**的声明：

| 取值 | 含义 | 典型 payload |
|---|---|---|
| `text` / 缺省 | 纯文本 | 只有 `title`/`content` |
| `markdown` | 富文本 | 带 `markdown` |
| `card` | 图文卡片 | 带 `card`（可叠加 `markdown`） |
| `custom` | 渠道私有形态 | 富数据放 `payload.extras.<插件id>`（§5） |

**三方约定（发送方声明 → 平台匹配 → 渠道尽力渲染）**：

1. **发送方声明**：`format` 按消息最强形态填；不填按 `text` 处理；
2. **平台匹配**：路由/模板层用 `plugin.yaml` 的 `capabilities`
   （`text` / `markdown` / `card` / `attachment`，见 `plugin-spec.md` §11）
   感知渠道能力，可按需做路由偏好——但**能力不匹配不是错误**；
3. **渠道尽力渲染**：能力不匹配时渠道按 §4 降级矩阵尽力渲染，
   **降级必有兜底**（最差也发出 `content` 纯文本），消息不丢、不失败。

官方插件能力声明（`plugin.yaml` → `capabilities`）：

| 插件 | capabilities | 说明 |
|---|---|---|
| `dingtalk-robot` | `text, markdown, card` | card 降级进 markdown（图片内嵌、按钮降级链接） |
| `feishu-robot` | `text, markdown, card` | interactive 卡片原生渲染 |
| `wecom-robot` | `text, markdown` | 企微 markdown 不支持图片，card 只降级出链接 |
| `email` | `text, markdown, attachment` | HTML 富文本 + 附件链接列表 |
| `sms-generic` / `qq-bot` | `text` | 纯文本提纯 |
| `webhook` | `text` | 透传通道，payload 原样带走（不做渲染，能力表只列 text） |

---

## 3. 附件（引用式）

附件**只传引用不传二进制**：消息里放 URL，渠道自己去拉（或只发链接）。

| 字段 | 类型 | 说明 |
|---|---|---|
| `type` | string | 五类：`image` \| `audio` \| `video` \| `file` \| `link` |
| `url` | string | 必填，可公网访问的 URL |
| `name` | string | 展示名（文件名）；缺省渲染为"附件" |
| `mime` | string | MIME 类型，可选 |
| `size` | int64 | 字节数，可选（供展示/限额判断） |

约定：

- 同一附件可放在信封 `Message.Attachments`（一等字段，进 `msg.attachments`）
  或 `payload.attachments`（可移植副本，透传渠道直接带走）；**信封字段优先**；
- **大文件先上传拿 URL** 再发消息——消息体本身保持轻量。平台内置附件资产库
  `POST /v1/assets`（multipart 字段 `file`，≤5MB，png/jpeg/gif/webp/pdf/txt，
  内容寻址去重，详见 [api.md](api.md) 附件资产库）；上传后把返回的
  `/v1/assets/ast_…` 拼上部署域名填进 `url`：

  ```json
  "attachments": [
    { "type": "image", "url": "https://push.example.com/v1/assets/ast_3fa2…", "name": "chart.png" }
  ]
  ```

  `GET /v1/assets/{id}` 是**免鉴权公开读**（前端 `<img>` 可直连，immutable 强缓存），
  渠道侧拉取也无需凭据；不用平台资产库时，换成你自己的对象存储 URL 同样成立；
- 附件的渲染降级按 §4 矩阵：能内嵌的内嵌（图片），不能内嵌的降级为
  `[名称](url)` 链接列表，无链接能力的渠道（短信/QQ）提纯忽略。

---

## 4. 降级矩阵

行 = payload 字段，列 = 渠道，格 = 渲染结果。
所有渠道的正文兜底都是 `content` > `title` > `"通知"`——**降级必有兜底**。

| 字段 | 钉钉 | 飞书 | 企微 | 邮件 | 短信 | QQ | webhook |
|---|---|---|---|---|---|---|---|
| `title` | markdown/text 的 title（缺省取纯文本首行） | 卡片 header 标题 | 进正文回退链 | `<h2>` 标题 / 主题 | 进正文回退链 | 进正文回退链 | 透传 |
| `content` | text 正文 / markdown 兜底 | text 正文 / markdown 元素兜底 | text 正文 / markdown 兜底 | `<p>` 段落 / text/plain 正文 | 短信正文 | 消息正文 | 透传 |
| `markdown` | `msgtype:markdown` 的 `text` | 卡片 `markdown` 元素 | `msgtype:markdown` 的 `content` | 极简转 HTML（`#`→`<h3>`、`**`→`<b>`、`*`→`<i>`、`[t](u)`→`<a>`、换行→`<br>`） | 提纯忽略 | 提纯忽略 | 透传 |
| `card.image` | `![](url)` 内嵌图片 | `img` 元素原图内嵌 | `[图片](url)` 链接（企微不支持图片语法） | `<img src>` 内嵌 | 提纯忽略 | 提纯忽略 | 透传 |
| `card.link` | `[文案](url)` 链接行 | `action` primary 按钮 | `[文案](url)` 链接行 | 按钮行 `<a href>` | 提纯忽略 | 提纯忽略 | 透传 |
| `attachments` | `[名称](url)` 链接列表 | markdown 元素内 `[名称](url)` 列表 | `[名称](url)` 链接列表 | `<ul><li><a>` 列表 / text 罗列 | 提纯忽略 | 提纯忽略 | 透传（含 `payload.attachments`） |

（钉钉/企微的 card.link 文案取 `card.link_text`，缺省"查看详情"；
`title` 在钉钉 markdown 里是消息级 title 字段，其余渠道进正文/标题。）

---

## 5. extras 约定：渠道特有富数据

主 `payload` 保持**可移植**（换渠道不改消息）；渠道私有的富数据放进：

```
payload.extras.<插件id>
```

例如钉钉的按钮卡片（actionCard）、飞书的多列布局模板：

```json
{
  "title": "发布完成",
  "content": "v1.4.2 已全量",
  "card": { "image": "https://cdn.example.com/ok.png", "link": "https://example.com/v1.4.2" },
  "extras": {
    "dingtalk-robot": {
      "msgtype": "actionCard",
      "actionCard": { "title": "发布完成", "text": "v1.4.2 已全量", "btns": [{"title": "详情", "actionURL": "https://example.com/v1.4.2"}] }
    }
  }
}
```

约定：

- 插件只读**自己**的 `payload.extras.<插件id>`；读到即优先于规范字段渲染，
  规范字段仍是兜底；
- extras 里的东西不做跨渠道承诺——它随 webhook 透传可以，但其他渠道不认识就忽略；
- 判定/重试逻辑不因 extras 改变。

---

## 6. 完整示例：同一份 card 消息的四渠道对照

发送方构造一份 `format: card` 的发布通知（payload 规范形状）：

```json
{
  "format": "card",
  "payload": {
    "title": "发布完成",
    "content": "v1.4.2 已全量，错误率 0.01%",
    "markdown": "# 发布完成\n**v1.4.2** 已全量，错误率 0.01%\n[变更清单](https://example.com/changelog)",
    "card": {
      "image": "https://cdn.example.com/release.png",
      "link": "https://example.com/changelog",
      "link_text": "查看变更清单"
    }
  },
  "attachments": [
    { "type": "file", "url": "https://cdn.example.com/report.pdf", "name": "发布报告.pdf", "mime": "application/pdf", "size": 20480 }
  ]
}
```

### 四个渠道的实际发送效果

**钉钉（markdown 消息）**——markdown 正文 + 卡片图内嵌 + 按钮降级链接 + 附件链接：

```json
{"msgtype":"markdown","markdown":{"title":"发布完成","text":"# 发布完成\n**v1.4.2** 已全量，错误率 0.01%\n[变更清单](https://example.com/changelog)\n![](https://cdn.example.com/release.png)\n[查看变更清单](https://example.com/changelog)\n[发布报告.pdf](https://cdn.example.com/report.pdf)"}}
```

**飞书（interactive 卡片）**——markdown 元素 → img 元素 → action 按钮，附件进 markdown 元素：

```json
{"msg_type":"interactive","card":{"config":{"wide_screen_mode":true},
 "header":{"title":{"tag":"plain_text","content":"发布完成"}},
 "elements":[
   {"tag":"markdown","text":"# 发布完成\n**v1.4.2** 已全量，错误率 0.01%\n[变更清单](https://example.com/changelog)\n[发布报告.pdf](https://cdn.example.com/report.pdf)"},
   {"tag":"img","img":{"src":"https://cdn.example.com/release.png","alt":{"tag":"plain_text","content":"发布完成"}}},
   {"tag":"action","actions":[{"tag":"button","text":{"tag":"plain_text","content":"查看变更清单"},"url":"https://example.com/changelog","type":"primary"}]}
 ]}}
```

**企微（markdown 消息）**——图片语法不支持，`card.image` 降级为 `[图片](url)` 链接：

```json
{"msgtype":"markdown","markdown":{"content":"# 发布完成\n**v1.4.2** 已全量，错误率 0.01%\n[变更清单](https://example.com/changelog)\n[图片](https://cdn.example.com/release.png)\n[查看变更清单](https://example.com/changelog)\n[发布报告.pdf](https://cdn.example.com/report.pdf)"}}
```

**邮件（HTML + text/plain）**——标题/正文/图片/按钮行/附件列表，纯文本回退罗列链接：

```html
<h2>发布完成</h2><h3>发布完成</h3><br><b>v1.4.2</b> 已全量，错误率 0.01%<br><a href="https://example.com/changelog">变更清单</a><p><img src="https://cdn.example.com/release.png" alt=""></p><p><a href="https://example.com/changelog">查看变更清单</a></p><ul><li><a href="https://cdn.example.com/report.pdf">发布报告.pdf</a></li></ul>
```

text/plain 回退（不支持 HTML 的客户端）：

```text
v1.4.2 已全量，错误率 0.01%
查看变更清单: https://example.com/changelog
发布报告.pdf: https://cdn.example.com/report.pdf
```

### 同一消息在短信/QQ/webhook 的效果

- **短信 / QQ**：提纯忽略 markdown/card/attachments，只发
  `content`：`v1.4.2 已全量，错误率 0.01%`（纯文本降级示范）；
- **webhook**：`payload` 原样透传（含 `card` 与 `payload.attachments`），
  对端自行渲染；需要信封级字段时按 §5 的 extras 约定携带。

---

## 附：发送方检查清单

1. `content` 永远填（一行纯文本摘要即可）——它是所有降级的兜底；
2. `format` 按最强形态声明（`markdown`/`card`），路由可以按能力偏好分发；
3. 附件只传 URL 引用，大文件先上对象存储（`/v1/assets` 规划中）；
4. 渠道私有富数据放 `payload.extras.<插件id>`，主 payload 保持可移植；
5. 不确定渠道能力时什么都不用做——降级矩阵保证最差也有纯文本。

---

## 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [integration.md](integration.md) | 发送 API 字段表与结果回调 |
| [api.md](api.md) | `POST /v1/notify` 全字段与响应（字段以该文为准） |
| [specs/plugin-spec.md](specs/plugin-spec.md) | 渠道能力声明（capabilities）与脚本边界数据形状 |
| [plugin-development.md](plugin-development.md) | 插件里的渲染实现（`plugins/*/send.js`） |
| [security.md](security.md) | 安全说明 |
