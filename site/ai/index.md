---
title: AI 能力总览
description: Herald 把 AI 当操作者而不是魔法——MCP Server 把受审计的管理面暴露成工具，自然语言生成的工作流必须过校验与干跑才能保存。
---

# AI 能力总览

> 这页回答"为什么这样接 AI、现在能做什么、不能做什么"。具体操作见 [MCP Server 接入](/ai/mcp) 与 [用自然语言生成工作流](/ai/generation)。

## 两个能力，一条底线

Herald 的 AI 能力只有两件事：

| 能力 | 形态 | 一句话 |
|---|---|---|
| **MCP Server** | stdio 子进程 `cmd/herald-mcp`，或主服务内置 `POST /mcp` | 把管理面 REST API 薄适配成工具，任何 MCP 兼容的助手都能读写平台 |
| **自然语言生成工作流** | 控制台「AI 生成」、`POST /v1/admin/workflows/generate` | 描述需求 → 规则模板或 LLM 产出 DSL → 校验 → 干跑 → 你确认后保存 |

一条底线：**AI 是加速器，不是信任源**。模型产出的一切都要过平台自己的校验；过不了就不落库、不发送、不上画布。

## 为什么是 MCP，而不是给 AI 一个 shell

给 AI 一个能跑命令的终端，能力边界就是那个进程的权限边界：文件系统、网络、数据库、环境变量全在里面。它能做的事远多于"改一条路由"，而你能约束的只有一句"请注意安全"。

MCP 是相反的取舍：能力被切成一小组有名字、有参数 schema、有危险级别说明的工具，每个工具背后是一个受审计的管理面端点。

| 维度 | 给一个 shell | 给一组 MCP 工具 |
|---|---|---|
| 能力边界 | 进程权限内的任何事 | 22 个工具，多数对应一个受审计的 REST 端点 |
| 参数 | 自由文本，靠模型自觉 | JSON Schema，客户端与服务端都能校验 |
| 结果 | 人类可读的 stdout | 结构化 JSON，写操作带 `changed` 与 `summary` |
| 权限 | 跟进程走 | 跟 API Key 走，可按最小权限单独签发、随时吊销 |
| 追溯 | 看命令历史 | 管理面审计：谁、何时、改了哪个对象 |
| 失败 | 半途而废，状态未知 | 非 2xx 的错误原文透传，模型能据此修正 |
| 注入面 | 一段网页文本就能变成一条命令 | 工具面固定，注入最多让它调一个受审计的工具 |

这不是"更安全的包装"，而是把攻击面收敛到**已经存在的管理面**。ADR-0005 的措辞是"薄适配"：MCP 不引入并行业务逻辑、不进进程库，暴露的就是 REST API 上那套权限与审计。设计细节见 [安全模型](/architecture/security)。

## 为什么写操作必须 validate → dry_run → apply

LLM 的概率性输出会以三种方式出错：结构错（边标签写错、`loop` 没闭合）、引用错（渠道 id 是编的）、语义错（条件表达式写反）。前两种机器能拦，第三种只能靠人看预览。

所以写操作的流程是固定的三步，而不是"直接调 API"：

```mermaid
flowchart LR
    A["模型提出变更"] --> B["validate<br/>结构/字段校验"]
    B -->|失败| X["错误原文返回<br/>模型修正或放弃"]
    B -->|通过| C["dry_run<br/>变更/发送预览"]
    C --> D["你确认"]
    D -->|否| X
    D -->|是| E["apply<br/>落库或发送"]
    E --> F["审计日志"]
```

- **validate**：`route_apply` 带 `workflow` 时先打 `POST /v1/admin/workflow/validate`，失败就 400 原文返回、不落库；`channel_apply` 的 `config` 由插件 `config_schema` 把关。
- **dry_run**：读现状、算变更预览（`action` 是 create 还是 update、`before` 现状快照）；`notify_send` 的干跑是一次完整的入队预演，但零写入。
- **apply**：落库或发送。`route_apply` 立即影响**后续**投递；已在途的运行不受影响，因为一次运行用的是入队时固化的 DSL 快照。

::: warning 不同工具的 dry_run 缺省值不一样
`notify_send` 的 `dry_run` **缺省 `true`**（只预览、零写入），必须显式传 `false` 才发送；`route_apply` / `channel_apply` 的 `dry_run` **缺省 `false`**（直接落库）。所以对助手的要求是：改配置前先显式传 `dry_run: true`，拿到预览、你点头后再去掉它。
:::

## 为什么凭证不进上下文

模型的上下文会离开你的机器：它进客户端日志、进模型供应商的请求体、进聊天记录。凭证一旦进去，就等于交给了第三方。

实现上有四条约束（以及一条当前边界）：

- **MCP 的 API Key 只进 `Authorization` 头**：进程不打印、工具不返回，连错误串里也不带。
- **试发报告与错误文本脱敏**：请求头、URL 里的凭证类字段打码成 `***` 再返回。
- **LLM 的 API Key 落设置表**：`GET /v1/admin/settings` 打码显示（保留末 4 位），打码值写回不会覆盖真实值。
- **模型只拿到它需要的**：生成工作流的 prompt 里是描述、节点目录、规则知识与渠道 id/名称，没有渠道凭证。
- **当前边界**：`channel_list` / `channel_get` 会把渠道 `config` 原样返回，管理面还没有做字段级打码。所以给 AI 的 Key 要按最小权限签发，也不要让公网托管的助手去读生产渠道配置。

