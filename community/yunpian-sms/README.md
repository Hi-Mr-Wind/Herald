# yunpian-sms 社区插件

云片短信模板单发接口（`/v2/sms/tpl_single_send.json`），`runtime: script-js`。协议参照
[sms4j](https://gitee.com/dromara/sms4j) 3.3.6 的 `yunpian` 实现。

- 模式：`outbound`；能力：`text`
- 权限：`http`；出站域名白名单 `sms.yunpian.com`（不需要 `crypto`）
- 超时：10000 ms

## 配置字段

| 字段 | 必填 | 说明 |
|---|---|---|
| `api_key` | 是 | 云片 APIKEY，`x-secret` |
| `template_id` | 是 | 已审核的模板 ID（`tpl_id`）；可被 `payload.template_id` 覆盖 |
| `template_name` | 否 | 单变量模板参数名，默认 `code` |
| `param_keys` | 否 | 逗号分隔的模板变量顺序，例如 `code,expire` |
| `callback_url` | 否 | 状态报告回调地址 |
| `endpoint` | 否 | 接口地址，默认 `https://sms.yunpian.com/v2/sms/tpl_single_send.json`；改域名需同步改 `hosts` |

## 消息与模板变量

云片模板变量会组装成 `tpl_value=#key#=value&#...` 的表单字段。变量按以下顺序解析：

1. `payload.template_params`：对象直接作为变量；数组需配置 `param_keys`（单元素数组自动填入 `template_name`）。
2. `msg.variables`：对象整体作为变量；配置了 `param_keys` 时按该顺序取键。
3. 二者都没有：`{ "<template_name 或 code>": payload.content || payload.title || "通知" }`。

`payload.template_id` 可覆盖渠道模板。接收方取 `msg.target`；一次投递一个手机号。

## 响应与重试

- 成功：HTTP 2xx 且 `code == 0`；`external_id` 取 `sid`。
- 可重试：HTTP 429/5xx，以及网络错误/超时（返回 `retryable=true`，由引擎决定重试）。
- 其余业务错误（APIKEY、余额、模板、签名、频率等）不可重试；错误信息为 `code` + `msg`，摘要最多 300 字符。
- 注意：`apikey` 按云片接口要求置于表单 body，渠道试发报告只截断展示且仅管理面可见。

## 使用注意

- 云片模板变量名要使用 `#code#` 形式，插件会按 `#key#=value` 组装 `tpl_value`。
- 云片有单号码频控与签名限流；触发时请按引擎重试策略处理。
- 短信发送按条计费，重发前请确认业务可接受重复触达风险。
