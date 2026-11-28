# stream-ws（hosted 渠道）

客户程序订阅平台端点收实时通知（典型：客户产品的站内信、实时看板）：

```
GET /ws/{channel_id}?token=<渠道 token>   （WebSocket 升级）
```

- 推送：文本帧，每帧一个 JSON 信封（id/title/content/format/attachments）；
- 心跳：30s ping/pong（服务端发起，pong 由客户端协议栈自动回）；
- 慢消费者：每会话发送缓冲 64 条，满即断开该会话；
- 鉴权：渠道配置 `token`（`?token=` 或 `Authorization: Bearer`）；留空 = 不鉴权；
- 语义：**仅在线投递、无离线重试**。`require_online: true` 时无人在线 = 投递失败
  （不可重试，进死信）；缺省无人在线也视为成功（external_id: `online=N`）。
  重要通知建议 hosted + outbound 兜底（在线走 WS，离线走邮件/Webhook）。

配置：`token`(x-secret)、`require_online`(bool)、`envelope_template`(可选，覆盖信封模板)。

端点由内核 hosted 运行时承载（internal/hosted），插件只声明信封内容；
SSE 订阅端点见 `stream-sse` 插件。
