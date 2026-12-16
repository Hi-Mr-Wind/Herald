# tencent-sms 社区插件

腾讯云短信服务（`SendSms`，API 版本 `2021-01-11`），`runtime: script-js`。协议参照
[sms4j](https://gitee.com/dromara/sms4j) 3.3.6 的 `tencent` 实现，使用 TC3-HMAC-SHA256 签名。

- 模式：`outbound`；能力：`text`
- 权限：`http`、`crypto`（HMAC-SHA256 / SHA-256）；出站域名白名单 `sms.tencentcloudapi.com`
- 超时：10000 ms

## 配置字段

| 字段 | 必填 | 说明 |
|---|---|---|
| `secret_id` | 是 | 腾讯云 API 密钥 SecretId |
| `secret_key` | 是 | 腾讯云 API 密钥 SecretKey，`x-secret` |
| `sdk_app_id` | 是 | 短信应用 SDK AppID（SmsSdkAppId） |
| `sign_name` | 是 | 已审核的签名内容（SignName） |
| `template_id` | 是 | 已审核的模板 ID；可被 `payload.template_id` 覆盖 |
| `param_keys` | 否 | 逗号分隔的模板参数顺序，例如 `code,expire` |
| `region` | 否 | 地域，默认 `ap-guangzhou` |
| `endpoint` | 否 | 接口地址，默认 `https://sms.tencentcloudapi.com/`；改域名需同步改 `hosts` |

## 消息与模板变量

腾讯云的模板参数是**有序数组** `TemplateParamSet`。取值顺序：

1. `payload.template_params` 是数组时直接使用；是对象时需配置 `param_keys`，按其顺序取值。
2. 否则取 `msg.variables`：只有一个变量时取该值；多个变量时需配置 `param_keys`。
3. 都没有时发送单元素数组 `[payload.content || payload.title || "通知"]`。

`payload.template_id` 可覆盖渠道模板。

接收方取 `msg.target`，大陆 11 位手机号会自动补 `+86`；已带 `+` 的国际号码保持不变。
一次投递一个手机号。

## 响应与重试

- 成功：`Response` 存在且无 `Error`，`SendStatusSet` 非空且每项 `Code == "Ok"`；
  `external_id` 取首个 `SerialNo`（缺失回退 `RequestId`）。
- 可重试：HTTP 429/5xx；`SendStatusSet` 或 `Error` 中匹配 `LimitExceeded` /
  `RequestLimitExceeded` / `InternalError` / `ServiceUnavailable` 的错误码。
- 鉴权失败、模板/签名错误、余额不足、号码非法等业务错误不可重试。
- 网络错误/超时会转换为 `retryable=true` 的失败，重试次数与退避由 Herald 引擎统一决定。

## 使用注意

- 模板参数个数与顺序必须与审核通过的模板一致；不要依赖对象键顺序，请显式配置 `param_keys`。
- 腾讯云对单号码与签名有默认频控，触发频控时返回可重试错误，由引擎按策略退避。
- 短信发送按条计费，重发前请确认业务可接受重复触达风险。
