# 社区插件

本仓库同时是 Herald 的**社区插件发布地**。这里放由社区提交、与官方插件同规格的渠道插件；
安装、升级、权限模型、签名机制与 `plugins/` 下的官方插件完全一致。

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
