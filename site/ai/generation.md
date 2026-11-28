---
title: 用自然语言生成工作流
description: 描述需求，规则模板或 LLM 产出工作流 DSL，经校验与干跑后由你确认保存；含 DeepSeek、Ollama、OpenAI 兼容三类接入与生成端点用法。
---

# 用自然语言生成工作流

> 读完你能在 3 分钟里接上 DeepSeek 或本地 Ollama，用一句话生成工作流，并知道生成结果要核对哪几项才敢保存。

## 生成链路：两条通路，一道闸门

「AI 生成」是两段式设计。规则模板是底，LLM 是加速器，两条通路的产出都必过同一道安全闸。

| 通路 | 触发条件 | 特点 | 产出校验 |
|---|---|---|---|
| **规则模板生成** | 默认；或未配置大模型 | 12 条意图规则 + 预设模板，确定性、零依赖、秒出 | `flow.Validate` + 沙箱干跑 |
| **AI 模型生成** | 已配置 `llm_base_url` + `llm_model`，且在弹层勾选「使用 LLM」 | OpenAI 兼容 `chat/completions` 的智能体回路：全量规则知识 + 内置工具自查（最多 8 轮），自由描述 → DSL | 同上，出口必过 |

两条通路的细节：

- **规则模板**：关键词/模式匹配命中意图（MQTT 转发、定时免打扰、条件分级、失败兜底、广播、备选链、循环逐人、摘要广播、夜间升级、重试、站内信、单发兜底），用预设模板填参数。同一句描述永远得到同一张图。
- **AI 模型**：把描述、节点目录（13 种已实现节点的 `with` 字段表、边标签规则、表达式环境、硬约束）与 few-shot 示例发给模型。模型可调用 4 个**内部工具**自查 —— `validate_workflow`、`dry_run_workflow`、`list_channels`、`list_nodes`。工具结果回填后继续对话，最多 8 轮。
- **这些内部工具不是 MCP 工具**：它们只存在于生成器的智能体回路里，不会出现在 `tools/list`。
- **不支持 tool-calling 的本地模型**：自动回退到单发路径（一次生成 → 失败重试一次），行为与旧版一致。
- **安全闸**：`flow.Validate` 做结构校验，沙箱干跑用假插件 + 样例输入推演，要求没有失败节点。不过闸就报错，**绝不落画布**。工具只是帮模型自查，出口校验不放水：模型无视工具结果时不再重试，直接失败。
- **界面不撒谎**：弹层顶部有模式徽标，`规则模板生成`（灰）或 `AI 模型 · <model>`（亮），notes 里带「生成依据」。

## 三步接入（设置 → AI 模型）

1. 打开管理台**设置**页的 **AI 模型** 卡。
2. 点一键预置，或手填 Base URL 与模型名（下表为内置预置）。
3. 填 API Key（本地模型可留空）→ 点**测试连接**看延迟 → **保存**。保存即热生效，工作流编辑器的「AI 生成」弹层随即亮起 `AI 模型 · <model>` 徽标。

| 预置 | Base URL | 模型名 | Key |
|---|---|---|---|
| DeepSeek | `https://api.deepseek.com` | `deepseek-flash` | 需要（云端） |
| Ollama（本地） | `http://127.0.0.1:11434/v1` | `qwen2.5:14b` | 不需要 |
| OpenAI 兼容自定义 | 自填（一般含 `/v1`） | 自填 | 视服务而定 |

配置落在三个设置键上：`llm_base_url`、`llm_model`、`llm_api_key`；生成回路的总预算另由 `llm_timeout_seconds` 控制（缺省 300 秒，可通过设置接口调整；单次请求可用完整剩余预算）。

## 三个供应商

### DeepSeek（云端，约 3 分钟）

