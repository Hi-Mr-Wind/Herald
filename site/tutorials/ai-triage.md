---
title: 让 AI 帮你分级与选渠道
description: 三条今天就能落地的路径——用 MCP 让 AI 运维平台、用自然语言生成工作流、让外部 AI 先分级再按 priority 分流。
---

# 让 AI 帮你分级与选渠道

> 目标：把 AI 放进通知决策链，但不把可靠性押在模型上——三条今天就能跑的路径，以及每条路径的边界。
> 前置条件：Herald 已启动，`$BASE` / `$TOKEN` 就绪，至少有一个可用渠道；试 MCP 前先签一个 API Key。

## 1. 能力边界：有与没有

| 能力 | 状态 | 说明 |
|---|---|---|
| MCP Server | **已实现** | 主服务内置 `/mcp`（Streamable HTTP），另有 stdio 二进制 `cmd/herald-mcp`；工具面 = 管理面 REST 的薄适配 |
| 自然语言生成工作流 | **已实现** | `POST /v1/admin/workflows/generate`（及 `/stream`）：规则模板兜底 + 可选 LLM，产物必过 `flow.Validate` + 干跑 |
| 工作流内联 `ai.*` 节点 | **未实现** | `ai.summarize` / `ai.translate` / `ai.classify` / `ai.generate` 会被 Validate 拒绝 |
| `subflow` / `wait-ack` | **未实现** | 同上 |

所以「AI 参与流程」当前只有两种真实形态：**外部 AI 通过 MCP / REST 操作平台**，或**先用 condition/switch 按 AI 给出的优先级分流**。下面三条路径分别对应它们。

## 2. 路径 A：让 AI 通过 MCP 运维

### 2.1 签一个专用 API Key

```bash
curl -sS -X POST "$BASE/v1/admin/api-keys" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"ai-ops"}'
# → 201 {"id":"key_…","name":"ai-ops","key_prefix":"pk_…","key":"pk_…（明文只出现这一次）"}
```

MCP 不做自己的权限系统：**这个 Key 在管理面能做什么，AI 就能做什么**。给 AI 单签一个、随用随吊销（`DELETE /v1/admin/api-keys/{id}`），别复用人账号的会话 token。

### 2.2 客户端配置

HTTP 端点最省事（不用另起进程，鉴权走 header）：

```json
{
  "mcpServers": {
    "Herald": {
      "url": "http://127.0.0.1:8080/mcp",
      "headers": { "Authorization": "Bearer pk_xxxxxxxx" }
    }
  }
}
```

stdio 形态（Claude Desktop / IDE Agent 直接拉起子进程）：

```json
{
  "mcpServers": {
    "Herald": {
      "command": "E:\\codes\\herald\\bin\\herald-mcp.exe",
      "env": { "HERALD_API_BASE": "http://127.0.0.1:8080", "HERALD_API_KEY": "pk_xxxxxxxx" }
    }
  }
}
```

两种形态共享同一套工具：`route_list` / `route_get` / `channel_list` / `channel_get` / `message_list` / `message_get` / `run_list` / `run_get` / `plugin_list` / `plugin_get_config` / `metrics_summary` / `log_query` / `audit_list` / `notify_send` / `route_apply` / `channel_apply` / `channel_test` / `plugin_install` / `plugin_upload`（占位，二进制包走管理台上传）/ `message_replay` / `plugin_dev_guide` / `plugin_scaffold`。**没有 `pipeline_*` 工具**——工作流走 `route_apply` 的 `workflow` 参数。

### 2.3 一次典型对话（工具名与参数是真实契约，措辞因模型而异）

> 你：把 `r-alert` 改成「紧急走短信、其余走钉钉」。
> AI：先 `route_get {"id":"r-alert"}` 看现状 → 调 `route_apply`（带 `workflow` 与 `dry_run: true`）→ 把预览贴给你 → 你确认后它再以 `dry_run: false` 落库 → 用 `run_list` / `run_get` 验证。

把这一步直接打出来（body 写文件，免得在 shell 里和单引号打架）：

