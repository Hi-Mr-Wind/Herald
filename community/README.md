# 社区插件

本仓库同时是 Herald 的**社区插件发布地**。这里放由社区提交、与官方插件同规格的渠道插件；
安装、升级、权限模型、签名机制与 `plugins/` 下的官方插件完全一致。

## 已收录插件 · 短信

首批短信厂商插件参照 [sms4j](https://gitee.com/dromara/sms4j) 3.3.6 的协议实现移植为
Herald 的独立社区插件。每个厂商一个目录、一个 `plugin-id`，可单独安装、启用、禁用和升级。
短信正文由各厂商**已审核的模板**决定；插件负责鉴权签名、模板参数组装、响应判定与可重试分类。

| 插件 id | 名称 | 协议 / 鉴权 | 主要配置 |
|---|---|---|---|
| `aliyun-sms` | 阿里云短信 | `SendSms` RPC，HMAC-SHA1 | AccessKey ID/Secret、签名名称、模板 Code |
| `tencent-sms` | 腾讯云短信 | `SendSms`（2021-01-11），TC3-HMAC-SHA256 | SecretId/SecretKey、SDK AppID、签名、模板 ID |
| `huawei-sms` | 华为云短信 | `/sms/batchSendSms/v1`，X-WSSE（SHA-256） | APP Key/Secret、签名通道号、模板 ID、APP 接入地址 |
| `qiniu-sms` | 七牛云短信 | `POST /v1/message`，Qiniu HMAC-SHA1 | AccessKey/SecretKey、签名 ID、模板 ID |
| `yunpian-sms` | 云片短信 | `/v2/sms/tpl_single_send.json`，API Key | API Key、模板 ID |
| `netease-sms` | 网易云信短信 | `/sms/sendtemplate.action`，SHA-1 CheckSum | AppKey/AppSecret、模板 ID |

统一输入约定（各插件 README 有完整示例）：

- 接收方取 `msg.target`；也可以只配渠道 `default_target`，一次投递一个手机号。
- `payload.template_id` 可覆盖渠道配置的 `template_id`。
- 模板变量优先取 `payload.template_params`，其次取 `msg.variables`；都没有时把
  `payload.content || payload.title || "通知"` 填入 `template_name`（默认 `code`）变量。
  - 阿里云、七牛、云片使用命名变量；数组形式的 `template_params` 需配 `param_keys`。
  - 腾讯云、华为云、网易云信使用有序参数数组；对象形式或 `msg.variables` 多变量时需配
    `param_keys`（逗号分隔）指定取值顺序。

> 七牛插件按当前官方 Go SDK 对齐为 `POST /v1/message` 并携带 `signature_id`，
> 以修复 sms4j 3.3.6 旧实现缺少签名 ID 且路径与官方 SDK 不一致的问题。

安装方式：管理台「插件 → 市场」填本仓库地址即可识别 `community/` 下插件；
也可以把某个 `community/<id>/` 复制到运行目录的 `plugins/` 下重启加载。

## 目录约定

```
community/
└── <plugin-id>/
    ├── plugin.yaml          # 必填：id / name / version / description / runtime / entry / mode / capabilities
    ├── config.schema.json   # 推荐：渠道配置表单与校验
    ├── README.md            # 必填：用途、配置项、最小示例、限制
    └── send.js              # 或 declarative.yaml / hosted.yaml，取决于 runtime
```

- `<plugin-id>` 用小写短横线，且必须与 `plugin.yaml` 里的 `id` 一致，全仓库唯一。
- 一个目录只放一个插件；不要把多个插件塞进同一目录。
- 不要提交密钥、令牌、真实 endpoint 或任何个人数据。

## 三种实现方式

| runtime | 适用场景 | 入口文件 |
|---|---|---|
| `declarative` | 标准 HTTP 接口：URL/方法/请求体模板 | `declarative.yaml` |
| `script-js` | 需要签名、加密、拼装复杂请求体 | `send.js`（goja 沙箱） |
| `hosted` | 平台自己当服务端（SSE / WebSocket 长连接） | `hosted.yaml` |

格式细节见 [docs/plugin-development.md](../docs/plugin-development.md) 与
[docs/specs/plugin-spec.md](../docs/specs/plugin-spec.md)。

## 提交方式

1. Fork 本仓库，新增 `community/<plugin-id>/` 目录。
2. 本地跑通：把目录软链或复制到 `plugins/` 下，`go run ./cmd/herald`，在管理台新建渠道并试发。
3. 确认 `plugin.yaml` 的 `permissions` 最小化（只申请真正用到的 `http` / `hosts` / `crypto`）。
4. 提交 PR，标题形如 `feat(plugin): add Bark provider`，正文附一条成功试发的脱敏截图或日志。

## 发布方式

维护者在打 tag 时由 `scripts/release` 自动完成：

- 扫描 `plugins/` 与 `community/` 下所有 `plugin.yaml`，逐个打包为签名 `.heraldplugin`；
- 生成 `plugins.json` 索引（含 SHA-256），随 Release 一起上传到 GitHub 与 Gitee；
- 用户也可以把本仓库地址填进「插件 → 市场」，一次识别仓库里的全部插件（含社区插件）。

因此**合并进 master 即视为可发布**：请确保版本号遵循语义化版本，破坏性变更要升 minor。

## 审核关注点

- 只做通知投递所需的最小行为，不在 `send.js` 里做与投递无关的副作用。
- 不绕过 `hosts` 白名单，不把用户 token 写进日志。
- 错误信息里不回显完整配置（尤其是密钥类字段）。
- 依赖外部服务时，在 README 里写清限流、配额与失败表现。