1. 打开 [platform.deepseek.com](https://platform.deepseek.com/) 注册并登录，进入 **API Keys** → **创建 API Key**，复制 `sk-…`（只显示一次）。
2. 设置 → AI 模型，点预置 **DeepSeek**：Base 填 `https://api.deepseek.com`，模型填 `deepseek-flash`，或者其他你想使用的模型。
3. 粘贴 API Key。
4. 点**测试连接**，应返回"连接成功 · deepseek-flash · …ms"。
5. 点**保存**。计费与限流以 DeepSeek 平台为准；也可以换 `deepseek-reasoner`，但思考型模型更慢，可能吃满生成预算。

### Ollama（本地，免 Key）

1. 安装 Ollama：Linux / macOS 用 `curl -fsSL https://ollama.com/install.sh | sh`，Windows 从 [ollama.com](https://ollama.com/download) 下载安装包。
2. 拉模型：`ollama pull qwen2.5:14b`（显存不够换 `qwen2.5:7b` 或 `llama3.1:8b`）。
3. 确认服务在 `127.0.0.1:11434` 监听（桌面版常驻；命令行用 `ollama serve`）。
4. 设置 → AI 模型，点预置 **Ollama（本地）**，Key 留空。
5. **测试连接** → **保存**。模型名以 `ollama list` 为准。
6. Herald 跑在容器里时，Base 要改成能访问宿主机的地址，如 `http://host.docker.internal:11434/v1`。

### OpenAI 兼容（vLLM / LM Studio / One-API）

1. 部署服务并确认它实现了 `POST /v1/chat/completions`（vLLM、LM Studio、One-API、New-API 都满足）。
2. 记下 Base URL，一般含 `/v1`，如 `http://10.0.0.5:8000/v1`。
3. 模型名以服务的模型列表为准（LM Studio 在界面里能看到，vLLM 用启动时指定的名字）。
4. 需要鉴权的服务填 API Key；本地推理服务一般留空。
5. **测试连接** → **保存**。
6. 注意拼接规则：Base 末尾没有 `/chat/completions` 时会自动追加；已经带了该后缀就原样使用。

## 生成端点用法

两个端点，契约相同（同步返回 vs SSE 推送）：

| 端点 | 用途 | 响应 |
|---|---|---|
| `POST /v1/admin/workflows/generate` | 同步生成 | `{"source","workflow","notes"}` |
| `POST /v1/admin/workflows/generate/stream` | 流式生成 | SSE：`progress` 事件 + 一条 `result` 或 `error` |

请求体只有三个字段：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `description` | string | 是 | 自然语言描述，空则 400 |
| `route_id` | string | 否 | 绑定路由后按它的 `channel_ids` 填充渠道槽位 |
| `use_llm` | boolean | 否 | 缺省 false；未配置 LLM 时传 true 会降级为规则引擎并在 notes 说明 |

```bash
export BASE=http://127.0.0.1:8080
export TOKEN=your-api-key

curl -s -X POST "$BASE/v1/admin/workflows/generate" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "description": "P1 告警先发钉钉，5 分钟没确认就升级到短信；P2 只发邮件",
    "route_id": "ops-alert",
    "use_llm": true
  }'
```

成功响应（结构示例，workflow 内容截短为一个 send 节点）：

```json
{
  "source": "llm",
  "workflow": {
    "apiVersion": "herald/v1alpha1",
    "kind": "Pipeline",
    "metadata": { "name": "P1 告警升级" },
    "spec": {
      "trigger": { "type": "api" },
      "nodes": [
        {
          "id": "s1",
          "type": "send",
          "name": "发送到钉钉",
          "with": { "channel": "ch-dingtalk", "await": true }
        }
      ],
      "edges": []
    }
  },
  "notes": ["生成依据：LLM 后端（model: deepseek-chat）产出"]
}
```

流式版本用 `curl -N` 读 SSE（沿用上面的 `$BASE` 与 `$TOKEN`），`progress` 事件会带 `step` / `thinking` / `tool` / `validate` 等阶段，最后一次 `result` 与同步响应体相同；生成失败则收到 `error` 事件与状态码。

```bash
curl -N -X POST "$BASE/v1/admin/workflows/generate/stream" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"description":"失败就重试三次，还不行发邮件兜底","use_llm":true}'
```

错误约定：`description` 为空 → 400；LLM 调用失败或产出过不了校验 → 502；未鉴权 → 401。**生成端点不落库**，它只返回文档，保存是下一步的事。

### 测试连接

```bash
curl -s -X POST "$BASE/v1/admin/llm/test" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"base_url":"https://api.deepseek.com","api_key":"your-key","model":"deepseek-chat"}'
```

响应 `{"ok":true,"model":"deepseek-chat","latency_ms":123}`。连不上或鉴权失败返回 200 但 `ok:false`，`error` 说明原因；未配置 `base_url` / `model` 返回 400。请求体可以整体省略——省略即测已保存的设置；`api_key` 留空或传打码值表示沿用已保存的 Key。它只测连通性（10 秒超时），不做 DSL 校验。

## 生成结果的审核清单

自动闸门能拦结构和语义，拦不住"业务上不对"。保存前逐项过一遍：

1. **DSL 结构**：`apiVersion` 为 `herald/v1alpha1`、`kind` 为 `Pipeline`，节点 id 不重复，`trigger.type` 是你要的 `api` / `schedule` / `mqtt`（`webhook` / `event` 能过校验但尚未接线，别用）。
2. **渠道是否真实存在**：闸门只检查 `send.with.channel` 非空，**不查渠道是否存在**，所以 `ch-1` 这类占位能过闸。保存或 `route_apply` 落库时管理面才会校验，报 `渠道 ch-1 不存在`。先在「渠道」页核对 id。
3. **边标签**：`condition` 只能走 `true` / `false` / `error`；`switch` 走 case 键 / `default` / `error`；`loop` 走 `body` / `done` / `error`；其余节点只能空标签或 `error`，且 `error` 边的目标必须是 `error-handler`。
4. **表达式与模板**：`with.expr` 用 expr-lang 语法，字段来自 `payload` / `variables` / `params` / `priority` / `target` / `nodes`（`loop` 内另有 `item` 与 `index`）；模板里引用的节点输出必须在该节点上游。
5. **干跑预览**：生成器内部的干跑只作为闸门，返回体里**没有逐节点预览**。想看预览，保存后调 `POST /v1/admin/routes/{id}/dry-run`，或在控制台点干跑。
6. **意图是否走对**：看 `source` 与 `notes`。`source` 是 `rules` 说明命中了规则模板（确定性），是 `llm` 说明模型产出；notes 里的「生成依据」告诉你它凭什么这么生成。

## 安全提示

- **不要把密钥写进描述**。描述会作为 prompt 发给 `llm_base_url` 指向的服务；密钥只属于设置表。
- **描述只发给你配置的端点**。生成与测试请求只指向 `llm_base_url` 的 `/chat/completions`，不经过第三方中转；内网/本地模型（Ollama）不出公网。
- **请求只带必要信息**：描述、节点目录、渠道 id 与名称，不带渠道凭证。
- **生成内容不进审计明文**：审计只记录动作与对象 id（如 `route.create` + 路由 id），不存工作流正文；但工作流本身会作为路由配置入库，别在描述里写手机号、邮箱等个人信息。
- **公网端点用 `https://`**，管理台与 API 的鉴权见 [安全模型](/architecture/security)。

## 可信度与失败处理

| | 规则模板生成 | AI 模型生成 |
|---|---|---|
| 确定性 | 同描述 → 同模板 | 同描述可能生成不同的图 |
| DSL 校验 | 必过 `flow.Validate` + 干跑 | 必过 `flow.Validate` + 干跑 |
| 失败处理 | 意图未命中走「单发」兜底模板 | 回路内工具自查；出口失败：已自查则直接报错，未自查则回传错误重试一次，仍失败报错、不落画布 |
| 适用 | 常见意图、要可复现 | 描述复杂、要一次成型再手改 |

常见失败与处理：

- **`context deadline exceeded` / `Client.Timeout`**：生成超时。回路总预算缺省 300 秒，单次请求可用完整剩余预算（不再有 60s 请求级上限）；换更快的模型，或到「设置 → AI 模型 → 生成超时」调大 `llm_timeout_seconds`（秒，如 600）。
- **HTTP 401**：Key 错或过期。确认贴的是 API Keys 页创建的 `sk-…`，不是登录密码。
- **HTTP 404 / model not found**：模型名与服务不匹配。用服务的模型列表核对，Ollama 用 `ollama list`。
- **测试连接超时（10 秒）**：Base 不可达。先 `curl {base_url}/chat/completions` 确认服务在跑、端口对、防火墙放行。
- **想退回规则模板**：弹层里取消勾选「使用 LLM」，或清空设置里的 Base / 模型。

## 与手写 DSL、画布编辑的关系

三种入口读写同一份 DSL：

- **画布**：生成结果进入编辑器后可以自由拖改，保存即落地。
- **REST / `route_apply`**：生成端点返回的是完整文档 `{apiVersion,kind,metadata,spec}`；`route_apply` 的 `workflow` 字段既接受裸 spec，也接受这种文档包裹（解码时自动取 `spec`），所以可以一条链路走完「生成 → 校验 → 干跑 → 落库」。
- **手写 DSL**：生成只是起点，不是契约。想手写就用 `POST /v1/admin/workflow/validate` 先校验，再 `PUT /v1/admin/routes/{id}`。字段语义见 [工作流总览](/workflow/)，节点细节见 [节点一览](/workflow/nodes/)。

::: tip 生成不是保存
生成端点零写入。哪怕 `use_llm:true` 且校验通过，也只是把文档返回给你；保存要显式调 `route_apply` 或 `PUT /v1/admin/routes/{id}`。看到 `changed: true`（`route_apply`）或 2xx 响应，再谈生效。
:::

## 下一步

- 先接 MCP，让 AI 直接读路由与渠道再生成：[MCP Server 接入](/ai/mcp)
- 完整的分级与选渠道案例：[让 AI 帮你分级与选渠道](/tutorials/ai-triage)
- 生成结果怎么验：[排障：干跑、运行记录与死信](/tutorials/observability)
- 表达式与数据流：[表达式与数据流](/workflow/expressions)
