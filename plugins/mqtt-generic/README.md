# mqtt-generic — MQTT 通用发布

把 Herald 的通知发布为一条 MQTT 消息（outbound 渠道插件，script-js）。

> **仅发布（publish）。** 本插件只往 broker 发消息，不做订阅/消费；
> 需要"收 MQTT 事件触发工作流"请用**工作流的 MQTT 触发器**（订阅能力由内核
> `internal/mqtt` 提供），不要在本插件里收消息。

## 能力

| | |
|---|---|
| capabilities | text（payload 由模板/JSON 信封决定，格式降级由模板自理） |
| QoS | 0 / 1（QoS1 = 至少一次，发布成功以 PUBACK 到达为准；QoS2 不支持） |
| Retain | 支持（retained 消息） |
| TLS | 支持（MQTT over TLS，ssl://） |
| 连接复用 | 同 (broker, client_id, username) 复用同一条长连接（keepalive 30s、断线自动重连） |

## 配置

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| broker | string | 二选一 | broker 地址 `host[:port]`，可带 `tcp://` / `ssl://` 前缀（ssl/tls/mqtts 等前缀隐含 tls=true） |
| host | string | 二选一 | broker 主机名/IP，优先于 broker 解析结果 |
| port | number | 否 | 缺省：tls 8883 / 明文 1883 |
| client_id | string | 否 | 留空由平台生成稳定随机 id（同渠道复用连接） |
| username | string | 否 | 鉴权用户名 |
| password | string | 否 | 鉴权密码（x-secret） |
| tls | boolean | 否 | true = MQTT over TLS |
| topic_template | string | 否 | topic 模板（text/template），如 `push/{{ .msg.target }}`；**留空则直接用 `msg.target` 作为 topic** |
| qos | number | 否 | 0 \| 1，默认 0 |
| retain | boolean | 否 | 默认 false |
| payload_template | string | 否 | payload 模板（text/template）；留空则发送消息 JSON 信封 |

连接参数二选一：`broker`（简写）或 `host` + `port`（显式）。
broker 简写不支持 IPv6 字面量（请改用 host/port）。

## Topic 与 Payload

- **topic**：`topic_template` 非空 → `host.render(topic_template, {msg: msg})`，
  可用 `{{ .msg.target }}` 等；留空 → 直接用 `msg.target` 作为 topic。
- **payload**：`payload_template` 非空 → 渲染模板；留空 → 消息 JSON 信封：

```json
{"id": "...", "target": "...", "format": "text", "payload": {...}, "attachments": []}
```

## 结果语义

- 成功：`{ok: true, external_id: "<topic>/<qos>"}`；
- 失败：错误文案含 `鉴权失败` / `topic 非法` / `QoS` → 不可重试；
  连接失败 / 超时 / 断线 / PUBACK 超时 → 可重试（`retryable: true`，引擎决定重试次数）。

## 权限

`permissions: { mqtt: true, render: true }` —— broker 域名同样受 `hosts`
白名单约束（插件 yaml 的 `permissions.hosts`，空 = 不限域名）。