## 现在能做什么

| 能力 | 入口 | 说明 | 状态 |
|---|---|---|---|
| 读平台状态 | MCP 的 13 个读工具 | 路由、渠道、消息、运行、插件、指标、日志、审计 | 已实现 |
| 改路由与渠道 | `route_apply`、`channel_apply` | 含 `workflow` 字段，走三步走 | 已实现 |
| 发送与重放 | `notify_send`、`message_replay`、`channel_test` | 真实发送类操作，多为高危 | 已实现 |
| 排障 | `message_get`、`run_get`、`log_query`、`metrics_summary` | 消息逐渠道投递、节点级输出 | 已实现 |
| 插件 | `plugin_install`、`plugin_dev_guide`、`plugin_scaffold` | 市场安装 + 教程与骨架生成 | 已实现（上传除外，见下） |
| 生成工作流 | 控制台「AI 生成」、`POST /v1/admin/workflows/generate` | 规则模板兜底，可选 LLM | 已实现 |
| 引擎内联 AI 节点 | `ai.summarize` / `ai.translate` / `ai.classify` / `ai.generate` | 在流程里直接调模型 | **规划中** |

## 不能做什么

- **`ai.*` 节点尚未实现**。四个节点（摘要、翻译、分类、生成）只在路线图里；写进 DSL 会被 `flow.Validate` 拒绝，报错形如 `节点类型 ai.summarize 未实现（M4c/后续）`。本文档的 AI 三页都不会示范它们。
- **没有 `pipeline_*` 工具**。写工作流用 `route_apply` 的 `workflow` 字段，校验走 `POST /v1/admin/workflow/validate`。
- **`plugin_upload` 是占位**。`.heraldplugin` 是二进制包，不适合文本协议上传，只能走管理台。
- **没有任意 SQL、shell、文件读写**。工具面就是管理面，别指望它顺手帮你改服务器。
- **不替你做价值判断**。它可以告诉你"这条规则会在夜间也发短信"，但要不要夜间发，是你的事。
- **生态还在早期**。MCP 客户端对 Streamable HTTP、工具 schema 的支持程度不一；`ai.*` 节点、插件市场的部分能力仍在完善中。

## 两条入口怎么选

| 你想做的事 | MCP | 自然语言生成 |
|---|---|---|
| 改已有路由/渠道、查消息与日志、排障 | 是 | 否 |
| 从零得到一张工作流图 | 可以先读渠道，再交给生成 | 是 |
| 按时间段核对发送与审计 | `message_list` + `audit_list` | 否 |

两者可以连起来：生成端点返回的 DSL 文档，可以直接作为 `route_apply` 的 `workflow` 参数，一条链路走完「生成 → 校验 → 干跑 → 落库」。

## 三条典型用法

### 1. 让 AI 改一条路由

"给 `ops-alert` 加上短信渠道 `ch-sms`，先干跑给我看。"

助手会 `route_get` 读现状 → `route_apply` 传 `dry_run: true` 拿到 `preview` → 你确认后才真正落库。完整对话见 [MCP Server 接入](/ai/mcp#一次真实对话)。

### 2. 让 AI 查一次故障

"昨天 `payment` 路由为什么有三条失败？"

助手用 `message_list` 找失败消息、`message_get` 看逐渠道投递与重试、`run_get` 看节点级输出、`log_query` 看系统日志，最后给结论。排障方法论见 [排障：干跑、运行记录与死信](/tutorials/observability)。

### 3. 让 AI 生成一条工作流

"P1 告警发钉钉，5 分钟没人确认就升级到短信；P2 只发邮件。"

在控制台「AI 生成」里输入这句话，规则模板或 LLM 产出 DSL，校验与干跑通过后进画布，你核对渠道再保存。见 [用自然语言生成工作流](/ai/generation)，完整案例见 [让 AI 帮你分级与选渠道](/tutorials/ai-triage)。

## 边界与坑

| 坑 | 表现 | 怎么办 |
|---|---|---|
| `dry_run` 缺省值相反 | 以为在预览，其实已落库 | 改配置显式传 `dry_run: true` |
| 路由更新是整行覆盖 | 只改渠道，`workflow` 被清空 | 先 `route_get`，把 `workflow` 原样带回 |
| 渠道更新是整行覆盖 | `config` 少一个字段，凭证被清 | 先 `channel_get`，基于完整 `config` 修改 |
| 生成闸门不查渠道存在性 | `ch-1` 占位能过闸，保存时 400 | 保存前把占位渠道换成真实 id |
| 改配置影响后续投递 | 新通知立刻走新配置 | 先干跑，必要时先禁用再改 |
| 内置端点被关 | `POST /mcp` 返回 503 | 设置里 `mcp_enabled` 改回 `true`，热生效 |

## 下一步

- 接一个 MCP 客户端：[MCP Server 接入](/ai/mcp)
- 接一个大模型生成工作流：[用自然语言生成工作流](/ai/generation)
- 先理解 DSL 再让 AI 改它：[工作流总览](/workflow/)
- 完整端点与错误码：[API 参考](/api/reference)
