# sms-generic 插件

通用签名 HTTP 短信网关示例（官方，`runtime: script-js`）：带 HMAC-SHA256 签名调用
HTTP 短信接口发送文本短信。协议细节是**示例**，接真实网关前按其文档调整
send.js 的参数表与签名串拼接规则。

- 模式：`outbound`；能力：`text`
- 权限：`http`、`crypto`（hmac-sha256）、`render`
- 超时上限：5000 ms

## 配置字段

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `endpoint` | string | 是 | 短信网关 HTTP(S) 接口地址 |
| `app_key` | string | 是 | 应用标识，参与签名 |
| `app_secret` | string（x-secret） | 是 | 应用密钥，HMAC-SHA256 签名的 key |
| `sign_name` | string | 否 | 签名/通道名称；示例参数表预留未用，按需加入 |

## payload 约定（回退链）

| 字段 | 说明 |
|---|---|
| `payload.content` | 短信正文（优先） |
| `payload.title` | `content` 缺失或为空时回退为正文 |
| 二者皆缺 | 正文取 `通知` |
| 手机号 | `msg.target` |

## 消息格式支持

| 字段 | 渲染结果 |
|---|---|
| `title` | 进正文回退链 |
| `content` | 短信正文（兜底字段，永远存在） |
| `markdown` / `card` / `attachments` | 提纯忽略 |

降级：仅纯文本（markdown/card/attachments 提纯忽略，只发 content/title）。

## 请求与响应（示例规则）

POST `endpoint`，JSON body：

```json
{"app_key":"ak","timestamp":"2026-01-01T00:00:00+08:00","phone":"138xxxx0000","content":"正文","sign":"<hmac-sha256 hex>"}
```

- `timestamp` 为 `host.time.now()` 的 RFC3339 字符串；
- `sign = HMAC-SHA256(app_secret, app_key + timestamp + phone + content)`，hex 小写
  64 字符。**拼接规则是示例，按你的网关调整**（有的网关要求参数排序、空值剔除、
  SHA1/MD5 等）。

判定：`resp.json.code == 0` 成功（`external_id` 取 `resp.json.biz_id`，缺失则为空）；
`status >= 500 || status == 429` 可重试；其余业务错误不可重试，error 带响应摘要。

## 使用注意

- **签名**：签名串拼接顺序是示例；接真实网关时以其文档为准（常见差异：
  参数字典序排序、空值剔除、时间戳秒级、签名编码 base64 而非 hex）。
- **失败与重试**：响应层面失败按上表 retryable 规则返回；宿主网络异常
  （连接失败/超时）以异常形式冒泡为适配器错误，不重试。重试次数与间隔由引擎决定。
- **频率限制**：短信网关一般有频率与日限额，超出时按网关返回的业务错误处理。
