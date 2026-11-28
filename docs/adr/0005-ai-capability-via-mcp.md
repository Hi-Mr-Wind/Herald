# ADR-0005: AI 能力 = MCP Server

| | |
|---|---|
| 状态 | 已接受 |
| 日期 | 2026-11-25 |

## 背景

平台要"AI 化"。候选方向：内嵌 LLM 节点（工作流内）、NL 生成工作流（编辑器层）、
AI 助手直接操作平台（配置路由/分析日志）。需要确定对外的 AI 接口形态。

## 决策

**平台以 MCP（Model Context Protocol）Server 提供 AI 操作面**：

- 工具面：工作流编辑（pipeline_apply/validate/dry_run）、路由与渠道配置
  （route/channel apply、test）、日志与指标分析（log_query/metrics/dlq 重放）、插件管理；
- MCP 是管理面 API 的**薄适配**，不另起业务逻辑；
- 写操作流程固定：`validate → dry_run → apply`，全部审计留痕，凭证永不返回；
- NL 生成工作流走同一通路：LLM 产出 Pipeline DSL JSON → 校验 → 干跑 → 用户确认
  （DSL 是 AI 与平台之间的唯一协议，见 pipeline-dsl §11）。

工作流内的 AI 节点（summarize/translate/classify/generate）是另一维度
（M4c），与本 ADR 的"AI 操作平台"互补：节点必须带 fallback 与成本上限。

## 后果

- 任何 MCP 兼容的 AI 助手（IDE、Agent、聊天机器人）都能运维平台；
- 安全边界清晰：MCP 暴露的就是受审计的管理面 API，无额外攻击面；
- 代价：MCP 工具设计要克制（薄适配），避免把内部 API 未经设计地全量暴露。

## 备选方案

- 专有 AI 网关/自研 Agent 协议（rejected）：生态小，重复造轮子；
- 只做可视化不做 AI 接口（rejected）：NL/Agent 操作是明确需求。
