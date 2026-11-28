# MQTT 客户端与 hosted（WS/SSE）插件设计

> **本文读者**：实现或使用 hosted 渠道与 MQTT 三面能力的开发者；
> 读完能分清 MQTT（客户端）与 hosted（服务端）的动词边界，并按实施状态选用能力。

| | |
|---|---|
| 版本 | v0.2（设计稿） |
| 状态 | Draft —— §4 标注实施状态（P0/P0.5/P1/P2 核心已落地，P3 待启动） |
| 关联 | [ADR-0004](../adr/0004-zero-built-in-channels.md)、[plugin-spec §4/§9](plugin-spec.md) |

## 0. 先分清两个动词

| 能力 | 动词 | 平台角色 | 归属 |
|---|---|---|---|
| **MQTT** | publish（发到 broker）/ subscribe（收消息） | MQTT **客户端** | outbound + 触发器 |
| **WebSocket / SSE** | broadcast-to-sessions（写给在线会话） | **服务端** | hosted 插件 |

MQTT 在平台里有**三个面**（2026-11-26 设计修订）：

| 面 | 形态 | 用途 |
|---|---|---|
| **触发器** | `trigger: {type: "mqtt", ...}` | 收到订阅消息 → 启动工作流运行（"收到 MQTT 消息后走流程"） |
| **渠道** | mqtt-generic 渠道插件 | send 节点/路由直发 MQTT（"调 API 后把结果发到 MQTT"） |
| **宿主能力** | `host.mqtt.publish` | 脚本插件里自定义收发（签名后发、二次转发） |

**发布不需要独立的工作流节点**——`send` 节点 + mqtt 渠道就是"在流程任意环节插入 MQTT"，
且白拿 outbox/重试/死信/回调整套可靠性。DSL 保持精简。

两者都不开新的发送 API——都挂在现有消息模型（`POST /v1/notify` → 路由 → 渠道）之下，
区别只在 Provider 的 Mode（plugin-spec §9）与渲染目标。

## 1. MQTT 客户端插件（outbound）

### 1.1 为什么做宿主能力而不是纯脚本
TCP 长连接、TLS 握手、断线重连、keepalive、连接复用是**平台级关切**；插件的 `send()`
是同步单次函数，连接生命周期必须活在宿主。模型对齐 `host.smtp`：

```
host.mqtt.publish({
  host, port, client_id?, username?, password?,
  tls: "none" | "tls",          // MQTT over TCP / MQTT over TLS
  topic, payload,               // payload 字符串（脚本自行 JSON.stringify）
  qos: 0 | 1, retain?
}) -> true                       // 成功（QoS1 等到 PUBACK）；失败抛错，脚本决定 retryable
```

- **权限**：`permissions.mqtt: true`；broker 域名同样受 `hosts` 白名单约束；
- **连接池**：按 `(host, port, client_id, username)` 复用长连接（keepalive 30s，断线指数退避重连）；
  宿主依赖 `github.com/eclipse/paho.mqtt.golang`；
- **范围收窄（诚实声明）**：QoS2、订阅/消费（subscribe）**不做**——通知平台只发不收；
  "收 MQTT 事件"属于事件源/触发器产品面，另行设计。

### 1.2 失败语义映射

| 情形 | retryable |
|---|---|
| 连接失败 / 超时 / 断线 | true |
| 鉴权失败 / topic 非法 / QoS 不支持 | false |
| PUBACK 超时（QoS1） | true |

### 1.3 示例插件 `mqtt-generic`
config：`broker`、`client_id`、`username/password`(x-secret)、`tls`、`topic`（模板，
支持 `{{ .msg.target }}`）、`qos`。入口 script-js，~20 行。

## 2. hosted 渠道（WebSocket / SSE 服务端）

### 2.0 产品定位：面向客户的实时投递通道
SSE/WS 是**渠道家族的一员，订阅方是客户的程序**：客户的应用/服务/前端订阅
`/sse/{channel_id}` 或 `/ws/{channel_id}`（渠道级 token 鉴权），工作流或路由的 send 节点
选中该渠道即推送。典型场景是**客户产品的站内信**——他们的 app 内消息中心直接消费我们的
信封（title/content/payload 即可渲染），也包括服务级订阅（他们的后端订阅消息流做二次处理）、
产品内嵌实时看板、移动端在线推送。

**可靠性是差异化**：裸 WS/SSE 没有投递语义；我们的 hosted 渠道是 outbox 里的正规投递——
可叠加重试、回调（callback_url 事件）、工作流兜底（"WS 不在线 → error 线 → 发 webhook 到
你的服务端落站内信库"），require_online 语义让"没人在"也能变成显式失败进死信。

### 2.1 语义（plugin-spec §9 落地）
平台自己是服务端：客户端连上 `/ws/{channel_id}` 或 `/sse/{channel_id}` 收消息。
**仅在线投递、无离线重试**——重要通知的正确姿势是 **hosted + outbound 兜底**
（在线用户走 WS/SSE，离线走厂商推送/邮件），这条要写进插件开发指南。

### 2.2 架构：内核管传输，插件管内容（同 declarative 的分工）

