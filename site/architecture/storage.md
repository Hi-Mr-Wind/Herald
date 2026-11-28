---
title: 存储与部署形态
description: "表结构、Repository 接口与方言收敛、启动自动迁移、memory 与 Redis 的旁路状态、三种部署形态、保留策略与升级流程。"
---

# 存储与部署形态

> 一句话：可靠性只有一个前提——**消息和待投递行在同一个数据库事务里**。所以队列就是 DB（outbox），Redis 只是可选的共享旁路状态；单机能一条二进制跑起来，多实例只需再加一个 Redis。

## 为什么用数据库当队列

引入 Kafka / NATS / Redis Streams 做队列会立刻带来一个二选一：要么"业务写入"和"投递入队"跨两个系统（分布式事务，或者接受丢消息窗口），要么把业务也搬进消息系统。

Herald 选的是最笨但最硬的路：**message 与 outbox 行同事务落库**（[ADR-0003](/architecture/overview)）。代价是吞吐上限受数据库约束；收益是"入队成功"这件事永远与"消息在库里"等价，进程崩溃、断电、容器被 kill 都不影响。

## 数据表一览

15 张表，对应 9 个迁移版本（每版本两份方言 DDL）。空库首次启动会自动建齐。

| 表 | 迁移 | 存什么 | 关键约束 / 列 |
|---|---|---|---|
| `messages` | v1（v2/v6/v7 加列） | 消息聚合根 | `(app_id, idempotency_key)` 唯一索引；`policy` 策略快照；`callback_url` / `callback_events` |
| `outbox` | v1（v2 加 `seq`） | 一条消息 × 一个渠道的待投递任务 | `(status, next_attempt_at)` 索引供认领；`config_snapshot` / `plugin_version` / `lease_owner` / `lease_until` |
| `delivery_attempts` | v1 | 每次尝试的审计行 | `outbox_id` 索引；`ok` / `retryable` / `error` / `external_id` |
| `channels` | v1 | 渠道实例（凭证 + 默认目标） | `provider_id`；`config`（TEXT）；`version` 每次改 +1 |
| `routes` | v1（v3 加 `workflow`） | 路由：策略或工作流 DSL | `strategy`（v2 起 TEXT，容纳策略 JSON）；`channel_ids` |
| `runs` | v3 | 工作流运行（断点续跑的锚点） | `spec` / `input` / `status` / `wake_at` / 运行租约 |
| `node_runs` | v3 | 单节点执行记录 | 唯一索引 `(run_id, node_id, iteration)`，`loop` 的每次迭代各自一行 |
| `audit_events` | v4 | 审计留痕 | `actor` / `action` / `target_type` / `target_id` / `detail` |
| `users` | v5 | 管理台用户 | `username` 主键；`password_hash`（bcrypt）；`must_change_password` |
| `sessions` | v5 | 登录会话 | `token_hash` 主键（存 SHA-256，不存明文）；`expires_at` |
| `api_keys` | v5 | 程序化密钥 | `key_hash` 唯一；`key_prefix` 供界面识别；`revoked` |
| `settings` | v5 | 全局设置键值 | `key` 主键；熔断/限流/日志级别/保留策略/MCP 开关都在这里 |
| `plugin_sources` | v5 | 插件市场的 Git 源 | `url` / `host`（github\|gitee）/ `owner` / `repo` / `last_error` |
| `assets` | v9 | 附件元数据（内容寻址） | `sha256` 唯一 → 同内容重复上传返回原条目；文件本体在对象目录 |
| `schema_migrations` | 迁移台账 | 已应用的版本号 | `version` 主键 + `applied_at` |

三个贯穿全表的设计选择：**时间一律 Unix 毫秒 BIGINT**（避免时区与精度差异）、**布尔一律 0/1 INT**（MySQL 与 PG 语义一致）、**JSON 一律 TEXT**（方言解析函数差异太大）。

表之间的关系很浅，只有一组主从：

```mermaid
erDiagram
    messages ||--o{ outbox : "1 条消息 N 行"
    outbox ||--o{ delivery_attempts : "每次尝试一行"
    messages ||--o| runs : "仅工作流路由"
    runs ||--o{ node_runs : "节点级记录"
    channels ||--o{ outbox : "按渠道展开"
```

没有外键约束（跨表一致性靠事务与代码保证，避免 MySQL/PG 在级联行为上的细微差异），级联删除由仓储层显式做（`DeleteMessageCascade` / `DeleteRunCascade`）。

