# ADR-0003: 存储与队列 —— PG 一等 + MySQL 兼容，内存默认 + Redis 可选

| | |
|---|---|
| 状态 | 已接受 |
| 日期 | 2026-11-25 |

## 背景

可靠性要求"类 MQ"（不丢、可重试、可审计）；部署要求简单（单机一条二进制），
同时支持用户自选数据库（PG / MySQL）与缓存（内存 / Redis）。

## 决策

1. **可靠性保底 = DB 事务性 outbox**：message 与 outbox 行同事务落库，
   worker 用 `FOR UPDATE SKIP LOCKED` + lease 取活；语义 at-least-once + 幂等键；
2. **PG 是一等公民，MySQL ≥ 8.0 是兼容目标**（8.0 才有 SKIP LOCKED）；
   方言差异全部收敛在 repository 内：不用 `RETURNING`、JSON 存 TEXT + 索引拆列、
   `LISTEN/NOTIFY` 收敛为 Notifier 接口（MySQL 走轮询/Redis）、锁抽象化；
   CI 跑双库矩阵；
3. **Queue/RateLimiter/Dedup/Cache 抽接口，memory（默认）/ redis 两实现**。
   内存只是派发工作集，崩溃后扫 outbox 续跑，不丢消息；
   **memory 模式限单实例**（实例锁检测），多实例必须 Redis；
4. 队列后端可替换（NATS/Redis Streams）—— 真实瓶颈出现前不上。

## 后果

- 单机部署零外部依赖；多实例只需加 Redis；
- 双库成本 = 每查询两套方言，靠 CI 矩阵与仓储层隔离控制；
- 不承诺 exactly-once，对外语义 at-least-once + 幂等。

## 备选方案

- Kafka/NATS 作主队列（rejected for now）：运维重，需求未到；
- 仅 PG（rejected）：用户明确要求 MySQL 兼容；
- Redis 作主存储（rejected）：持久化与事务性 outbox 语义不如 DB。
