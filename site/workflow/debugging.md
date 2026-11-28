---
title: 运维与调试
description: 工作流的四层排障手段：静态校验、干跑预览、真实运行记录、死信与指标日志。
---

# 运维与调试

> 工作流出错时，不要靠猜。按"校验 → 干跑 → 运行记录 → 全局信号"的顺序看，四步之内基本都能定位。

## 1. 静态校验：只编译，不执行

```bash
curl -X POST "$BASE/v1/admin/workflow/validate" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"workflow": { "nodes": [], "edges": [] }}'
```

它能拦下：

| 类别 | 例子 |
|---|---|
| schema | 节点缺 `with`、`with` 不是合法 JSON、未知节点类型 |
| 图结构 | 孤岛节点、非法边标签、`loop.body` 引用不存在的成员、顶层环 |
| 表达式 | 语法错误（编译期检查） |
| 静态语义 | `send` 引用的渠道不存在、`error` 边指向非 `error-handler` |
| 护栏 | `maxLoopIterations` / `deadline` 超出部署上限 |

::: warning 校验不检查"运行期才成立"的事
表达式里引用了不存在的字段、渠道在运行中被停用、`over` 的结果不是列表——这些只有跑起来才知道。用干跑。
:::

## 2. 干跑：跑一遍，但什么都不写

```bash
curl -X POST "$BASE/v1/admin/routes/ops-alert/dry-run" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{
    "payload": { "title": "测试", "severity": "P1" },
    "targets": [{ "kind": "phone", "id": "13800000000" }],
    "node_overrides": {
      "s_sms": { "mode": "fail", "error": "模拟短信网关超时" }
    }
  }'
```

响应是**每个节点的预览**：

```json
{
  "nodes": [
    { "id": "c1", "type": "condition", "status": "succeeded", "output_preview": "{\"result\":true}" },
    { "id": "s_sms", "type": "send", "status": "failed", "error": "模拟短信网关超时", "simulated": "fail" },
    { "id": "h1", "type": "error-handler", "status": "succeeded", "output_preview": "{\"error\":\"…\",\"failed_node\":\"s_sms\"}" }
  ]
}
```

几个用法：

- **`would_send`**：`send` 节点会列出"将投递的渠道 ID"，用来确认路由有没有选对渠道；
- **`node_overrides`**：把某个节点模拟成 `fail` 或 `success`（可带 `output`），推演错误分支而不需要真的把短信网关弄挂；
- **不写库、不发真实投递**：`delay` 与 `send(await)` 在干跑里虚拟为立即成功。

::: tip 干跑是"零写入"
它不占用去重键、不产生消息、不产生投递记录。可以放心在生产环境对关键路由做预演。
:::

## 3. 运行记录：真实执行到哪一步

```bash
# 这条路由最近的运行（分页：?limit=&offset=，limit 缺省 50、上限 200）
curl -H "Authorization: Bearer $TOKEN" "$BASE/v1/admin/routes/ops-alert/runs"

# 单次运行：每个节点的输入、输出、错误、状态
curl -H "Authorization: Bearer $TOKEN" "$BASE/v1/admin/runs/run_01J…"
```

运行状态：`queued` → `running` → `waiting` → `succeeded` / `failed` / `cancelled`。
节点状态：`pending` / `running` / `waiting` / `succeeded` / `failed` / `skipped`。

排障时按顺序看：

| 现象 | 看什么 |
|---|---|
| 卡住不动 | 运行 `status=waiting` + 某个节点 `waiting`，看它的 `wake_at` 是不是在很远的未来 |
| 某分支没执行 | 该节点 `skipped`，说明入边没被激活——回到上游 `condition`/`switch` 看它走了哪条 |
| 失败 | 失败的节点 `error`，以及 `error-handler` 收到的 `failed_node` |
| 消息发了但内容不对 | 上游 `transform`/`template`/`script` 的 `output`，以及 `send` 节点的 `text` |
| 重复发送 | 循环的 `maxIterations`、`send` 没有配 `await`、或上游重试创建了新运行 |

## 4. 全局信号

| 手段 | 看什么 |
|---|---|
| `GET /v1/admin/dead-letters` | 投递彻底失败的记录；`POST /v1/messages/{id}/replay` 重放 |
| `GET /v1/admin/metrics/summary` · `/metrics` | 投递成功率、重试次数、限流、熔断迁移 |
| `GET /v1/admin/logs` | 结构化日志（按级别过滤），带 `message_id` |
| `GET /v1/admin/audit` | 谁改了哪条路由/渠道/插件 |
| `GET /v1/admin/channels/{id}/health` | 某个渠道的熔断状态与最近结果 |

## 常见的报错与含义

| 报错 | 含义 | 处理 |
|---|---|---|
| `节点 x 缺少 with` | 节点没有参数体 | 补 `with`，即使为空对象也写 `{}` |
| `节点类型 ai.summarize 未实现` | 用了规划中的节点 | 改用外部 AI + `api` 触发，见[AI 能力总览](/ai/) |
| `边 c1→s1 的标签 "yes" 非法` | 标签超出取值域 | `condition` 只认 `true`/`false`/`error` |
| `边 s1→s2 是 error 边，目标必须是 error-handler` | 把 error 边接到了普通节点 | 加一个 `error-handler` 作为落点 |
| `渠道 "ch-x" 不存在` | 渠道 ID 错或已删除 | `GET /v1/admin/channels` 核对；工作流路由会自动并入 `send` 引用的渠道 |
| `循环超过最大迭代次数` | `maxIterations` 或 `limits.maxLoopIterations` 触发 | 检查 `over` 数据量，或按需调高上限 |
| `等待唤醒时间超出运行 deadline` | `delay`/`wait-until` 目标超出 `limits.deadline` | 放大 `deadline`（如 `24h`） |
| `merge 定数未达成` | 成功分支数 < `k` | 看 `error-handler` 里的 `succeeded`/`failed`，评估 `k` 或补一条兜底渠道 |
| `投递 out_… 死信: …` | `send(await)` 等到的是死信 | 看该投递的 `last_error`，修渠道后整条消息重放 |

## 一个固定的排障流程

```mermaid
flowchart TD
    A["保存时报 400"] --> A1["workflow/validate<br/>看图结构与边标签"]
    B["保存成功但不发"] --> B1["dry-run<br/>看 would_send 与节点状态"]
    B1 --> B2["node_overrides 模拟失败<br/>验错误分支"]
    C["发了但结果不对"] --> C1["runs/{id}<br/>逐节点看 output"]
    D["投递失败"] --> D1["messages/{id}<br/>看 deliveries.last_error"]
    D1 --> D2{"可修复?"}
    D2 -->|是| D3["修渠道 → replay"]
    D2 -->|否| D4["看渠道 health 与熔断状态"]
```

## 下一步

- 各种失败场景的做法：[常见模式配方](/workflow/patterns)
- 教程版排障：[排障：干跑、运行记录与死信](/tutorials/observability)
- 可靠性机制：[可靠投递模型](/architecture/delivery)
