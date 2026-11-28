# 配置与日志

> **本文读者**：部署与运维 Herald 的人；
> 读完能写出正确的配置文件（TOML/YAML/JSON），掌握键表、优先级与日志滚动策略。

Herald 的运行配置来自**配置文件（TOML / YAML / JSON）**，环境变量保留做容器场景兜底，
日志可落盘并按日期滚动。本文是完整键表与语义说明；可直接复制起步的样例见仓库根目录
[config.example.toml](../config.example.toml) 与 [config.example.yaml](../config.example.yaml)。

## 配置文件

### 发现顺序

1. `--config <path>` 命令行参数（最高）；
2. `HERALD_CONFIG` 环境变量；
3. 自动发现工作目录下的 `./config.toml`、`./config.yaml`、`./config.yml`、`./config.json`
   ——按此顺序取**第一个存在者**。

前两者是**显式指定**：文件不存在、格式不支持或解析失败都会**启动失败并明确报错**。
自动发现找不到则允许启动，打一行提示后回退环境变量/缺省值。
自动发现到的文件若解析失败同样启动失败（存在即必须合法）。

### 格式

按扩展名分发：`.toml` / `.yaml` / `.yml` / `.json`（由
[spf13/viper](https://github.com/spf13/viper) 解析）。键名支持两种写法，等价且大小写不敏感：

```toml
[server]            # 嵌套表
addr = ":8080"
```

```yaml
server.addr: ":8080"   # 扁平点号
```

配置文件里**拼错/多余的键会直接报错**（防静默失效）；键名见下表。

### 优先级

**配置文件 > 环境变量 > 缺省值**。

- 文件里出现的键（含显式空值，如 `auth.master_key = ""`）覆盖同名 `HERALD_*` 环境变量；
- 文件里没写的键回退环境变量，再回退缺省值；
- 环境变量设为空串视为未设置（兼容旧行为）；
- 文件里的值解析失败（如 `poll_interval = "abc"`）→ 启动失败；环境变量值非法 → 同样报错
  （不再静默回退缺省值）。

> 环境变量是为容器/编译期注入保留的兜底通道（Kubernetes ConfigMap/Secret、docker run -e）；
> 单机部署请用配置文件——密钥（`auth.master_key`）尤其不要放命令行历史可见的变量里。

### 键表

| 配置文件键 | 环境变量（旧名兼容） | 缺省值 | 说明 |
|---|---|---|---|
| `server.addr` | `HERALD_ADDR` | `:8080` | HTTP 监听地址 |
| `db.driver` | `HERALD_DB_DRIVER` | —（必填） | `postgres` 或 `mysql` |
| `db.dsn` | `HERALD_DB_DSN` | —（必填） | 数据库连接串 |
| `plugins.dir` | `HERALD_PLUGINS_DIR` | `./plugins` | 插件目录 |
| `market.sources` | `HERALD_MARKET_SOURCES` | 内置官方源 | 预置的插件市场源（数组；env 用逗号分隔），首次启动写入 |
| `market.require_signature` | `HERALD_MARKET_REQUIRE_SIGNATURE` | `false` | 市场来源安装是否强制有效签名 |
| `queue.workers` | `HERALD_WORKERS` | `4` | worker 并发数（≥ 1） |
| `queue.poll_interval` | `HERALD_POLL_INTERVAL` | `200ms` | outbox 轮询间隔（Go 时长） |
| `queue.attempt_timeout` | `HERALD_ATTEMPT_TIMEOUT` | `15s` | 单次投递尝试超时（Go 时长） |
| `queue.lease` | `HERALD_LEASE` | `60s` | 认领租约（必须 > attempt_timeout） |
| `queue.max_attempts` | `HERALD_MAX_ATTEMPTS` | `5` | 单渠道最大尝试次数 |
| `queue.base_backoff` | `HERALD_BASE_BACKOFF` | `2s` | 首次重试退避（Go 时长） |
| `queue.max_backoff` | `HERALD_MAX_BACKOFF` | `5m` | 退避上限（Go 时长） |
| `auth.master_key` | `HERALD_API_KEY` | 空 | Bearer 主密钥；空 = 不鉴权 |
| `log.level` | `HERALD_LOG_LEVEL` | `info` | `debug` / `info` / `warn` / `error` |
| `log.file` | `HERALD_LOG_FILE` | 空 | 日志文件基路径；空 = 只打控制台 |
| `log.max_days` | `HERALD_LOG_MAX_DAYS` | `30` | 旧日志保留天数（含今天），0 = 永久 |
| `redis.addr` | `HERALD_REDIS_ADDR` | 空 | Redis 地址；**空 = 不启用**（单实例内存行为） |
| `redis.password` | `HERALD_REDIS_PASSWORD` | 空 | Redis 密码 |
| `redis.db` | `HERALD_REDIS_DB` | `0` | Redis DB 序号（>= 0） |

时长值用 Go 时长格式：`200ms`、`2s`、`1m30s`、`5m`、`1h`。

### 插件市场源

`market.sources` 是**首次启动**写入「更新源」列表的仓库地址数组；只写一份，之后
管理台上的增删改就是唯一事实来源（重启不会把默认源加回来）。

- 不配置（或删掉该键）= 内置官方源：`https://github.com/Hi-Mr-Wind/Herald` 与
  `https://gitee.com/MR-wind/herald`；
- 配置空数组 = 不预置任何源；
- 支持 GitHub、Gitee 与自建 Git（Gitea / GitLab / Gogs）：自建源按
  `/archive/<branch>.zip`、`/archive/refs/heads/<branch>.zip`、`/-/archive/<branch>/<repo>-<branch>.zip`
  依次尝试，可用 `http://` 与非标准端口。

```toml
[market]
sources = ["https://git.example.com/acme/herald-plugins"]
```

```bash
HERALD_MARKET_SOURCES="https://git.example.com/acme/herald-plugins,https://gitee.com/MR-wind/herald"
```

签名策略：市场安装是**从仓库源码现场重打包**，源码树里没有 `SIGNATURE`，所以默认只拦截
「带签名但校验失败」的包（哈希不符、不受信公钥），缺签名放行并在审计里标记为
`未签名·市场来源`。需要供应链强校验时设 `market.require_signature = true`（或
`HERALD_MARKET_REQUIRE_SIGNATURE=true`），此时市场来源也必须带有效签名；上传
`.heraldplugin` 的路径始终严格校验，不受该开关影响。

`log.level` 与管理面「全局设置」页的关系：它是**启动基线**；存储里显式保存过
`log_level` 的话启动以保存值为准。设置页热调节（PUT /v1/admin/settings）随时生效，
优先级最高——控制台与落盘文件的级别始终一致（同一 handler）。

## Redis（可选）

`redis.addr` **非空时启用**；缺省全空 = 不启用，此时限流/熔断走单实例内存
实现，全部业务语义与不配置 Redis 时完全一致（单实例部署无需关心本章）。

启用后用于两件事：

1. **限流/熔断共享态**（多实例）：令牌桶与熔断状态机存 Redis，所有实例
   看到同一份计数与状态；
2. **hosted 会话广播**（多实例）：SSE/WS 会话的信封经 Redis pub/sub 在
   实例间转发，客户端连任一实例都能收到广播。

```toml
[redis]
addr = "127.0.0.1:6379"   # 空 = 不启用
password = ""
db = 0
```

### 共享态键空间

| 键 | 内容 | 语义 |
|---|---|---|
| `herald:ratelimit:<channel>` | `{tokens, ts}` | 令牌桶：Lua 原子补充+扣减（惰性补充 `elapsed*rate`，封顶 burst） |
| `herald:breaker:<channel>` | `{state, fails, opened, trial, last}` | 熔断状态机（closed/open/half-open），Lua 原子迁移 |
| `herald:hosted:<channel>` | pub/sub 频道 | hosted 广播转发（消息带 origin 实例 id） |

限流速率、熔断阈值/冷却等**参数仍来自渠道配置与全局设置**（各实例一致），
Redis 只承载计数与状态；语义与内存实现逐条对应（含 `BlockedNow` 惰性冷却
推进：认领排除自行恢复，不产生半开死锁）。

### 熔断状态机（与内存实现同语义）

- 连续失败达阈值 → **open**（拒绝，等冷却）；
- 冷却到期（`Allow` 或 `BlockedNow` 触碰时惰性推进）→ **half-open**；
- half-open 只放行**一次试探**：试探成功 → closed（清零），失败 → 重新 open。

### 降级行为（可用性优先于强一致）

**Redis 不可用时自动回退内存实现并输出告警**（限频，不刷屏），业务不中断：

- 降级期内存副本承接限流扣减与熔断计数（状态在本地连续）；
- 连接恢复后自动回到 Redis 共享态；
- 启动时连不上 Redis 只告警不阻断（同上降级运行）。

因此 Redis 短暂不可用期间，多实例间计数短暂不共享（各实例按本地内存口径
限流/熔断）——这是**有意的取舍**：可用性优先于强一致。Redis 长期不可用
不会导致通知投递停摆。

### hosted 广播回环规则

- 本实例 `Broadcast`：照常写本地会话 + `Publish` 到 `herald:hosted:<channel>`；
- 收到远端消息：**只写本地会话，不再转发**；
- 消息携带 **origin 实例 id**，订阅侧把本实例发布的回环消息直接丢弃
  （防止自己收到自己两份）。

未配置 Redis 时 `Broadcaster` 为 nil，Broadcast 行为与单实例完全一致。

## 日志落盘与日期滚动

`log.file` 非空时，日志同时写控制台与文件：

- **文件名带本地日期**：`log.file = "logs/herald.log"` → `logs/herald-2026-11-26.log`；
- **跨午夜自动切新文件**（写入时检测日期变化）；
- **保留 `log.max_days` 天**（含今天）：过期文件在启动与每次滚动时删除（尽力而为，
  删除失败不影响写日志）；`0` = 永久保留；
- 只清理严格匹配 `基名-YYYY-MM-DD.扩展名` 形态的本组文件，其它文件不动；
- 写入逐行直写（slog text 格式不变，崩溃不丢日志）；单实例工具，不做多进程文件锁；
- `log.file` 为空（缺省）= 只打控制台，行为与从前一致。

日志目录不存在会自动创建；打不开日志文件（权限/磁盘等）会启动失败并明确报错。

## 常见组合

```bash
# 全部走配置文件
go run ./cmd/herald --config /etc/herald/config.yaml

# 文件 + 环境变量覆盖密钥（文件没写的键才看 env）
HERALD_API_KEY=xxx go run ./cmd/herald

# 容器：纯环境变量（不放配置文件）
docker run -e HERALD_DB_DRIVER=postgres -e HERALD_DB_DSN=... Herald
```

## 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [development.md](development.md) | 启动、环境变量表与测试 |
| [api.md](api.md) | 管理面「全局设置」的运行期键（与本文启动配置互补） |
| [integration.md](integration.md) | 对接方接入（鉴权主密钥的使用方） |
| [security.md](security.md) | 安全说明（密钥管理） |
