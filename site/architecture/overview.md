---
title: 总体架构
description: 用 10 分钟看清 Herald 的概念模型、分层、可靠性语义、插件边界、存储与 AI 能力的设计取舍。
---

# 总体架构

> 一句话：Herald 是"类 MQ 可靠、配置驱动、插件化渠道"的通知平台——业务只调一个 API 传 `route_id`，通知方式、投递策略、工作流全部是可热改的配置。

## 一次通知的完整旅程

```mermaid
flowchart TD
    B["业务系统<br/>POST /v1/notify"] --> API["接入层<br/>REST · MCP · 控制台"]
    API --> E["引擎<br/>策略展开 · 去重 · 免打扰"]
    E --> O[("messages + outbox<br/>同一事务")]
    O --> W["worker 池<br/>认领 · 租约 · 重试"]
    W --> P["插件运行时<br/>declarative · goja · hosted"]
    P --> T["钉钉 / 飞书 / 邮件 / 短信<br/>Webhook / MQTT / SSE / WS"]
    W --> D[("outbox + 尝试记录<br/>每次投递")]
    D --> CB["回调 / 查询 / 死信重放"]
```

关键点：**API 只做到"可靠入队"**，剩下的都在引擎里，并且每一步都有记录。

## 概念模型

```
Message（消息信封）
   │  POST /v1/notify {route_id, payload, idempotency_key, ...}
   ▼
Pipeline（统一模型：路由 ⊂ 工作流）        ←── 画布 / MCP / 自然语言生成
   │  trigger → condition/loop/send ...
   ▼
Policy（投递策略：fanout / failover / 加权 / 灰度 / 定数 / 条件）
   │
   ▼
Channel（渠道实例：凭证 + 默认 Target）    ←── 热配置，不改代码
   │
   ▼
Provider（协议插件：怎么发）               ←── 社区可扩展
   ├── outbound：Webhook / 邮件 / 短信 / 厂商推送 / MQTT publish
   └── hosted：WebSocket / SSE（写给在线会话）
```

七个正交抽象：**Message / Target / Pipeline（Route）/ Policy / Channel / Provider / Delivery**。
"怎么发、发给谁按什么规则、接收方是谁"三者解耦，任一维度改动不影响其它维度。逐个解释见[核心概念](/guide/concepts)。

## 分层

```
┌──────────────────────────────────────────────────────────────┐
│ 接入层：REST API（notify + 管理面）· MCP Server · Web 控制台   │
├──────────────────────────────────────────────────────────────┤
│ 核心引擎：Pipeline 执行器（13 种节点）· 策略引擎               │
│           调度器（重试/退避/死信/限流/熔断/定时）              │
├──────────────────────────────────────────────────────────────┤
│ 插件层：加载器 · declarative 执行器 · goja 沙箱 · hosted 传输  │
│         宿主函数（http/crypto/render）· 权限与沙箱            │
├──────────────────────────────────────────────────────────────┤
│ 存储层：Repository ── PostgreSQL（一等）/ MySQL ≥ 8.0（兼容）  │
│         Queue/Ratelimiter（限流/熔断）── memory / Redis         │
└──────────────────────────────────────────────────────────────┘
```

| 层 | 职责 | 不该做的事 |
|---|---|---|
| 接入层 | 鉴权、参数校验、协议转换 | 不写业务语义（策略/重试都在引擎） |
| 引擎 | 可靠性、策略、编排、调度 | 不关心 HTTP 长什么样 |
| 插件层 | 协议适配（签名、请求构造、响应判定） | 不决定重试、不做路由 |
| 存储层 | 持久化与方言收敛 | 不暴露方言给上层 |

## 可靠性（类 MQ 语义）

| 机制 | 设计 |
|---|---|
| 不丢消息 | **事务性 outbox**：消息与待投递行同事务落库 |
| 并发取活 | worker 池 + `FOR UPDATE SKIP LOCKED` + 租约/可见性超时（崩溃自动接管） |
| 不重复提交 | `idempotency_key` 幂等，重复调用返回同一 `message_id` |
| 至少一次 | 重试：指数退避 + 抖动，上限后进**死信队列**，可重放 |
| 降级保护 | per-channel 限流 + 熔断；`retryable` 由插件声明 |
| 可复现 | 投递任务绑定 `插件id@版本 + 配置快照 + DSL 版本` |
| 可查询 | 每渠道每次尝试的状态/错误/耗时可查 |

**不承诺 exactly-once**（端到端做不到），对外语义 = at-least-once + 幂等键。细节见[可靠投递模型](/architecture/delivery)。

## 插件体系

**内核零内置渠道**：官方十个渠道与社区插件同包格式、同安装流程、同权限模型。若某个官方插件需要内核特权，说明接口设计有缺陷。

