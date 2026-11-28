# 总体架构

> **本文读者**：想在 10 分钟内看懂 Herald 全貌的开发者与评估者；
> 读完能说清概念模型、可靠性语义、插件边界、存储与 AI 能力的设计取舍。

> 一句话：Herald 是"类 MQ 可靠、配置驱动、插件化渠道"的通知平台 ——
> 业务只调一个 API 传 route_id，通知方式、投递策略、工作流全部是可热改的配置。

## 1. 概念模型

```
Message（消息信封）
   │  POST /v1/notify {route_id, payload, idempotency_key, ...}
   ▼
Pipeline（统一模型 = 路由 ⊂ 工作流）          ←── 可视化编辑器 / MCP / NL 生成
   │  trigger → condition/loop/ai.* → send
   ▼
Policy（投递策略：fanout / failover / 加权 / 聚合 / 去重 / 免打扰 / 升级）
   │
   ▼
Channel（渠道实例：凭证 + 默认 Target）        ←── 热配置，不改代码
   │
   ▼
Provider（插件：协议适配，怎么发）             ←── 社区可扩展（docs/specs/plugin-spec.md）
   ├── outbound：Webhook / 邮件 / 短信 / 厂商推送 / MQTT publish
   └── hosted：WebSocket / SSE / MQTT 网关（写给在线会话）
```

七个正交抽象：Message / Target / Pipeline（Route）/ Policy / Channel / Provider / Delivery（投递记录）。
"渠道怎么发、路由发给谁按什么规则、接收方是谁"三者解耦，任一维度改动不影响其他维度。

## 2. 分层

```
┌────────────────────────────────────────────────────────┐
│  接入层：REST API（notify / 管理面）· MCP Server · Web 控制台 │
├────────────────────────────────────────────────────────┤
│  核心引擎：Pipeline 执行器（DAG/loop/AI 节点）· 策略引擎        │
│            调度器（重试/退避/死信/限流/熔断/定时）              │
├────────────────────────────────────────────────────────┤
│  插件层：插件加载器 · script-js 运行时（goja）· declarative 引擎 │
│          宿主函数（http/crypto/render）· 权限与沙箱            │
├────────────────────────────────────────────────────────┤
│  存储层：Repository 接口 ── PG（一等）/ MySQL ≥8.0（兼容）      │
│          Queue/Ratelimiter/Dedup/Cache ── memory（默认）/ Redis│
└────────────────────────────────────────────────────────┘
```

## 3. 可靠性（类 MQ 语义）

| 机制 | 设计 |
|---|---|
| 不丢消息 | **事务性 outbox**：message 与 outbox 行同事务落库 |
| 并发取活 | worker 池 + `FOR UPDATE SKIP LOCKED` + lease/可见性超时（崩溃自动回收） |
| 不重复 | `idempotency_key` 幂等，重复调用返回同一 message_id |
| at-least-once | 重试：指数退避 + 抖动，上限后进 **DLQ**，可人工/按策略重放 |
| 降级保护 | per-channel 限流 + 熔断；毒消息隔离；`retryable` 由 Provider 声明 |
| 可复现 | 投递任务绑定 `插件id@version + 配置快照 + DSL 版本` |
| 可查询 | 每渠道每次尝试的状态/错误/耗时可查（`GET /v1/messages/{id}`） |

**不承诺 exactly-once**（端到端做不到），对外语义 = at-least-once + 幂等键。

## 4. 插件体系

**内核零内置渠道**（ADR-0004）：官方不发"特权渠道"，微信/钉钉/QQ/飞书/邮件/短信/
Webhook 等全部是官方协议插件，与社区插件同包格式、同安装流程、同权限模型。
若某个官方插件需要特权，说明接口设计有缺陷。

三层热插拔（[plugin-spec](specs/plugin-spec.md)）：

1. **declarative**：纯配置 HTTP 驱动，零代码覆盖大多数协议；
2. **script-js**：goja 脚本做复杂协议适配（多步请求/签名/解析），
   宿主注入 http/crypto/render 做沙箱，脚本只管"怎么发"；