## Repository 接口与方言收敛

上层只认 `store.Store`（近 70 个方法）。方言差异全部憋在 `internal/store/sqlstore` 里：

| 差异点 | 收敛手段 |
|---|---|
| 自增主键 / 返回插入行 | **不用 `RETURNING`**（MySQL 没有）。ID 由调用方生成（`msg_` / `out_` / `att_` / `ast_` 前缀 + 随机），insert 后需要时回读 |
| 占位符 | SQL 模板统一写 `?`；postgres 执行前 `rebind` 成 `$1..$n`，同时把反引号标识符转成双引号 |
| 布尔与时间 | 0/1 INT、Unix 毫秒 BIGINT，读写两侧统一转换 |
| JSON | 存 TEXT；需要索引/过滤的字段一律拆成独立列，不在 SQL 里做 JSON 路径查询 |
| Upsert | **不写 `ON CONFLICT` / `ON DUPLICATE KEY`**（方言与语义都对不齐），改"两步查写"，并发靠唯一约束兜底 |
| 行锁 | 只用两种：`FOR UPDATE`（链上激活、状态重算）与 `FOR UPDATE SKIP LOCKED`（认领，要求 MySQL ≥ 8.0）。不用 advisory lock |
| 唯一冲突 | pgx `23505` / MySQL `1062` 映射为 `store.ErrConflict`，幂等键依赖它 |
| 迁移 DDL | 每版本两份文件，方言差异只允许出现在 `.sql` 里 |
| 变更通知 | 当前**没有**用 `LISTEN/NOTIFY`（纯轮询，见 `poll_interval`）。将来若引入，需先收敛成 `Notifier` 接口，MySQL 侧走轮询或 Redis 发布订阅 |

这就是"PG 一等公民、MySQL ≥ 8.0 兼容"的全部成本：每个查询写一遍，靠 CI 双库矩阵跑同一份集成测试。

**四个事务边界**是契约里最要紧的部分（写法有误会直接破坏"不丢"）：

| 方法 | 一个事务里做完什么 |
|---|---|
| `Enqueue` | 写 `messages` 1 行 + 全部 `outbox` 行；幂等键命中时**一行都不写**，返回已有 ID |
| `Claim` | `FOR UPDATE SKIP LOCKED` 选行 → 逐行置 `leased`、`attempts + 1`、写租约 → 提交 |
| `Complete` / `Fail` | 更新 `outbox` 行 → **重算消息聚合状态** → 刷新 `updated_at`。调用方不需要自己聚合 |
| `AppendDeliveries` | 追加 `outbox` 行（工作流 `send` 节点）→ 重算消息状态 |

`Fail` 的入参形态决定去向：`Retry` 真 → 退回 `pending` 并按 `NextAttemptAt` 排队；`Suppress` 真 → `suppressed`；两者都假 → `dead`；`RefundAttempt` 真 → 回退认领时加的 `attempts`（限流/熔断拦截不烧额度）。

另外有一个同接口的内存实现（`internal/store/memstore`），供单元测试与本地实验使用；生产入口只有 `sqlstore`，`main` 里直接 `sqlstore.Open(driver, dsn)`，没有"内存数据库模式"开关。

## 迁移策略

启动即迁移：`main` 在连接数据库后立刻调 `st.Migrate(ctx)`，失败则退出（不带着半套 schema 提供服务）。

1. 先幂等建 `schema_migrations` 台账；
2. 按 `version` 升序，跳过台账里已有的版本；
3. 读对应方言的 DDL，**按 `;` 切分后逐条执行**（每条独立提交，没有外层事务）；
4. 每条语句写入成功后记台账。

两个实现细节值得知道：

- **建索引是幂等的**：DDL 里写 `CREATE INDEX IF NOT EXISTS`；MySQL 8 的 `CREATE INDEX` 没有这个语法，所以执行器额外容忍 `1061`（索引同名）与 PG 的 `42P07` / `42710`，仅对 `CREATE INDEX` 语句放行——绝不放过行级唯一冲突；
- **没有 down 迁移**：迁移只向前（加表、加列、加索引），旧二进制通常仍能跑在新 schema 上，所以回滚二进制的风险主要在"新版本写入的字段旧版本读不懂"，而不是 schema 本身。

::: warning 首次升级请先单实例启动
台账插入是普通 `INSERT`，多实例同时启动跑同一版本会有一个撞唯一约束并退出。升级窗口的建议顺序：先起一个实例完成迁移 → 再滚动其余实例。
:::

