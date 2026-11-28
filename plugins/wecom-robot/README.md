# wecom-robot 插件

企业微信群机器人推送（官方，`runtime: script-js`）：把文本/Markdown 消息发到企业微信群机器人
Webhook。消息格式见 `docs/message-format.md`。原为 declarative 驱动，因 markdown/text
分支与卡片/附件降级需要条件拼接（模板表达困难）改为 script-js，判定逻辑不变
（`status == 200 && errcode == 0` 成功；`status >= 500 || 429` 可重试）。

- 模式：`outbound`；能力：`text`、`markdown`
- 权限：`http`（`hosts` 留空 = 不限出站域名，由宿主 SSRF 策略兜底）
- 超时上限：5000 ms

## 配置字段

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `webhook` | string | 是 | 群机器人 Webhook 地址（含 key） |

## 消息格式支持

| 字段 | 渲染结果 | 降级规则 |
|---|---|---|
| `title` | 提纯进正文回退链（content > title） | 缺省"通知" |
| `content` | text 消息正文 / markdown 正文兜底 | 兜底字段，永远存在 |
| `markdown` | `{"msgtype":"markdown","markdown":{"content":...}}` | 无 → text 消息 |
| `card.image` | `[图片](url)` 链接行 | 企微 markdown 不支持图片语法，降级为链接 |
| `card.link` | `[文案](url)` 链接行（`card.link_text` 缺省"查看详情"） | 按钮降级为链接 |
| `attachments` | `[名称](url)` 链接列表 | text 消息忽略 |

- 富渲染触发条件：`payload.markdown` / `payload.card` 存在，或 `msg.format` 为 `markdown|card`。
- 降级：无 markdown/card 时仅纯文本（text 消息，content > title > "通知"）。

## 请求与响应

POST `webhook`，`Content-Type: application/json`：

```json
{"msgtype":"text","text":{"content":"消息正文"}}
```

或（富渲染）：

```json
{"msgtype":"markdown","markdown":{"content":"**加粗**\n[查看详情](https://example.com)"}}
```

判定：`status == 200 && json != nil && json.errcode == 0` 成功；
`status >= 500 || status == 429` 记为可重试失败，
其余业务错误（`errcode != 0`）不可重试。重试次数与间隔由引擎决定。

## 使用注意

- **安全设置**：企业微信群机器人支持关键词、IP 白名单；在企业微信管理侧配置。
  不满足时企业微信返回非 0 `errcode`，按不可重试失败处理。
- **markdown 语法**：企微 markdown 仅支持标题、加粗、链接、行内代码、引用；
  图片语法 `![](url)` 不生效（card.image 因此降级为 `[图片](url)` 链接）。
- **频率限制**：企业微信对机器人消息有频率限制（详见企业微信官方文档），
  超出时返回相应 `errcode`；限流与重试由引擎统一执行。
