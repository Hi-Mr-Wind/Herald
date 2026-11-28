---
title: 消息格式规范
description: payload 的五个规范键、渲染优先级、format 与渠道能力匹配、附件引用与完整的降级矩阵。
---

# 消息格式规范

> Herald 的消息是**结构化信封**：发送方填规范键，渠道按自己的能力尽力渲染。核心承诺只有一句——**降级必有兜底**，任何渠道都不会因为不支持富格式而发不出去。

## 1. payload 的五个规范键

`payload` 是一个 JSON 对象。这五个键所有渠道都认识，其余键透传不拦（插件可自行读取）：

| 键 | 类型 | 语义 | 要求 |
|---|---|---|---|
| `title` | string | 短标题（一行，约 30 字内） | 缺省时插件取纯文本首行或"通知" |
| `content` | string | 纯文本正文 | **永远兜底**——所有降级路径的最终形态 |
| `markdown` | string | 富文本正文（Markdown 源文） | 存在即触发富渲染 |
| `card` | object | 图文装饰：`{image?, link?, link_text?}` | `image`/`link` 是 URL，`link_text` 缺省"查看详情" |
| `attachments` | array | 附件**引用**数组（不传二进制） | 与信封字段同形，信封字段优先 |

### 渲染优先级

```text
card > markdown > content/title
```

注意 `card` 不含正文，它只是图文装饰；正文来源仍是 `markdown` > `content` > `title` > `"通知"`。

富渲染的触发条件：`payload.markdown` 或 `payload.card` 存在，或 `msg.format` 为 `markdown` / `card`。

## 2. format 与渠道能力

`format` 是发送方对"这条消息最强形态"的声明：

| 取值 | 含义 | 典型 payload |
|---|---|---|
| `text` / 缺省 | 纯文本 | 只有 `title`/`content` |
| `markdown` | 富文本 | 带 `markdown` |
| `card` | 图文卡片 | 带 `card`（可叠加 `markdown`） |
| `custom` | 渠道私有形态 | 富数据放 `payload.extras.<插件id>` |

三方约定：

1. **发送方声明**：按最强形态填，不填按 `text`；
2. **平台匹配**：路由可用插件的 `capabilities` 做偏好，但**能力不匹配不是错误**；
3. **渠道尽力渲染**：不匹配就降级，最差也发出 `content` 纯文本，消息不失败。

官方插件的能力声明：

| 插件 | capabilities | 说明 |
|---|---|---|
| `dingtalk-robot` | text / markdown / card | card 降级进 markdown（图片内嵌、按钮降级链接） |
| `feishu-robot` | text / markdown / card | interactive 卡片原生渲染 |
| `wecom-robot` | text / markdown | 企微 markdown 不支持图片，card 只降级出链接 |
| `email` | text / markdown / attachment | HTML 富文本 + 附件链接列表 |
| `sms-generic` / `qq-bot` | text | 纯文本提纯 |
| `webhook` | text | 透传通道，payload 原样带走 |

## 3. 附件：只传引用

| 字段 | 类型 | 说明 |
|---|---|---|
| `type` | string | `image` / `audio` / `video` / `file` / `link` |
| `url` | string | 必填，可公网访问 |
| `name` | string | 展示名，缺省"附件" |
| `mime` | string | MIME 类型，可选 |
| `size` | int64 | 字节数，可选 |

约定：

- 附件放在信封 `attachments`（一等字段，进 `msg.attachments`）或 `payload.attachments`（可移植副本）；**信封字段优先**；
- 大文件先上传拿 URL：`POST /v1/assets`（multipart 字段 `file`，≤ 5MB，png/jpeg/gif/webp/pdf/txt），返回 `url`；
- `GET /v1/assets/{id}` 是**免鉴权公开读**，前端 `<img>` 可直连、渠道侧拉取无需凭据；
- 不用平台资产库时，换成你自己的对象存储 URL 同样成立。

```json
{
  "route_id": "ops-alert",
  "format": "card",
  "payload": {
    "title": "主从延迟告警",
    "content": "延迟 42s，已持续 3 分钟",
    "markdown": "**延迟 42s**，已持续 3 分钟，请检查复制链路。",
    "card": { "image": "https://example.com/chart.png", "link": "https://grafana.example.com/d/abc", "link_text": "打开看板" }
  },
  "attachments": [
    { "type": "image", "url": "https://push.example.com/v1/assets/ast_3fa2", "name": "lag.png" }
  ]
}
```

## 4. 降级矩阵

行是 payload 字段，列是渠道，格是实际渲染结果。所有渠道的正文兜底都是 `content` > `title` > `"通知"`。

| 字段 | 钉钉 | 飞书 | 企微 | 邮件 | 短信 | QQ | webhook |
|---|---|---|---|---|---|---|---|
| `title` | markdown/text 的 title | 卡片 header | 进正文回退链 | `<h2>` / 主题 | 进正文 | 进正文 | 透传 |
| `content` | text 正文 / 兜底 | text 正文 / 兜底 | text 正文 / 兜底 | `<p>` / text/plain | 短信正文 | 消息正文 | 透传 |
| `markdown` | `msgtype:markdown` | 卡片 markdown 元素 | `msgtype:markdown` | 极简转 HTML | 提纯忽略 | 提纯忽略 | 透传 |
| `card.image` | `![](url)` 内嵌 | `img` 元素内嵌 | 降级为链接 | `<img>` 内嵌 | 忽略 | 忽略 | 透传 |
| `card.link` | `[文案](url)` | primary 按钮 | `[文案](url)` | `<a>` 按钮 | 忽略 | 忽略 | 透传 |
| `attachments` | `[名称](url)` 列表 | markdown 链接列表 | 链接列表 | `<ul><li><a>` | 忽略 | 忽略 | 透传 |

邮件把 markdown 转 HTML 的规则很克制：`#` → `<h3>`、`**` → `<b>`、`*` → `<i>`、`[t](u)` → `<a>`、换行 → `<br>`。

## 5. 渠道私有富数据：extras

主 payload 保持可移植（换渠道不改消息）；渠道私有的富数据放在：

```text
payload.extras.<插件id>
```

例如钉钉的 actionCard、飞书的多列布局模板。这样同一份消息可以同时喂给多个渠道，而每个渠道只读自己认识的那部分。

## 6. 发送方检查清单

- [ ] `content` 一定有值（它是所有降级的兜底）；
- [ ] `title` 短且能独立表达（短信、QQ 只剩它和 `content`）；
- [ ] 需要富效果时填 `markdown` 或 `card`，并确认目标渠道的能力；
- [ ] 附件用公网可访问的 URL，或先上传到 `/v1/assets`；
- [ ] 别把二进制塞进 payload；
- [ ] 渠道私有内容放 `extras.<插件id>`。

## 相关

- 投递策略与去重：[投递策略规范](/reference/policy)
- 官方渠道能力清单：[官方渠道清单](/plugins/official)
- 插件怎么渲染这些字段：[开发自己的插件](/plugins/development)