## 队列与旁路状态

`outbox` 是唯一的工作队列。旁路状态（限流、熔断、去重）是**可丢的加速层**，丢了不影响不丢消息。

| 组件 | memory（默认） | Redis（可选） | 语义差异 |
|---|---|---|---|
| 限流 | 进程内令牌桶 | `herald:ratelimit:<channel>`（哈希 `{tokens, ts}`，Lua 原子扣减） | **多实例共享额度** vs 各实例各算一份 |
| 熔断 | 进程内状态机 | `herald:breaker:<channel>`（哈希 `{state, fails, opened, trial, last}`） | **共享开路状态** vs 各实例各自熔断 |
| 去重 | `MemDedup`（map + 过期） | **没有 Redis 实现** | 多实例下去重窗口各算各的（见注意事项） |
| hosted 广播 | 无（只看本实例会话） | `herald:hosted:<channel>`（pub/sub，按来源实例丢弃回环） | 跨实例推送在线会话 |
| 工作队列 | —— | —— | 两种形态都一样：outbox |

启用方式是配 `redis.addr`（空 = 不启用）。同一个 Redis 实例同时承担熔断限流（`RedisGate`）与 hosted 广播（两者各自建客户端）；Redis 调用有 3s 单次超时，失败时**逐调用降级到内存副本**并限频告警（30s 最多一条）——可用性优先于强一致。

::: warning 去重窗口是进程内的
`dedup_window` 走 `DedupStore` 接口，但只有内存实现。多实例部署下，同一去重键在不同实例会各自放行一条。需要严格去重的场景用 `idempotency_key`（落库、跨实例有效）。这是当前实现与"Redis 存共享态"之间唯一没对齐的一块。
:::

## 三种部署形态

```mermaid
flowchart LR
    A["单机：一个进程<br/>API + worker"] --> MEM["memory 旁路状态<br/>限流 / 熔断 / 去重"]
    A --> DB[("PostgreSQL 或 MySQL<br/>messages + outbox")]
    B["实例 A"] --> REDIS[("Redis<br/>herald:ratelimit / breaker / hosted")]
    C["实例 B"] --> REDIS
    B --> DB
    C --> DB
```

| 形态 | 组成 | 能做什么 | 要注意 |
|---|---|---|---|
| 单机 | 一条二进制 + 一个数据库 | 全部功能；一条命令跑起来 | 限流/熔断/去重状态随进程消失；重启后指标要从投递记录回填 |
| 多实例 | N 条二进制 + 共享数据库 + Redis | 水平扩 worker、共享会话与 API Key、跨实例 SSE/WS 广播 | 不配 Redis 时限流/熔断按实例各算一份（额度实际翻 N 倍）；`schedule` 触发器会**每实例各触发一次** |
| 容器 | 同一镜像 + 外部 DB/Redis，配置走环境变量 | 滚动发布、按需扩缩 | 插件目录与 `keys/` 需要卷；日志落盘需卷或改为只打控制台 |

多实例下的互斥**不是靠实例锁**，而是靠数据库里的租约：`outbox` 行租约（`lease_owner = 主机名-PID`）保证一个投递只被一个实例处理，`runs` 租约保证一个工作流运行只被一个实例推进。所以——

::: danger memory 模式必须单实例
平台目前**不会**在启动时检测"另一个实例正连着同一个数据库"。若你在 memory 模式下起两个实例：限流额度翻倍、熔断各算各的、`schedule` 定时任务重复触发、聚合摘要与告警检查各跑一遍。要么单实例，要么配 Redis（并接受去重窗口仍是进程内这一条）。
:::

按实例各自运行的周期任务（多实例会重复）：`schedule` 触发器、MQTT 订阅对齐（60s reconcile）、聚合摘要冲刷与兜底扫描、告警检查（60s）、保留策略清扫。它们大多通过"整消息语义 + 幂等"做到重复无害，但定时触发器天然会各触发一次。

## 备份与数据保留

**备份**：数据库是唯一事实源，按常规做全量 + WAL/binlog 增量即可。两处不要漏：附件目录（`assets` 表的元数据很小，文件本体在盘上，默认 `data/assets/<id 前 2 位>/<id>`）与插件目录（里面是已安装的插件与 `.disabled` 标记，丢了要重装）。

**数据保留**由内置任务执行，全部通过 `settings` 配置、改完下一轮生效：

