---
layout: home

hero:
  name: Herald
  text: 自由强大稳定AI友好的聚合通知平台
  tagline: 一次调用，全渠道可靠送达。类 MQ 的投递语义、可热插拔的协议插件、配置驱动的工作流，以及 AI 可以直接操作的管理面。
  image:
    src: /logo-mark.svg
    alt: Herald
  actions:
    - theme: brand
      text: 5 分钟快速开始
      link: /guide/quickstart
    - theme: alt
      text: 什么是 Herald？
      link: /guide/introduction
    - theme: alt
      text: 工作流节点手册
      link: /workflow/nodes/

features:
  - icon: 🛡️
    title: 类 MQ 的可靠投递
    details: 事务性 outbox 保证不丢消息，指数退避重试 + 死信队列 + 一键重放，幂等键去重，TTL 与投递回调全链路留痕。
  - icon: 🧩
    title: 渠道即插件
    details: 钉钉、飞书、企业微信、邮件、短信、QQ、Webhook、MQTT、SSE、WebSocket 十个官方渠道全部是 .heraldplugin 包，与社区插件同格式、同权限，可热安装、升级、停用。
  - icon: 🔀
    title: 工作流编排
    details: 条件、多路分支、循环、跳出、扇出、汇合、延迟、定时等待、错误兜底——13 种节点用一份 JSON DSL 表达，可视化画布与 AI 生成读写同一份 DSL。
  - icon: 🎯
    title: 投递策略配置化
    details: 广播、备选链、加权、灰度、法定人数、条件分支，叠加去重窗口、免打扰时段、定时发送与聚合摘要——改配置不改代码。
  - icon: 🔭
    title: 开箱可观测
    details: 每次投递的尝试记录、运行与节点状态、死信页面、审计日志、Prometheus 指标、分级告警与保留策略，一条二进制全带上。
  - icon: 🤖
    title: 为 AI 而生的接口
    details: 管理面以 MCP Server 对外暴露，AI 助手可以读配置、查日志、改路由；写操作强制 validate → dry_run → apply。自然语言直接生成工作流。
---

<HomeFlow />

<p style="text-align:center;color:var(--vp-c-text-2);font-size:14px;margin:16px 0 0">
从一次 API 调用到渠道插件真正发出请求，中间每一步都可查、可重试、可回放。
</p>

## 一次调用，剩下的交给路由

业务方只需要认识一个端点和一个 ID：

```bash
curl -X POST https://herald.example.com/v1/notify \
  -H "Authorization: Bearer $HERALD_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "route_id": "ops-alert",
    "idempotency_key": "alert-20261128-001",
    "priority": "urgent",
    "payload": { "title": "数据库主从延迟", "content": "延迟 42s，已持续 3 分钟" }
  }'
```

`202 Accepted` 表示消息已经落库进入 outbox。发到哪些渠道、要不要先降级、失败后重试几次、几点后才能打扰用户、要不要等人工确认——全部由 `ops-alert` 这条路由背后的策略与工作流决定，改配置即刻生效。

## 三条上手路径

| 你的角色 | 从这里开始 | 你会得到 |
|---|---|---|
| **第一次接触** | [5 分钟快速开始](/guide/quickstart) | 本地跑起服务，用 curl 发出并查到第一条通知 |
| **对接业务系统** | [接入一个渠道](/tutorials/channels) → [路由与投递策略](/tutorials/routing) | 一个真实的渠道配置 + 一条带重试和去重的路由 |
| **编排复杂场景** | [写出第一个工作流](/tutorials/workflow-basics) → [节点手册](/workflow/nodes/) | 条件分支、循环、扇出与汇合、升级链与 AI 参与的完整流程 |

## 为什么是 Herald

- **不为渠道写代码。** 新渠道是一个声明式 YAML 或一段沙箱脚本，装进目录即热生效；十个官方渠道就是最好的示例。
- **不为可靠性写代码。** outbox + 至少一次 + 幂等键的组合，把"通知有没有发出去"从玄学变成一个可以 `GET` 的问题。
- **不为变化写代码。** 今天发钉钉、明天加短信、后天按优先级分流，都是路由配置的一次 `PUT`，在途消息仍按旧快照执行。
- **不把人挡在门外。** 同一个模型有三种入口：可视化画布、REST API / MCP、自然语言生成——它们读写同一份 DSL，谁都不会成为唯一真相。

继续读：[什么是 Herald](/guide/introduction) 讲清定位与边界；[总体架构](/architecture/overview) 用 10 分钟给你全貌。
