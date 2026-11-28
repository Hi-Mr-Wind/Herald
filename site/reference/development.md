---
title: 参与开发
description: 本地构建、测试矩阵、代码地图、约定与提 PR 的注意事项。
---

# 参与开发

> 这一页给要改 Herald 代码的人：怎么把环境搭起来、测试怎么跑、代码在哪、有哪些不能破的约定。

## 环境要求

| 组件 | 版本 | 用途 |
|---|---|---|
| Go | 1.27+ | 编译与测试 |
| PostgreSQL | 9.5+ | 主存储 / 契约测试 |
| MySQL | ≥ 8.0 | 兼容性契约测试 |
| Node.js | 20+ | 构建 Web 控制台（只改文档站也需要） |

## 本地启动

```bash
# 1) 数据库
createdb herald

# 2) 配置并启动（表结构启动时自动迁移）
cp config.example.toml config.toml
# 编辑 [db] 两行

go run ./cmd/herald
```

启动日志会列出已加载的插件（`plugins.dir`，默认 `./plugins`）。

## 构建

```bash
# 后端
go build -o herald ./cmd/herald
go build -o herald-mcp ./cmd/herald-mcp
go build -o plugesign ./cmd/plugesign

# 前端（改了 web/ 才需要，产物会被 go:embed 进二进制）
cd web && npm install && npm run build
```

::: tip 前端改动必须重新构建
Web 控制台的产物是编译期嵌入的。只 `go run` 而不重新 `npm run build`，看到的是旧界面。
:::

## 测试

```bash
# 单元 + 端到端（内存存储 + 官方 webhook 插件）
go test ./...

# 双库契约测试：按环境变量门控，不设则跳过
HERALD_TEST_PG_DSN='postgres://…' go test ./internal/store/...
HERALD_TEST_MYSQL_DSN='user:pass@tcp(127.0.0.1:3306)/herald' go test ./internal/store/...
```

::: danger 集成测试会清空所连库
测试会 `cleanupTables`（含 users/routes/channels）。内置护栏要求 DSN 的库名包含 `test`，否则直接拒绝执行。演示/生产库请用独立库名，绝不复用测试库。
:::

## 代码地图

| 目录 | 职责 |
|---|---|
| `internal/core` | 领域类型：Message / Target / Provider / PipelineSpec、状态机、ID |
| `internal/store` | 存储契约（接口 + 记录结构） |
| `internal/store/sqlstore` | PG / MySQL 实现与迁移（方言差异全部收敛在这里） |
| `internal/store/memstore` | 内存实现（测试双件） |
| `internal/engine` | 入队展开、策略运行时、worker 池、重试 / 死信、回调 |
| `internal/flow` | 工作流 DSL：校验、执行器、表达式、脚本沙箱、触发器 |
| `internal/state` | 旁路状态：去重、限流（令牌桶）、熔断、渠道准入闸 |
| `internal/obs` | Prometheus 指标、OTel 链路封装 |
| `internal/plugin` | 插件加载器、declarative 执行器、script-js 运行时、Registry |
| `plugins/*` | 官方协议插件（与社区插件同格式） |
| `internal/api` | HTTP 接入层（薄适配） |
| `internal/mcp` | MCP Server（管理面工具集） |
| `cmd/herald` | 组装与生命周期 |

## 不能破的约定

1. **不用 `RETURNING`**，SQL 一律 `?` 占位（PG 由 sqlstore 转 `$n`）；
2. **不用 Go `plugin` 包**，插件走 `.heraldplugin` + 进程内运行时；
3. **时间入库统一 Unix 毫秒、出 JSON 用 RFC3339**；布尔入库 0/1；
4. **策略与重试语义只写在 `internal/engine`**，插件只做协议适配（ADR-0001）；
5. **新决策落 `docs/adr/`，契约改动同步更新 `docs/specs/`**；
6. **工作流语义以 `docs/specs/pipeline-dsl.md` 为准**，改执行器前先改规范。

## 提交前自检

```bash
gofmt -l .            # 应该没有输出
go vet ./...
go test ./...
cd web && npm run typecheck
cd site && npm run build   # 改了文档站才需要
```

## 文档站

文档在 `site/`，VitePress 构建：

```bash
cd site
npm install
npm run dev      # 本地预览（热更新）
npm run build    # 产物在 .vitepress/dist
```

写作规范见 `site/AUTHORING.md`，其中包含事实基线与节点页模板——**新增或修改节点文档前请先读它**。

## 相关

- 系统设计：[总体架构](/architecture/overview)
- 插件契约：[开发自己的插件](/plugins/development)
- 契约原文：仓库 `docs/specs/`、`docs/adr/`
