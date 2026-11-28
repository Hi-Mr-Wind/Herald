---
title: 配置与日志
description: 配置文件发现顺序、完整键表、优先级、Redis 可选共享态与日志按日期滚动。
---

# 配置与日志

> Herald 的运行配置来自**配置文件（TOML / YAML / JSON）**，环境变量作为容器场景的兜底通道，日志可落盘并按日期滚动。

## 配置文件怎么被找到

按以下顺序：

1. `--config <path>` 命令行参数（最高优先级）；
2. `HERALD_CONFIG` 环境变量；
3. 自动发现工作目录下的 `config.toml` → `config.yaml` → `config.yml` → `config.json`，取第一个存在的。

前两者是**显式指定**：文件不存在、格式不支持、解析失败都会**启动失败并明确报错**。
自动发现找不到则允许启动（回退环境变量/缺省值），但一旦发现文件，解析失败同样启动失败。

## 格式与优先级

格式由扩展名决定（TOML / YAML / JSON）。键名支持嵌套表与扁平点号两种写法，大小写不敏感：

```toml
[server]
addr = ":8080"
```

```yaml
server.addr: ":8080"
```

**优先级：配置文件 > 环境变量 > 缺省值。**

- 文件里出现的键（包括显式空值，如 `auth.master_key = ""`）会覆盖同名 `HERALD_*` 环境变量；
- 文件里没写的键回退环境变量，再回退缺省值；
- 环境变量设为空串视为未设置；
- 值非法（如 `poll_interval = "abc"`）→ 启动失败，不再静默回退缺省值。

::: warning 拼错的键会报错
多余或拼错的键会直接导致启动失败，防止"配了但没生效"的静默故障。
:::

## 完整键表

| 配置文件键 | 环境变量 | 缺省值 | 说明 |
|---|---|---|---|
| `server.addr` | `HERALD_ADDR` | `:8080` | HTTP 监听地址 |
| `db.driver` | `HERALD_DB_DRIVER` | —（必填） | `postgres` 或 `mysql` |
| `db.dsn` | `HERALD_DB_DSN` | —（必填） | 数据库连接串 |
| `plugins.dir` | `HERALD_PLUGINS_DIR` | `./plugins` | 插件目录 |
| `queue.workers` | `HERALD_WORKERS` | `4` | worker 并发数（≥ 1） |
| `queue.poll_interval` | `HERALD_POLL_INTERVAL` | `200ms` | outbox 轮询间隔 |
| `queue.attempt_timeout` | `HERALD_ATTEMPT_TIMEOUT` | `15s` | 单次投递尝试超时 |
| `queue.lease` | `HERALD_LEASE` | `60s` | 认领租约（**必须大于** `attempt_timeout`） |
| `queue.max_attempts` | `HERALD_MAX_ATTEMPTS` | `5` | 单渠道最大尝试次数 |
| `queue.base_backoff` | `HERALD_BASE_BACKOFF` | `2s` | 首次重试退避 |
| `queue.max_backoff` | `HERALD_MAX_BACKOFF` | `5m` | 退避上限 |
| `auth.master_key` | `HERALD_API_KEY` | 空 | Bearer 主密钥；空 = 不启用该鉴权 |
| `log.level` | `HERALD_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `log.file` | `HERALD_LOG_FILE` | 空 | 日志基路径；空 = 只打控制台 |
| `log.max_days` | `HERALD_LOG_MAX_DAYS` | `30` | 旧日志保留天数（含今天），0 = 永久 |
| `redis.addr` | `HERALD_REDIS_ADDR` | 空 | Redis 地址；**空 = 不启用** |
| `redis.password` | `HERALD_REDIS_PASSWORD` | 空 | Redis 密码 |
| `redis.db` | `HERALD_REDIS_DB` | `0` | Redis DB 序号（≥ 0） |

时长一律 Go 时长格式：`200ms`、`2s`、`1m30s`、`5m`、`1h`。

### 队列参数的相互约束

```
lease > attempt_timeout          // 否则会被误判为"实例失联"而重复投递
max_backoff ≥ base_backoff       // 退避上限不能小于起点
```

调参思路：

| 目标 | 调整 |
|---|---|
| 提高吞吐 | 增大 `workers`；缩短 `poll_interval` |
| 对端慢 | 增大 `attempt_timeout`，同时增大 `lease` |
| 减少重试打扰 | 增大 `base_backoff` / `max_backoff`，或降低 `max_attempts` |
| 快速失败 | 降低 `max_attempts`，让消息尽早进死信 |

## 日志

`log.file` 非空时同时写控制台和文件：

- 文件名带本地日期：`logs/herald.log` → `logs/herald-2026-11-26.log`；
- **跨午夜自动切新文件**（写入时检测日期变化）；
- 保留 `log.max_days` 天（含今天），过期文件在启动与每次滚动时尽力删除；
- 只清理严格匹配 `基名-YYYY-MM-DD.扩展名` 的本组文件，不动其它文件；
- 逐行直写，崩溃不丢已写日志；
- 目录不存在会自动创建；打不开文件会启动失败并报错。

`log.level` 与"控制台 → 设置 → 全局设置"的关系：启动时以配置文件为基线；如果存储里显式保存过 `log_level`，以保存值为准；设置页热调节随时生效，且控制台与文件始终同一级别。

## Redis（可选）

`redis.addr` 非空时启用。它只做两件事：

1. **限流/熔断共享态**：令牌桶与熔断状态机存 Redis，多实例看到同一份计数；
2. **hosted 广播**（多实例）：SSE/WS 会话的信封经 Redis pub/sub 在实例间转发，客户端连任一实例都能收到。

键空间：

| 键 | 内容 |
|---|---|
| `herald:ratelimit:<channel>` | 令牌桶 `{tokens, ts}`，Lua 原子补充+扣减 |
| `herald:breaker:<channel>` | 熔断状态 `{state, fails, opened, trial, last}` |
| `herald:hosted:<channel>` | pub/sub 频道，消息带 origin 实例 id |

降级策略是**可用性优先**：Redis 连不上时自动回退内存实现并告警（限频），业务不中断；恢复后自动回到共享态。代价是降级期间多实例间计数短暂不共享。

## 三套常用配置

```toml
# 1) 单机 + 落盘日志
[server]
addr = ":8080"
[db]
driver = "postgres"
dsn = "postgres://herald:pass@127.0.0.1:5432/herald?sslmode=disable"
[log]
level = "info"
file = "logs/herald.log"
max_days = 30
```

```toml
# 2) 多实例：共享 PG + Redis
[redis]
addr = "redis:6379"
password = ""
db = 0
```

```bash
# 3) 容器：纯环境变量
HERALD_DB_DRIVER=postgres \
HERALD_DB_DSN='postgres://herald:pass@db:5432/herald?sslmode=disable' \
HERALD_ADDR=:8080 \
./herald
```

## 下一步

- 部署与反向代理：[安装与部署](/guide/installation)
- 多实例与存储：[存储与部署形态](/architecture/storage)
- 密钥怎么管：[安全模型](/architecture/security)
