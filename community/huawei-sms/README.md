# huawei-sms 社区插件

华为云消息&短信服务发送接口（`/sms/batchSendSms/v1`），`runtime: script-js`。协议参照
[sms4j](https://gitee.com/dromara/sms4j) 3.3.6 的 `huawei` 实现与华为云官方 API 文档：
X-WSSE 鉴权，`PasswordDigest = Base64(SHA256(Nonce + Created + APP Secret))`。

- 模式：`outbound`；能力：`text`
- 权限：`http`、`crypto`（SHA-256）；出站域名白名单 `*.myhuaweicloud.com`
- 超时：10000 ms

## 配置字段

| 字段 | 必填 | 说明 |
|---|---|---|
| `app_key` | 是 | 短信应用 APP Key |
| `app_secret` | 是 | 短信应用 APP Secret，`x-secret` |
| `sender` | 是 | 国内短信签名通道号（`from`） |
| `template_id` | 是 | 已审核的模板 ID；可被 `payload.template_id` 覆盖 |
| `app_url` | 是 | APP 接入地址，如 `https://smsapi.cn-north-4.myhuaweicloud.com:443`；插件追加 `/sms/batchSendSms/v1` |
| `signature` | 否 | 签名名称；使用国内短信通用模板时填写 |
| `status_callback` | 否 | 短信状态报告接收地址 |
| `param_keys` | 否 | 逗号分隔的模板参数顺序，例如 `code,expire` |

## 消息与模板变量

华为云 `templateParas` 是 JSON 数组字符串，按模板中 `${1}`、`${2}` 的顺序填充：

1. `payload.template_params` 是数组时直接使用；是对象时需配置 `param_keys`，按其顺序取值。
2. 否则取 `msg.variables`：只有一个变量时取该值；多个变量时需配置 `param_keys`。
3. 都没有时发送单元素数组 `[payload.content || payload.title || "通知"]`。

`payload.template_id` 可覆盖渠道模板。接收方取 `msg.target`；一次投递一个手机号。

## 响应与重试

- 成功：HTTP 2xx 且 `code == "000000"`；`external_id` 取 `result[0].smsMsgId`。
- 可重试：HTTP 429/5xx，以及网络错误/超时（返回 `retryable=true`，由引擎决定重试）。
- 其他业务错误（鉴权、IP 白名单、模板/签名、号码、限额等）不可重试。
- 错误信息为厂商 `code` + `description`；响应摘要最多 300 字符，不含 APP Secret。

## 使用注意

- `sender` 通道号必须与模板所属签名匹配；`app_url` 必须与控制台应用管理中的接入地址一致。
- 华为云默认有流控与日限额；业务限额错误不会自动无限重试。
- 短信发送按条计费，重发前请确认业务可接受重复触达风险。
