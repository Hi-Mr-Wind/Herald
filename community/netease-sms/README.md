# netease-sms 社区插件

网易云信短信模板发送接口（`/sms/sendtemplate.action`），`runtime: script-js`。协议参照
[sms4j](https://gitee.com/dromara/sms4j) 3.3.6 的 `netease` 实现：
`CheckSum = SHA1(AppSecret + Nonce + CurTime)`，请求头携带 AppKey/Nonce/CurTime/CheckSum。

- 模式：`outbound`；能力：`text`
- 权限：`http`、`crypto`（SHA-1）；出站域名白名单 `api.netease.im`
- 超时：10000 ms

## 配置字段

| 字段 | 必填 | 说明 |
|---|---|---|
| `app_key` | 是 | 网易云信应用 AppKey |
| `app_secret` | 是 | 应用 AppSecret，`x-secret` |
| `template_id` | 是 | 已审核的模板 ID（templateid）；可被 `payload.template_id` 覆盖 |
| `need_up` | 否 | 是否需要短信上行，默认 `false` |
| `param_keys` | 否 | 逗号分隔的模板参数顺序，例如 `code,expire` |
| `endpoint` | 否 | 接口地址，默认 `https://api.netease.im/sms/sendtemplate.action`；改域名需同步改 `hosts` |

## 消息与模板变量

网易云信的 `params` 是 JSON 数组字符串，按模板变量顺序填充：

1. `payload.template_params` 是数组时直接使用；是对象时需配置 `param_keys`，按其顺序取值。
2. 否则取 `msg.variables`：只有一个变量时取该值；多个变量时需配置 `param_keys`。
3. 都没有时发送单元素数组 `[payload.content || payload.title || "通知"]`。

`payload.template_id` 可覆盖渠道模板。接收方取 `msg.target`；一次投递一个手机号。

## 响应与重试

- 成功：HTTP 2xx 且 `code == 200`；`external_id` 取字符串/数字类型的 `obj`。
- 可重试：HTTP 429/5xx，以及网络错误/超时（返回 `retryable=true`，由引擎决定重试）。
- 其余业务错误（鉴权、模板、号码、频率等）不可重试；错误信息为 `code` + `msg`，摘要最多 300 字符。

## 使用注意

- 模板变量个数与顺序必须与审核通过的模板一致；多变量请显式配置 `param_keys`。
- `NeedUp` 仅在云信后台开通短信上行后设为 `true`，否则保持 `false`。
- 短信发送按条计费，重发前请确认业务可接受重复触达风险。