三层热插拔：

1. **declarative**：纯配置 HTTP 驱动，零代码覆盖大多数协议；
2. **script-js**：goja 沙箱做复杂协议适配（多步请求/签名/解析），宿主按 `permissions` 注入 `http`/`crypto`/`render`；
3. **hosted**：内核管 SSE/WS 连接与广播，插件只管内容。

细节见[插件体系与边界](/architecture/plugins)，写插件看[开发自己的插件](/plugins/development)。

## 工作流引擎

- DSL 是唯一事实源（[工作流总览](/workflow/)）；
- 简单路由 = 退化 Pipeline，`route_id` 对外兼容；
- 13 种节点覆盖判断、分支、循环、跳出、扇出、汇合、延迟、定时等待、错误兜底；
- 节点输出持久化 → 断点续跑、delay/wait-until 跨重启（轻量 durable execution）；
- 护栏：`maxIterations` / `maxParallel` / `deadline`，防"循环 × 重试"的状态爆炸。

## 存储

| 关注点 | 方案 |
|---|---|
| 主存储 | PostgreSQL（一等）；MySQL ≥ 8.0（兼容目标，CI 双库矩阵） |
| 方言差异 | 全部收敛在 repository 实现内：不用 `RETURNING`、JSON 存 TEXT、`LISTEN/NOTIFY` 收敛为 Notifier 接口、锁抽象化 |
| 工作队列 | DB outbox（可靠性保底） |
| 可选加速 | Redis：限流/熔断共享态、hosted 广播（**去重窗口仍是进程内**）；队列仍以 outbox 为准 |
| 单实例 | memory 旁路状态（默认），一条二进制跑起来 |
| 多实例 | Redis + 共享 PG；靠 outbox/runs 的**数据库租约**互斥（无实例锁），worker 可水平扩展 |

细节见[存储与部署形态](/architecture/storage)。

## AI 能力 = MCP Server

平台以 **MCP（Model Context Protocol）Server** 对外提供 AI 操作面：

| 工具组 | 工具 |
|---|---|
| 读 | 路由/渠道/插件列表、消息与投递、运行与节点、指标、日志、审计 |
| 写 | `route_apply`、`channel_apply`、`notify_send`、`message_replay`、`plugin_install` |
| 辅助 | `channel_test`、`plugin_dev_guide`、`plugin_scaffold` |

原则：MCP 是管理面 API 的**薄适配**；写操作先 `validate` + `dry_run` 再 `apply`；全部走审计；凭证永不进入返回值。自然语言生成工作流也走同一通路（LLM 产出 DSL → 校验 → 干跑）。见 [AI 能力总览](/ai/)。

## 安全

- 凭证：插件 schema 用 `x-secret` 标记敏感字段，试发报告与日志打码；渠道详情接口原样返回 `config`，需按敏感数据处理（见[安全模型](/architecture/security)）；
- SSRF：`script-js` 插件的出站 hosts 白名单、回调 URL 与市场下载的内网段防护（declarative 插件暂无白名单，见[安全模型](/architecture/security)）；
- 脚本沙箱：能力白名单、超时/步数/深度上限、无隐式 IO；
- 审计：配置变更、插件安装、发送调用全量留痕；
- API：会话 token 与 API key，按应用隔离幂等域；首登强制改密。

细节与部署硬化清单见[安全模型](/architecture/security)。

## 可观测性

- **投递维度**：per-channel 成功率/延迟/队列深度/重试次数/熔断状态；
- **运行维度**：每次运行的节点级记录（输入、输出、错误、耗时）；
- **指标**：Prometheus `/metrics` 与 `/v1/admin/metrics/summary`；
- **日志**：结构化日志带 `message_id`，控制台 `/#/logs` 可按级别过滤；
- **审计**：谁在什么时候改了什么。

## 部署形态

| 形态 | 说明 |
|---|---|
| 单机 | memory 旁路状态 + 内嵌 worker（默认，一条二进制） |
| 多实例 | Redis + 共享 PG；靠 outbox/runs 的**数据库租约**互斥（无实例锁），worker 可水平扩展 |
| 配置 | 环境变量 / 配置文件；路由、渠道、插件配置存数据库（热生效） |

## 相关页面

| 想知道 | 去哪 |
|---|---|
| 概念逐个解释 | [核心概念](/guide/concepts) |
| 为什么不丢、为什么重 | [可靠投递模型](/architecture/delivery) |
| 插件怎么加载、怎么隔离 | [插件体系与边界](/architecture/plugins) |
| 表结构、方言、部署 | [存储与部署形态](/architecture/storage) |
| 信任边界与硬化 | [安全模型](/architecture/security) |