| 设置键 | 作用 | 缺省 |
|---|---|---|
| `retention_keep_days` | 只处理 `created_at` 早于 `now - N 天` 的记录（0 = 关） | 30 |
| `retention_keep_count` | 最新 N 条永不删（0 = 关） | 0 |
| `retention_action` | `delete` / `archive` / `upload` | `delete` |
| `retention_target` | `archive` = 本地目录；`upload` = POST 目标 URL | 空 |
| `retention_interval_minutes` | 检查周期 | 60 |

机制要点：

- **安全默认**：两个保留条件都是 0 时整轮跳过，不删任何数据；
- **先写后删**：`archive` 把消息与运行全量写成 JSONL（`messages-YYYYMMDD.jsonl` / `runs-YYYYMMDD.jsonl`），`upload` 每批一次 `POST`（`application/x-ndjson`）——**只有落盘成功或 HTTP 2xx 才删库行**；
- **单批上限 200 条**，单条失败不中断整轮，失败候选留到下一轮；
- 走的是级联删除：消息连带它的 `outbox` 与 `delivery_attempts`，运行连带 `node_runs`；
- 冷备里的渠道配置会脱敏（名字含 `secret` / `token` / `password` / `key` 的值替换为 `***`）。

## 容量与瓶颈

不编数字，只说机制与观察点：

- **认领是唯一热点**。每 `poll_interval` 一个事务，走 `(status, next_attempt_at)` 索引取一批 `FOR UPDATE SKIP LOCKED`，然后在同一事务里逐行 `UPDATE`。批量大小 = `workers × 2`。同一库上的实例越多、`workers` 越大，这段锁竞争越明显；
- **`delivery_attempts` 是增长最快的表**——每条投递每次尝试一行，失败重试会成倍放大。它的保留策略通常要配得比 `messages` 更激进；
- **`outbox` 会在故障期堆积**。行本身不大，但 `config_snapshot` 是每个渠道配置的副本：渠道配置里有大模板时，积压会放大磁盘占用；
- **文本检索是慢查询**。消息历史的内容搜索走 `payload` 的 `LIKE` 全表扫描，只适合排障；数据量大时用外部检索，别指望它做长列表。
- **列表接口分两档**：长列表走摘要列（不含 `payload` / `config_snapshot` 等大 TEXT），单条明细才拉全量——这是有意为之，别把明细接口塞进列表页；
- **指标时序只回填近 7 天**：重启后从投递记录还原计数，窗口再大会拖慢启动；
- **附件走对象目录**，单文件 5MB、MIME 魔数白名单（png/jpeg/gif/webp/pdf/txt）；数据库只存元数据，所以"备份数据库"不等于"备份附件"。

## 升级流程

1. **备份**数据库 + 附件目录 + 插件目录；
2. **先迁移后扩实例**：起一个新版本实例让它跑完自动迁移，再滚动替换旧的（原因见上文"首次升级请先单实例启动"）；
3. **插件单独升级**：插件与内核版本解耦，`.heraldplugin` 走安装接口热生效。升级前把积压清完，否则老任务会在新版本插件代码上执行（`plugin_version` 记录了老版本号，但代码已是新的）；
4. **回滚**：没有 down 迁移，回滚二进制前先确认旧版本能读新 schema（新增列都是可空或带默认值）；若涉及唯一索引变更（v6 把单列幂等键改成 `(app_id, idempotency_key)` 联合唯一），回滚前先评估数据；
5. **改配置不用重启**：熔断阈值、限流突发、日志级别、保留策略、MCP 开关都在 `settings` 里热生效；但 `queue.*`、`db.*`、`redis.*` 是启动参数，改了要重启。

升级前的自检清单：

- [ ] 库里的 `schema_migrations` 版本号与即将运行的二进制一致（不一致说明迁移没跑完）
- [ ] `outbox` 里没有积压（`pending` 且还在等退避的行），否则新代码会接手老任务
- [ ] 插件已就位：`plugins/` 目录或安装记录在，`keys/official.pub` 与 `keys/trusted/` 的权限正确
- [ ] 附件目录已单独备份（数据库备份不含文件本体）
- [ ] 多实例场景：先单实例完成迁移，再扩到全量

## 下一步

- 认领与租约在投递链路里的位置：[可靠投递模型](/architecture/delivery)
- 插件与签名信任链怎么落盘：[插件体系与边界](/architecture/plugins)
- 完整配置键表：[配置与日志](/guide/configuration)
- 威胁模型与部署硬化：[安全模型](/architecture/security)
