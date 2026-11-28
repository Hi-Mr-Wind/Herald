---
title: 教程总览
description: 从发第一条通知到编排升级链、定时汇总与 AI 参与，8 篇可以照着跑完的动手教程。
---

# 教程总览

> 每篇教程都是一个**可完成的目标**：有命令、有预期响应、有"卡住了怎么办"。
> 建议按顺序做前三篇，后面的按需挑。

## 学习路径

```mermaid
flowchart LR
    A["发出第一条通知"] --> B["接入一个渠道"]
    B --> C["路由与投递策略"]
    C --> D["写出第一个工作流"]
    D --> E["定时汇总"]
    D --> F["告警升级"]
    D --> G["AI 分级"]
    E --> H["排障与观测"]
    F --> H
    G --> H
```

## 教程清单

| # | 教程 | 你会做出什么 | 需要多久 |
|---|---|---|---|
| 1 | [发出第一条通知](/tutorials/first-notification) | 用 API 完整走通"建渠道 → 建路由 → 发送 → 查回执 → 收回调" | 15 分钟 |
| 2 | [接入一个渠道](/tutorials/channels) | 配好 Webhook / 钉钉 / 邮件 / SSE 四种真实渠道并逐一验证 | 20 分钟 |
| 3 | [路由与投递策略](/tutorials/routing) | 六种策略 + 去重 + 免打扰 + 干跑预演 | 25 分钟 |
| 4 | [写出第一个工作流](/tutorials/workflow-basics) | 按优先级分流的条件工作流，带错误兜底 | 20 分钟 |
| 5 | [定时汇总与延迟发送](/tutorials/scheduled-digest) | cron 日报 + 聚合降噪 + 定时等待 | 20 分钟 |
| 6 | [告警升级与人工确认](/tutorials/approval-escalation) | "发出去 → 等 10 分钟 → 升级"的多轮流程 | 25 分钟 |
| 7 | [让 AI 帮你分级与选渠道](/tutorials/ai-triage) | MCP 改路由、自然语言生成工作流、外部 AI 分级 | 20 分钟 |
| 8 | [排障：干跑、运行记录与死信](/tutorials/observability) | 一套固定的排障顺序与速查表 | 15 分钟 |

## 开始之前

你需要：

- 一个已经跑起来的 Herald（[5 分钟快速开始](/guide/quickstart)）；
- 一个会话 token：

```bash
BASE=http://127.0.0.1:8080
TOKEN=$(curl -sS -X POST "$BASE/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
```

- 可选：一个能收 HTTP 请求的地址（webhook 渠道用）。

::: tip 边做边看
控制台首页（`/#/`）有实时投递曲线；`/#/runs` 能看到每次运行里每个节点的输入输出。教程里说"看运行记录"，指的就是 `/#/runs` 或 `GET /v1/admin/runs/{id}`。
:::

## 学完之后

- 想系统读一遍工作流：[工作流总览](/workflow/) → [节点手册](/workflow/nodes/)
- 想知道内部实现：[总体架构](/architecture/overview)
- 想写插件：[开发自己的插件](/plugins/development)
