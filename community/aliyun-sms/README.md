# aliyun-sms 社区插件

阿里云短信服务（`SendSms`），`runtime: script-js`。协议参照
[sms4j](https://gitee.com/dromara/sms4j) 3.3.6 的 `aliyun` 实现，并按阿里云 RPC 签名规范实现：
HMAC-SHA1 + Base64、RFC3986 编码、参数名字典序。

- 模式：`outbound`；能力：`text`
- 权限：`http`、`crypto`（HMAC-SHA1）；出站域名白名单 `dysmsapi.aliyuncs.com`
- 超时：10000 ms

## 配置字段

| 字段 | 必填 | 说明 |
|---|---|---|
| `access_key_id` | 是 | RAM 用户的 AccessKey ID（建议只授权短信发送） |
| `access_key_secret` | 是 | AccessKey Secret，`x-secret` |
| `sign_name` | 是 | 已审核的短信签名名称（SignName） |
| `template_id` | 是 | 已审核的模板 Code；可被 `payload.template_id` 覆盖 |
| `template_name` | 否 | 单变量模板参数名，默认 `code` |
| `param_keys` | 否 | 逗号分隔的模板变量顺序，例如 `code,expire` |
| `region_id` | 否 | RegionId，默认 `cn-hangzhou` |
| `endpoint` | 否 | 接口地址，默认 `https://dysmsapi.aliyuncs.com/`；改域名需同步改 `hosts` |

## 消息与模板变量

短信内容由**已审核的模板**决定，插件不会把任意正文直接发给阿里云。变量按以下顺序解析：

1. `payload.template_params`：对象直接作为模板变量；数组需配置 `param_keys`（单元素数组会自动填入 `template_name`）。
2. `msg.variables`：对象整体作为模板变量；配置了 `param_keys` 时按该顺序取键。
3. 二者都没有：`{ "<template_name 或 code>": payload.content || payload.title || "通知" }`。

`payload.template_id` 可覆盖渠道配置的模板。

示例：模板 `您的验证码为 ${code}，${expire} 分钟内有效。`

```json
{
  "payload": {
    "content": "验证码通知",
    "template_params": { "code": "123456", "expire": "5" }
  },
  "variables": { "trace_id": "t-1" }
}
```

接收方取 `msg.target`；未显式带 target 时可在渠道层配置 `default_target`。一次投递一个手机号。

## 响应与重试

- 成功：HTTP 2xx 且 `Code == "OK"`；`external_id` 取 `BizId`。
- 可重试：HTTP 429/5xx，以及 `isv.BUSINESS_LIMIT_CONTROL`、`isv.SYSTEM_ERROR`、`Throttling`、`ServiceUnavailable`。
- 其他业务错误（签名/模板/余额/号码非法等）不可重试；错误摘要最多 300 字符，不包含 AccessKey Secret。
- 网络错误/超时会转换为 `retryable=true` 的失败，重试次数与退避由 Herald 引擎统一决定。

## 使用注意

- 短信模板与签名须先在阿里云控制台审核通过；模板变量名、数量必须与模板一致。
- 阿里云默认有发送频率限制；触发 `isv.BUSINESS_LIMIT_CONTROL` 时引擎会按重试策略退避重发。
- 阿里云短信通常按条计费，失败重发前请确认业务可接受重复触达风险。