```json
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"route_apply","arguments":{
  "id":"r-alert","name":"告警分流","channel_ids":["ch-sms","ch-dingtalk"],
  "workflow":{"trigger":{"type":"api"},"nodes":[
      {"id":"c1","type":"condition","with":{"expr":"priority == 'urgent'"}},
      {"id":"s-sms","type":"send","with":{"channel":"ch-sms"}},
      {"id":"s-im","type":"send","with":{"channel":"ch-dingtalk"}},
      {"id":"eh","type":"error-handler"}],
    "edges":[{"from":"c1","to":"s-sms","when":"true"},{"from":"c1","to":"s-im","when":"false"},
             {"from":"s-sms","to":"eh","when":"error"},{"from":"s-im","to":"eh","when":"error"}]},
  "dry_run":true}}}
```

```bash
curl -sS -X POST "$BASE/mcp" \
  -H "Authorization: Bearer pk_xxxxxxxx" -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" -d @mcp-call.json
```

`dry_run: true` 时工具返回（内容是一段 JSON 文本）：

```json
{"changed": false, "dry_run": true, "summary": "校验通过，变更预览如下（未写入）",
 "preview": {"action": "update", "id": "r-alert", "name": "告警分流",
             "channel_ids": ["ch-sms", "ch-dingtalk"], "has_workflow": true, "enabled": true}}
```

::: danger 两个 dry_run 缺省值不一样
`notify_send` 的 `dry_run` **缺省 `true`**（只预览不发）；但 `route_apply` / `channel_apply` 的 `dry_run` **缺省 `false`**——不传就是真落库。让 AI 改路由时，明确要求它先用 `dry_run: true`，这是唯一可靠的人工闸门。
:::

`route_apply` 的内部顺序是固定的：`workflow` 非空先打 `POST /v1/admin/workflow/validate`（400 原文透传、不写入）→ 读现状 → 预览 → `POST/PUT`。所有写操作都会进审计，`audit_list` 能查出「哪个 Key 在什么时候改了什么」。

## 3. 路径 B：用自然语言生成工作流

```bash
curl -sS -X POST "$BASE/v1/admin/workflows/generate" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"description":"紧急告警先发短信，10 分钟没确认再发钉钉，最多三轮","route_id":"r-escalate","use_llm":true}' \
  -o gen.json

cat gen.json
```

响应是 DSL 文档加生成依据：

```json
{
  "source": "llm",
  "workflow": {
    "trigger": { "type": "api" },
    "nodes": [
      { "id": "s1", "type": "send", "with": { "channel": "ch-sms" } }
    ],
    "edges": []
  },
  "notes": ["LLM 后端（model: deepseek-chat）产出", "其余提示见 notes"]
}
```

- `source` 是 `llm` 或 `rules`：没配大模型、或 `use_llm` 为 false 时走本地 12 条意图规则，**确定性**（同一描述同一张图）；LLM 通路非确定性。
- 描述为空 → `400 description 不能为空`；LLM 调用失败或产物过不了闸 → `502`（错误文本里带原因）。
- `/v1/admin/workflows/generate/stream` 是同一契约的 SSE 版：`event: progress` 推进度（模型轮次、工具自查、校验结论），最后 `event: result` 或 `event: error` 收尾。

**安全链是硬的**：LLM 产出 → `flow.Validate` → 干跑 → 你确认 → 保存。模型可以在回路里自己调 `validate_workflow` / `dry_run_workflow` 自查，但出口校验不放水——不过闸的结果不会出现在画布上。

落地两条路，任选：

```bash
# 有 jq：直接拼请求体
jq -c '{workflow: .workflow}' gen.json > gen-validate.json
curl -sS -X POST "$BASE/v1/admin/workflow/validate" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" -d @gen-validate.json
```

没有 jq 就走画布：`/workflow` 页 → 「导入 / 导出 JSON」→ 粘贴 `gen.json` 里的 `workflow` → **导入** → **校验** → **干跑** → **保存**。画布上的改动保存即落地，和手写的工作流没有区别。

::: warning 生成的渠道是占位符
生成器在没有绑定路由渠道上下文时会用 `ch-N` 占位。保存前一处处核对 `send.with.channel` 是否指向真实渠道——渠道不存在时干跑就会失败。
:::

