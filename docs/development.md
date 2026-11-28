# 开发指南

> **本文读者**：要在本机构建、运行、测试 Herald 的开发者；
> 读完能把服务跑起来、跑通测试（含双库契约测试）并找到各模块代码位置。
> 配置键表见 [configuration.md](configuration.md)；API 见 [api.md](api.md)。

## 环境要求

- Go 1.27+
- PostgreSQL >= 9.5 或 MySQL >= 8.0（后者要求 8.0：并发取活依赖 `SKIP LOCKED`）
- 可选：Redis（多实例部署时才需要）

## 快速启动

```bash
# 1) 准备数据库（以 PG 为例）
createdb herald

# 2) 配置并启动（表结构启动时自动迁移）
HERALD_DB_DRIVER=postgres \
HERALD_DB_DSN='postgres://postgres:@127.0.0.1:5432/herald?sslmode=disable' \
go run ./cmd/herald
```

启动日志会列出已加载的插件（`HERALD_PLUGINS_DIR`，默认 `./plugins`）。

## 环境变量

> 配置文件（TOML/YAML/JSON）、优先级与日志落盘滚动：见 [configuration.md](configuration.md)。

| 变量 | 默认 | 说明 |
|---|---|---|
| `HERALD_ADDR` | `:8080` | HTTP 监听地址 |
| `HERALD_DB_DRIVER` | — | `postgres` 或 `mysql`（必填） |
| `HERALD_DB_DSN` | — | 数据库连接串（必填） |
| `HERALD_PLUGINS_DIR` | `./plugins` | 插件目录 |
| `HERALD_WORKERS` | `4` | worker 并发数 |
| `HERALD_POLL_INTERVAL` | `200ms` | outbox 轮询间隔 |
| `HERALD_ATTEMPT_TIMEOUT` | `15s` | 单次投递尝试超时 |
| `HERALD_LEASE` | `60s` | 认领租约时长（必须 > 尝试超时） |
| `HERALD_MAX_ATTEMPTS` | `5` | 单渠道最大尝试次数 |
| `HERALD_BASE_BACKOFF` | `2s` | 首次重试退避 |
| `HERALD_MAX_BACKOFF` | `5m` | 退避上限 |
| `HERALD_API_KEY` | 空 | 非空则启用 Bearer 鉴权 |

## 发一条通知（冒烟）

```bash
BASE=http://127.0.0.1:8080

# 登录拿会话 token（种子管理员 admin/123456；服务启动即建用户 → 全部管理 API 需鉴权）
TOKEN=$(curl -sS -X POST "$BASE/v1/auth/login" -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
AUTH="Authorization: Bearer $TOKEN"

# 建渠道（webhook 是官方声明式插件）
curl -X POST "$BASE/v1/admin/channels" -H "$AUTH" -d '{
  "id": "ch-demo", "provider_id": "webhook", "name": "演示渠道",
  "config": {"endpoint": "https://example.com/hook", "method": "POST"}
}'

# 建路由并绑定渠道
curl -X POST "$BASE/v1/admin/routes" -H "$AUTH" -d '{
  "id": "r-demo", "name": "演示路由", "channel_ids": ["ch-demo"]
}'

# 发通知（幂等键防重复）
curl -X POST "$BASE/v1/notify" -H "$AUTH" -d '{
  "route_id": "r-demo",
  "idempotency_key": "demo-1",
  "payload": {"title": "hello Herald"}
}'

# 查询投递状态（含每次尝试与错误）
curl -H "$AUTH" "$BASE/v1/messages/<message_id>"

# 死信重放
curl -X POST -H "$AUTH" "$BASE/v1/messages/<message_id>/replay"
```

## 测试

```bash
go test ./...                        # 单元 + 端到端（内存存储 + 官方 webhook 插件）

# 双库契约测试（ADR-0003）：按环境变量门控，不设则跳过
HERALD_TEST_PG_DSN='postgres://…'    go test ./internal/store/...
HERALD_TEST_MYSQL_DSN='user:pass@tcp(127.0.0.1:3306)/herald' go test ./internal/store/...
```

CI（`.github/workflows/ci.yml`）在真实 PG 16 / MySQL 8.0 服务容器上跑双库契约测试。

> **注意：集成测试会清空所连库的全部表数据**（cleanupTables，含 users/routes/channels）。
> 必须指向**名字含 "test" 的专用测试库**（如 `herald_test`）——测试内置护栏，
> DSN 库名不含 `test` 会直接拒绝执行。**演示/生产库用独立库名**（本机演示用
> `herald_demo`），绝不与测试库混用。

## 代码地图

| 目录 | 职责 |
|---|---|
| `internal/core` | 领域类型：Message/Target/Provider/PipelineSpec、状态机、ID |
| `internal/store` | 存储契约（接口 + 记录结构） |
| `internal/store/sqlstore` | PG/MySQL 实现 + 迁移（方言差异收敛于此） |
| `internal/store/memstore` | 内存实现（测试双件） |
| `internal/engine` | 入队展开、策略运行时（failover/quorum/去重/免打扰）、worker 池、重试/死信 |
| `internal/state` | 旁路状态：去重、限流（令牌桶）、熔断、渠道准入闸 |
| `internal/obs` | 可观测：Prometheus 指标、OTel 链路封装 |
| `internal/plugin` | 插件加载器、声明式执行器、script-js 运行时、Registry/Manager |
| `plugins/*` | 官方协议插件（与社区插件同格式，ADR-0004） |
| `internal/api` | HTTP 接入层（薄适配） |
| `cmd/herald` | 组装与生命周期 |

## 插件开发

见 [specs/plugin-spec.md](specs/plugin-spec.md)。本地调试闭环：

1. 在 `plugins/` 下建目录，写 `plugin.yaml` + `declarative.yaml`（或 `send.js`）+ `config.schema.json`；
2. `go run ./cmd/herald` 启动即加载（安装/升级/禁用热生效）；
3. 用管理面建渠道路由，`POST /v1/notify` 试发，`GET /v1/messages/{id}` 看请求结果。

## 约定

- 时间一律 Unix 毫秒入库、RFC3339 出 JSON；布尔 0/1 入库；
- SQL 一律 `?` 占位符，PG 由 sqlstore 转 `$n`；禁止 `RETURNING`（ADR-0003）；
- 策略/重试语义只写在 `internal/engine`，插件只做协议适配（ADR-0001）；
- 新决策落 `docs/adr/`，改动契约同步更新 `docs/specs/`。

## 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [configuration.md](configuration.md) | 配置文件、优先级、完整键表、日志滚动 |
| [api.md](api.md) | HTTP API 全参考 |
| [specs/plugin-spec.md](specs/plugin-spec.md) | 插件包规范 |
| [specs/pipeline-dsl.md](specs/pipeline-dsl.md) | 工作流 DSL（`internal/flow`） |
| [architecture.md](architecture.md) | 总体架构与代码分层 |
| [security.md](security.md) | 安全说明 |
