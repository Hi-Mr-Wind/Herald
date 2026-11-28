# 发布流程

发布由 [`scripts/release`](../scripts/release) 一个命令完成：构建前端 → 交叉编译 →
组装发布包 → 打包并签名插件 → 生成校验和 → 上传到 GitHub 与 Gitee 的 Release。

## 前置条件

- Go 1.27+、Node.js 22+
- 官方插件签名私钥 `keys/official.dev.key`（不入库；缺失时跳过插件包）
- 发布凭据（仅 `-publish` 需要）
  - `GITHUB_TOKEN` 或 `GH_TOKEN`：GitHub PAT，`repo` 权限
  - `GITEE_TOKEN` 或 `GITEE_ACCESS_TOKEN`：Gitee 私人令牌，`projects` 权限

缺少某个平台的令牌时，该平台会被**跳过并提示**，另一个平台照常发布。

## 一条命令

```bash
# 1) 打 tag 并推到两个远程（Gitee 的 Release 需要 tag 已存在）
git tag v1.0.0
git push origin v1.0.0
git push gitee  v1.0.0

# 2) 构建并发布
export GITHUB_TOKEN=... GITEE_TOKEN=...
go run ./scripts/release -version v1.0.0 -publish -docs
```

Windows：

```powershell
$env:GITHUB_TOKEN="..."; $env:GITEE_TOKEN="..."
.\scripts\release.ps1 -version v1.0.0 -publish -docs
```

## 常用参数

| 参数 | 作用 |
|---|---|
| `-version v1.0.0` | 版本号；缺省取 `git describe --tags --always` |
| `-targets all` | 平台矩阵；也可 `linux/amd64,darwin/arm64` |
| `-publish` | 上传 Release 并附带全部附件 |
| `-dry-run` | 只打印计划，不构建不上传 |
| `-skip-web` | 复用已提交的前端产物（`internal/api/web`） |
| `-no-plugins` | 只发二进制，不打包插件 |
| `-docs` | 额外构建文档站并作为独立附件发布 |
| `-out dist` | 产物目录 |

## 产物

```
dist/v1.0.0/
├── herald_v1.0.0_windows_amd64.zip      # herald.exe + herald-mcp.exe + plugesign.exe
├── herald_v1.0.0_windows_arm64.zip
├── herald_v1.0.0_linux_amd64.tar.gz     # 另含 README / LICENSE / config 示例 / docs / plugins
├── herald_v1.0.0_linux_arm64.tar.gz
├── herald_v1.0.0_linux_armv7.tar.gz
├── herald_v1.0.0_darwin_amd64.tar.gz
├── herald_v1.0.0_darwin_arm64.tar.gz
├── herald_v1.0.0_docs.zip                # -docs 时生成
├── plugins/*.heraldplugin                # 官方 + 社区插件签名包
├── plugins.json                          # 插件索引（含 SHA-256）
├── SHA256SUMS
└── RELEASE_NOTES.md                      # 自动生成的发布说明
```

## CI 自动发布

推 tag 触发 [`.github/workflows/release.yml`](../.github/workflows/release.yml)，
在 GitHub Actions 上跑同一条命令。需要配置仓库 Secrets：

| Secret | 用途 |
|---|---|
| `PLUGIN_SIGN_KEY` | 官方插件私钥内容（单行 hex）；不配则跳过插件包 |
| `GITEE_TOKEN` | 同时发布到 Gitee 镜像；不配则只发 GitHub |

## 版本号约定

- `vMAJOR.MINOR.PATCH`，遵循语义化版本；
- 带 `-rc1` / `-beta1` 等后缀的版本会自动标记为 prerelease；
- 破坏性变更（REST、DSL、插件格式）必须升 major，并在发布说明里单列迁移提示。