## 4. 路径 C：外部 AI 先分级，再带 priority 调 notify

这是最稳的一条：模型只做「文本 → 标签」，投递完全由引擎按标签执行。让 AI 输出结构化结果，比如：

```json
{ "priority": "urgent", "ai_level": "P0", "reason": "核心支付链路错误率 > 10%" }
```

业务侧拿 `priority` 调 `notify`，把分级结论放进 `payload` 供工作流分流：

```bash
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-triage","idempotency_key":"ai-20261128-42","priority":"urgent",
       "payload":{"title":"支付成功率跌破 90%","ai_level":"P0","reason":"核心链路错误率 > 10%"}}'
```

工作流用 `switch` 按 `ai_level` 分流，`default` 兜底，`error-handler` 收口：

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "sw", "type": "switch", "with": { "expr": "payload.ai_level" } },
    { "id": "s-sms", "type": "send", "with": { "channel": "ch-sms" } },
    { "id": "s-im", "type": "send", "with": { "channel": "ch-dingtalk" } },
    { "id": "s-mail", "type": "send", "with": { "channel": "ch-email" } },
    { "id": "eh", "type": "error-handler" }
  ],
  "edges": [
    { "from": "sw", "to": "s-sms", "when": "P0" },
    { "from": "sw", "to": "s-im", "when": "P1" },
    { "from": "sw", "to": "s-mail", "when": "default" },
    { "from": "s-sms", "to": "eh", "when": "error" },
    { "from": "s-im", "to": "eh", "when": "error" },
    { "from": "s-mail", "to": "eh", "when": "error" }
  ]
}
```

::: warning send 的 template 只管节点输出
`send.with.template` 的渲染结果只写进节点输出的 `text`（用于运行记录与预览），**不改变实际发出的内容**——出站内容是消息里的 payload。要改写它，用 [script 的 apply](/workflow/nodes/script) 或直接在 `notify` 的 `payload` 里给。
:::

`switch` 的出边标签就是 case 键：标签与 `expr` 的求值结果（字符串）相等的那条被激活；没有任何 case 命中时才走 `default`。`payload.ai_level` 缺失时求值为空串，自然落到 `default`——**模型抽风也不会丢消息**，这是这条路径值得推荐的原因。三个 `send` 都直接发 payload（钉钉取 `content`，缺省回退 `title`）；要按级别改文案，就在 `s-sms` 前加一个 `script` 节点用 `apply` 改写 `payload.content`。

改完记得把 `spec` 包进完整文档或用裸 spec 都行，校验与保存同第一篇：[写出第一个工作流](/tutorials/workflow-basics)。

## 5. 不要写 `ai.*` 节点

```json
{ "id": "a1", "type": "ai.classify", "with": { "input": "payload.content", "labels": ["P0","P1"] } }
```

保存或校验会直接 `400`：`节点类型 ai.classify 未实现（M4c/后续）: 节点 "a1"`。`subflow` 与 `wait-ack` 同理。AI 节点是路线图上的事，文档里可以规划，DSL 里不能写。

## 如果卡住了

- MCP 连不上：`GET /v1/admin/settings` 里的 `mcp_enabled` 是否为 `true`；`503 {"error":"MCP 端点已在设置中禁用"}` 就是它被关了（改设置热生效）。
- MCP 返回 401：API Key 拼错或被吊销；重新签一个，别把 `key_prefix` 当 Key 用。
- `route_apply` 返回 400：错误原文来自 `POST /v1/admin/workflow/validate`，照着改 DSL（边标签、error 边目标最常见）。
- 生成返回 502：LLM 调用失败或产物过不了校验；换 `deepseek-chat`、缩短描述，或关掉「使用 LLM」走规则模板。
- 生成结果渠道是 `ch-1` 这种：那是占位符，替换成真实渠道 ID 再保存。
- 分级后走错分支：查运行详情的 `run.input.payload.ai_level` 与 `sw` 节点的 `output.value`。

延伸阅读：[MCP Server 接入](/ai/mcp)、[用自然语言生成工作流](/ai/generation)、[switch 节点](/workflow/nodes/switch)、[完整 API 参考](/api/reference)。