3. **L3 进程外**（预留）：不可信第三方插件的隔离执行（gRPC 子进程 / WASM）。

## 5. Pipeline 引擎

- DSL（[pipeline-dsl](specs/pipeline-dsl.md)）是唯一事实源；
- 简单路由 = 退化 Pipeline，`route_id` 对外兼容；
- 支持 if/switch 分支、loop（含展开 fanout 语义）、delay/wait-ack、AI 节点、subflow；
- 节点输出持久化 → 断点续跑、wait/delay 跨重启（轻量 durable execution）；
- 护栏：maxIterations / maxParallel / run deadline，防 loop × retry 状态爆炸。

## 6. 存储

| 关注点 | 方案 |
|---|---|
| 主存储 | PostgreSQL（一等公民）；MySQL ≥ 8.0（兼容目标，CI 双库矩阵） |
| 方言差异 | 全部收敛在 repository 实现内：无 `RETURNING`、JSON 存 TEXT+拆列、`LISTEN/NOTIFY` 收敛为 Notifier 接口、锁抽象化 |
| 工作队列 | DB outbox（可靠性保底） |
| 可选加速 | Redis：限流/去重/缓存/配置变更广播；队列仍以 outbox 为准 |
| 内存模式 | 默认实现（单实例部署）；多实例必须 Redis，启动时实例锁检测 |

## 7. AI 能力 = MCP Server（ADR-0005）

平台以 **MCP（Model Context Protocol）Server** 对外提供 AI 操作面，AI 助手可：

| MCP 工具组 | 工具 |
|---|---|
| 工作流 | `pipeline_list / get / apply / validate / dry_run` |
| 路由配置 | `route_list / get / apply` · `channel_list / apply / test` |
| 日志分析 | `message_get / message_list / log_query / metrics_query / dlq_list / dlq_replay` |
| 插件 | `plugin_list / install / test` |

原则：MCP 是管理面 API 的**薄适配**；写操作先 `validate` + `dry_run` 再 `apply`；
全部走审计日志；凭证永不进入返回值。NL 生成工作流也走同一通路（LLM 产出 DSL → 校验 → 干跑）。

## 8. 安全

- 凭证：`x-secret` 字段加密存储，日志/dry-run 自动脱敏；
- SSRF：插件出站 hosts 白名单 + 内网段防护；
- 脚本沙箱：能力白名单、超时/步数/深度上限、无隐式 IO；
- 审计：配置变更、插件安装、发送调用全量留痕；
- API：按租户/应用签发 API key，作用域隔离；admin 操作二次确认（高危渠道如短信/电话）。

## 9. 可观测性

per-channel 成功率/延迟/队列深度/重试次数/熔断状态；OpenTelemetry trace
贯穿 `notify → outbox → provider`；Prometheus 指标；结构化日志含 message_id 全链路。

## 10. 部署形态

| 形态 | 说明 |
|---|---|
| 单机 | memory 后端 + 内嵌 worker（默认，一条二进制跑起来） |
| 多实例 | Redis + 共享 PG；实例锁 + 水平扩展 worker |
| 配置 | 环境变量 / 配置文件；数据库存路由/渠道/插件配置（热生效） |

## 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [integration.md](integration.md) | 对接方接入指南（发送面） |
| [api.md](api.md) | API 全参考（接入层细节） |
| [specs/plugin-spec.md](specs/plugin-spec.md) | 插件包规范（插件层细节） |
| [specs/pipeline-dsl.md](specs/pipeline-dsl.md) | 工作流 DSL（核心引擎细节） |
| [specs/policy-spec.md](specs/policy-spec.md) | 投递策略（策略引擎细节） |
| [mcp.md](mcp.md) | MCP Server 接入 |
| [development.md](development.md) | 开发与代码地图 |
| [security.md](security.md) | 安全说明 |
