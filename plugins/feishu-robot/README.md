# 飞书群机器人

向飞书群自定义机器人发送文本 / Interactive 卡片消息（消息格式见 `docs/message-format.md`）。
支持关键词、IP 白名单、**签名校验**三种安全模式
（签名校验模式填 `secret`，脚本自动按官方算法生成 timestamp/sign 附加到 URL）。

## 配置字段

| 字段 | 必填 | 说明 |
|---|---|---|
| `webhook` | 是 | 群设置 → 自定义机器人 → Webhook 地址 |
| `secret` | 签名校验模式必填 | 签名密钥；`x-secret` 加密存储 |

## 消息格式支持

| 字段 | 渲染结果 | 降级规则 |
|---|---|---|
| `title` | 卡片 header 标题（缺省取纯文本首行） | 缺省"通知" |
| `content` | text 消息正文 / 卡片 markdown 元素 | 兜底字段，永远存在 |
| `markdown` | 卡片 markdown 元素（触发富渲染） | 无 → text 消息 |
| `card.image` | `img` 元素原图内嵌（markdown 之后） | text 消息忽略 |
| `card.link` | `action` 按钮（primary，文案 `card.link_text` 缺省"查看详情"） | text 消息忽略 |
| `attachments` | markdown 元素内 `[名称](url)` 链接列表 | text 消息忽略 |

- 富渲染触发条件：`payload.markdown` / `payload.card` 存在，或 `msg.format` 为 `markdown|card`；
  触发后发 `msg_type: interactive` 卡片，元素顺序固定为 markdown → img → action。
- 降级：无 markdown/card 时仅纯文本（text 消息，content > title > "通知"）。

## 注意

- 响应兼容新版 `{"code":0}` 与旧版 `{"StatusCode":0}`；
- 签名算法与钉钉同款：`sign = urlencode(base64(hmac_sha256(secret, timestamp + "\n" + secret)))`。
