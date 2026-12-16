# qiniu-sms 社区插件

七牛云云短信发送，`runtime: script-js`。签名算法与 [sms4j](https://gitee.com/dromara/sms4j) 3.3.6
的 `qiniu` 实现一致（`Qiniu <AccessKey>:<base64url(HMAC-SHA1(SecretKey, dataToSign))>`）；
请求路径与字段按七牛官方 Go SDK 对齐为 `POST /v1/message`，并补上 `signature_id`：

```json
{
  "signature_id": "签名 ID",
  "template_id": "模板 ID",
  "mobiles": ["13800138000"],
  "parameters": { "code": "123456" }
}
```

> 说明：sms4j 3.3.6 调用的 `/v1/message/single` 与当前七牛官方 SDK 的 `/v1/message`
> 不一致，且旧实现未携带 `signature_id`。本插件采用官方 SDK 的当前形态，避免签名 ID 丢失。

- 模式：`outbound`；能力：`text`
- 权限：`http`、`crypto`（HMAC-SHA1）；出站域名白名单 `sms.qiniuapi.com`
- 超时：10000 ms

## 配置字段

| 字段 | 必填 | 说明 |
|---|---|---|
| `access_key_id` | 是 | 七牛云 AccessKey |
| `access_key_secret` | 是 | 七牛云 SecretKey，`x-secret` |
| `signature_id` | 是 | 已审核的短信签名 ID |
| `template_id` | 是 | 已审核的模板 ID；可被 `payload.template_id` 覆盖 |
| `template_name` | 否 | 单变量模板参数名，默认 `code` |
| `param_keys` | 否 | 逗号分隔的模板变量顺序，例如 `code,expire` |
| `endpoint` | 否 | 接口地址，默认 `https://sms.qiniuapi.com/v1/message`；改域名需同步改 `hosts` |

## 消息与模板变量

`parameters` 是**命名对象**，键名必须与模板变量名一致。取值顺序：

1. `payload.template_params`：对象直接作为变量；数组需配置 `param_keys`（单元素数组自动填入 `template_name`）。
2. `msg.variables`：对象整体作为变量；配置了 `param_keys` 时按该顺序取键。
3. 二者都没有：`{ "<template_name 或 code>": payload.content || payload.title || "通知" }`。

`payload.template_id` 可覆盖渠道模板。接收方取 `msg.target`；一次投递一个手机号。

## 响应与重试

- 成功：HTTP 2xx、无 `error` 且 `job_id` 非空；`external_id` 取 `job_id`。
- 可重试：HTTP 429/5xx，以及网络错误/超时（返回 `retryable=true`，由引擎决定重试）。
- 其余 4xx / 业务错误不可重试；错误摘要最多 300 字符，不包含 SecretKey。

## 使用注意

- 七牛短信的签名、模板须在控制台审核通过；`parameters` 的键名要与模板占位符一致。
- `X-Qiniu-Date` 同时参与请求签名，时钟偏差过大会被七牛拒绝。
- 短信发送按条计费，重发前请确认业务可接受重复触达风险。