```
┌─ 内核（hosted 运行时）────────────────────────────┐
│ SessionRegistry（channel_id → 会话集合，内存态）   │
│ /ws/{channel_id}  /sse/{channel_id} 端点挂载       │
│ 心跳（SSE 15s 注释 / WS ping）· 慢消费者断开策略    │
│ 会话计量 · 每会话发送缓冲（64 条，满则断开）        │
└──────────────────────────────────────────────┘
        ▲ 插件声明：transport / auth / envelope 模板
┌─ hosted 插件（mode: hosted）─────────────────────┐
│ hosted.yaml：{transport: ws|sse, auth: token|none,│
│               envelope: 模板, require_online?}    │
│ 职责：鉴权校验、消息编码（默认=消息 JSON 信封）      │
└──────────────────────────────────────────────┘
```

一个 hosted 运行时 + N 个声明式 hosted 插件——与 declarative 之于 HTTP 完全同构。

### 2.3 Send 语义与结果

- 成功：`{ok: true, external_id: "online=3"}`（N=在线收到的会话数）；
- `require_online: true` 时在线数为 0 → 失败（不可重试，进死信可见）；缺省在线 0 也视为成功
  （消息"该做的都做了"）——两种语义由渠道配置选择；
- 单会话写失败不影响其他会话（计数扣减 + 记日志）。

### 2.4 传输细节

| | SSE | WebSocket |
|---|---|---|
| 推送格式 | `event: message\ndata: {envelope}\n\n` | 文本帧 JSON 信封 |
| 心跳 | 15s 注释行 | ping/pong |
| 鉴权 | `?token=`（EventSource 带不了自定义头，文档注明）或 Cookie | `Authorization` 头或 query |
| 慢消费者 | 内核写阻塞即断开 | 缓冲 64 条满则断开 |

信封默认 = 消息 JSON（id/format/payload/attachments/metadata），插件 envelope 模板可定制。

### 2.5 可靠性边界（先说清楚）
在线表是**内存态**：单实例准确；多实例下用户可能连在别的实例——需要 sticky 或
Redis pub/sub 广播（P4）。这是 hosted 语义的固有边界，不是缺陷。

## 3. 与现有模型的衔接

- hosted 插件声明 capabilities（text/markdown/card），`format` 降级规则与 HTTP 渠道一致；
- 工作流 send 节点直接引用 hosted 渠道（await 语义：在线 N 个即成功）；
- callback_url 投递事件不变（`delivery.succeeded` 里 external_id=online=N）；
- 指标：`herald_sessions{channel}` gauge、`herald_delivery_attempts` 照常。

## 4. 实施顺序建议

| 阶段 | 内容 | 状态 |
|---|---|---|
| P0 | internal/mqtt 连接池（publish/subscribe）+ mqtt 渠道插件 + host.mqtt | 已落地（`internal/mqtt`、`plugins/mqtt-generic`） |
| P0.5 | **mqtt 工作流触发器**（trigger: mqtt + Reconcile 管理器） | 已落地（`internal/flow/trigger.go`） |
| P1 | hosted 运行时 + **SSE 插件** + SessionRegistry | 已落地（`internal/hosted`、`plugins/stream-sse`） |
| P2 | **WS 插件**（缓冲/心跳/慢消费者）+ 管理台会话数 + 前端收件箱示例 | 核心已落地（`plugins/stream-ws`，逐会话投递可见性）；管理台会话数与收件箱示例待做 |
| P3 | 多实例会话广播（Redis）+ presence 事件（上线/下线） | 待启动（前置：Redis 后端） |

## 5. 增补记录

| 日期 | 增补 | 说明 |
|---|---|---|
| 2026-11-26 | **回调 / format 已同步**：本文 §2.0/§3 与消息模型一致——`callback_url` 投递事件不变（`delivery.succeeded` 里 `external_id=online=N`），`format` 降级规则与 HTTP 渠道一致（[message-format.md](../message-format.md)） | 无设计变更 |
| 2026-11-26 | **MQTT 三面与 hosted 运行时落地**（§0 三面表、§1、§2）：`internal/mqtt`（连接池/publish/subscribe）、`internal/hosted`（SessionRegistry、SSE/WS 端点、心跳/慢消费者）、`plugins/mqtt-generic`/`stream-sse`/`stream-ws`、MQTT 触发器（Reconcile 周期 60s） | `hosted.yaml` 插件形态见 [plugin-spec](plugin-spec.md) §3.2/§9 增补记录 |
| 2026-11-26 | **break / count 属工作流 DSL 范畴**（loop 迭代与跳出），与 hosted/MQTT 无直接契约，已同步进 [pipeline-dsl](pipeline-dsl.md) §5 | 本文不需要重复 |

## 6. 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [plugin-spec.md](plugin-spec.md) | hosted 插件契约（§9）与包规范 |
| [pipeline-dsl.md](pipeline-dsl.md) | MQTT 触发器（§2）与 send 节点 |
| [../plugin-development.md](../plugin-development.md) | hosted / MQTT 插件上手 |
| [../message-format.md](../message-format.md) | 信封与 format 降级 |
| [../security.md](../security.md) | 安全说明 |
