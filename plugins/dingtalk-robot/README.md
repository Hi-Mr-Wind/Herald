# 钉钉群机器人

向钉钉群自定义机器人发送文本 / Markdown 消息（消息格式见 `docs/message-format.md`）。
支持三种安全模式中的两种：

| 安全模式 | 配置 |
|---|---|
| 自定义关键词 | 只填 Webhook（关键词需包含在消息内容里） |
| IP 白名单 | 只填 Webhook |
| **加签** | 填 Webhook + **加签密钥**（SEC 开头；脚本自动生成 timestamp/sign 附加到 URL） |

## 配置字段

| 字段 | 必填 | 说明 |
|---|---|---|
| `webhook` | 是 | 群设置 → 自定义机器人 → Webhook 地址 |
| `secret` | 加签模式必填 | 加签密钥；`x-secret` 加密存储 |

## 消息格式支持

| 字段 | 渲染结果 | 降级规则 |
|---|---|---|
| `title` | markdown 消息的 `title`（缺省取纯文本首行） | 缺省"通知" |
| `content` | text 消息正文 | 兜底字段，永远存在 |
| `markdown` | markdown 消息 `text`（触发富渲染） | 无 → text 消息 |
| `card.image` | markdown 末尾 `![](url)` 内嵌图片 | text 消息忽略 |
| `card.link` | `[文案](url)` 链接行（`card.link_text` 缺省"查看详情"） | 按钮降级为链接 |
| `attachments` | `[名称](url)` 链接列表 | text 消息忽略 |

- 渲染优先级：card > markdown > content/title（card 不含正文，正文仍取 markdown/content）；
  富渲染触发条件：`payload.markdown` / `payload.card` 存在，或 `msg.format` 为 `markdown|card`。
- 降级：无 markdown/card 时仅纯文本（text 消息，content > title > "通知"）。

## 注意

- 机器人有频控（约 20 条/分钟），触发后钉钉返回 errcode 410102/130101 等，本插件按 HTTP 状态决定重试；
- 签名算法：`sign = urlencode(base64(hmac_sha256(secret, timestamp + "\n" + secret)))`，
  与钉钉官方文档一致（timestamp 为毫秒字符串）。
