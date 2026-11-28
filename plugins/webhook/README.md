# webhook 插件

通用 HTTP Webhook 推送插件（官方，`runtime: declarative`）。
把消息渲染成 JSON 信封发到任意 HTTP(S) 端点，零代码覆盖大多数自定义协议；
需要多步请求、签名链等复杂逻辑时，可按 `docs/specs/plugin-spec.md` §7
升级为 `script-js` 插件，渠道配置与路由引用完全不动。

- 模式：`outbound`；能力：`text`
- 权限：`http`（`hosts` 留空 = 不限制出站域名，由宿主 SSRF 策略兜底）
- 超时上限：10000 ms

## 请求怎么发

| 项 | 取值 |
|---|---|
| method | `{{ default .config.method "POST" }}` |
| url | `{{ .config.endpoint }}` |
| Content-Type | `application/json` |
| Authorization | `{{ default .config.auth "" }}`，auth 为空时不发送 |
| 自定义请求头 | `config.headers`（字符串键值），与内置头同名时以内置为准 |
| body | JSON 信封：`{"id", "target", "payload", "variables"}` |

响应判定：`status >= 200 && status < 300` 成功；
`status >= 500 || status == 429` 记为可重试失败（重试次数与间隔由引擎决定）。

## 消息格式支持

| 字段 | 渲染结果 |
|---|---|
| `title` / `content` / `markdown` / `card` / `attachments` | 随 `payload` 原样透传（`payload.attachments` 引用数组一并带走） |

- 透传通道：本插件不做任何渲染/降级，对端拿到完整 payload 自行渲染；
  需要信封级字段（`format`/`metadata`/`msg.attachments`）的对端可按
  `docs/message-format.md` §5 的 extras 约定在 payload 内携带。

## 配置字段

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `endpoint` | string | 是 | 接收消息的 HTTP(S) 端点，如 `https://example.com/hook` |
| `method` | string | 否 | HTTP 方法：GET/POST/PUT/PATCH/DELETE，默认 POST |
| `auth` | string（x-secret） | 否 | 写入 Authorization 头的值（如 `Bearer xxx`），留空不发送该头 |
| `headers` | object | 否 | 附加请求头，键值均为字符串；与内置头同名时以内置为准 |
| `timeout_ms` | number | 否 | 单次请求超时（毫秒），可小于插件上限 10000 |

## curl 示例

向 `https://example.com/hook` 推送一条通知（等价于插件发出的请求）：

```bash
curl -X POST 'https://example.com/hook' \
  -H 'Content-Type: application/json' \
  -H 'Authorization: Bearer <token>' \
  -d '{"id":"msg_01H8","target":"u_42","payload":{"title":"支付超时率 > 5%","severity":"P1"},"variables":{"tenant":"acme"}}'
```
