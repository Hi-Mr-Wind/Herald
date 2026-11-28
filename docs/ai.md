# Herald AI 生成工作流 · 大模型接入指南

> **本文读者**：想让工作流编辑器「AI 生成」真正调用大模型的用户与平台管理员；
> 读完能用 DeepSeek / Ollama / 任意 OpenAI 兼容端点在 3 分钟内接上，
> 并清楚 API Key 存在哪、请求发到哪、生成结果有多可信。
> 生成器实现在 `internal/gen`（两段式）：规则模板兜底 + 可选 LLM 后端；
> 界面入口是 **设置 → AI 模型** 卡与工作流编辑器的「AI 生成」弹层。

## 1. 生成链路：规则模板与 AI 模型

「AI 生成」是两段式设计，**两条通路的 DSL 都必过同一道安全闸**：

| 通路 | 触发条件 | 特点 | 产出校验 |
| --- | --- | --- | --- |
| 规则模板生成 | 默认；或未配置大模型 | 12 条意图规则 + 预设模板，确定性、零依赖、秒出 | flow.Validate + 干跑 |
| AI 模型生成 | 配置 `llm_base_url` + `llm_model` 且弹层勾选「使用 LLM」 | OpenAI 兼容 chat/completions **智能体回路**：全量规则知识 + 内置工具自查（最多 8 轮），自由描述 → DSL | flow.Validate + 干跑（出口必过，工具自查不放水） |

- **规则模板**：关键词/模式匹配命中意图（MQTT 转发、定时免打扰、条件分级、失败兜底、广播……共 12 条），
  用预设模板 + 参数填充产出 Pipeline DSL —— 同一描述永远得到同一结果。
- **AI 模型（智能体回路）**：把描述 + **全量规则知识**（13 种节点目录：各节点 with 字段表、
  边 when 标签规则、表达式环境、硬约束，提炼自 [specs/pipeline-dsl.md](specs/pipeline-dsl.md)）
  + 3 个 few-shot 发给大模型；模型可调用 4 个**内置工具技能**自查 ——
  `validate_workflow`（结构校验）、`dry_run_workflow`（沙箱干跑推演）、
  `list_channels`（真实渠道列表）、`list_nodes`（节点目录） —— 工具结果回填后继续对话，
  最多 8 轮，模型给出最终文本时提取 DSL JSON。
  不支持 tool-calling 的本地模型**自动回退旧单发路径**（一次生成 → 失败重试一次，行为不变）。
- **安全闸（两条通路相同）**：`flow.Validate` 结构校验 + `dry_run` 语义推演（沙箱假插件、样例输入），
  不过闸即报错、**绝不落画布**。工具只是帮模型自查，**出口校验绝不放水**（工具撒谎也不放行）：
  出口失败时，回路内已用工具自查过 → **不再重试**直接报错（模型无视工具结果，重试无益）；
  未自查过 → 把校验错误回给模型重试一次（沿用"重试一次"上限）。
  **AI 是加速器，不是信任源**——生成结果请在画布核对渠道与表达式后再保存。
- **界面不撒谎**：AI 生成弹层顶部有模式徽标——`规则模板生成`（灰）/ `AI 模型 · <model>`（亮），
  真实反映本次生成走哪条通路；生成结果的 notes 里带「生成依据」。

## 2. 三步接入（设置 → AI 模型）

1. 打开管理台 **设置** 页的 **AI 模型** 卡；
2. 点一键预置填充 Base URL 与模型名：

   | 预置 | Base URL | 模型名 | Key |
   | --- | --- | --- | --- |
   | DeepSeek | `https://api.deepseek.com` | `deepseek-chat` | 需要（云端） |
   | Ollama（本地） | `http://127.0.0.1:11434/v1` | `qwen2.5:14b` | 不需要 |
   | OpenAI 兼容自定义 | 自填 | 自填 | 视服务而定 |

3. 填入 API Key（本地 LLM 可留空）→ 点 **测试连接** 看延迟 → **保存**。
   保存即热生效，工作流编辑器的「AI 生成」弹层随即亮起 `AI 模型 · <model>` 徽标。

### 测试连接端点（POST /v1/admin/llm/test）

「测试连接」按钮调用的端点，也可用 curl 自测：

```bash
curl -X POST http://localhost:8080/v1/admin/llm/test \
  -H "Authorization: Bearer <API_KEY>" \
  -H "Content-Type: application/json" \
  -d '{"base_url":"https://api.deepseek.com","api_key":"sk-…","model":"deepseek-chat"}'
```

- **请求体可选**：字段为空 = 沿用已保存的设置键（未保存的表单值也能直接测）；
  `api_key` 为空或为打码形态（`****`+末 4 位）= 保持已保存的 Key 不覆盖。
- **行为**：向 `{base_url}/chat/completions` 发一个最小 chat 请求
  （`{model, messages:[{role:"user","content":"ping"}], max_tokens:1}`），超时 10s。
  **只测连通性，不做 DSL 校验**（生成链路的校验在 `/v1/admin/workflows/generate`）。
- **响应**：`200 {"ok":true,"model":"deepseek-chat","latency_ms":123}`；
  连不上 / 超时 / 鉴权失败 → `200 {"ok":false,…,"error":"HTTP 401: …"}`；
  未配置（缺 base_url 或 model）→ `400 {"error":"…"}`。

## 3. 供应商逐步教程

### 3.1 DeepSeek（云端，约 3 分钟）

1. 打开 [platform.deepseek.com](https://platform.deepseek.com/) 注册/登录，
   进入 **API Keys** → **创建 API Key**，复制 `sk-…`（只显示一次，妥善保存）；
2. 设置 → AI 模型：点预置 **DeepSeek**（Base `https://api.deepseek.com`，模型 `deepseek-chat`）；
3. 粘贴 API Key → **测试连接**（应返回 `连接成功 · deepseek-chat · …ms`）→ **保存**。

计费与限流以 DeepSeek 平台为准；`llm_model` 也可换 `deepseek-reasoner` 等平台在售模型。

### 3.2 Ollama（本地，免 Key）

1. 一行安装（Linux / macOS；Windows 从 [ollama.com](https://ollama.com/download) 下载安装包）：

   ```bash
   curl -fsSL https://ollama.com/install.sh | sh
   ```

2. 拉取模型并确保服务在跑（桌面版安装后自动常驻；命令行用 `ollama serve`）：

   ```bash
   ollama pull qwen2.5:14b
   ```

3. 设置 → AI 模型：点预置 **Ollama（本地）**（Base `http://127.0.0.1:11434/v1`，模型 `qwen2.5:14b`），
   Key 留空 → **测试连接** → **保存**。

   提示：模型名以 `ollama list` 为准（如 `qwen2.5:7b`、`llama3.1:8b`）；显存不够可换更小的模型。
   Herald 若跑在容器里，Base 需改成能访问宿主机的地址（如 `http://host.docker.internal:11434/v1`）。

### 3.3 OpenAI 兼容自定义（vLLM / LM Studio / One-API / New-API …）

任何实现 OpenAI `chat/completions` 协议的服务都可接入：

1. 点预置 **OpenAI 兼容自定义**，填服务的 Base URL（一般含 `/v1`，如 `http://10.0.0.5:8000/v1`）
   与模型名（以服务的模型列表为准）；
2. 需要鉴权的服务填 API Key（本地推理服务一般留空）；
3. **测试连接** → **保存**。

注意：Base URL 尾部的 `/chat/completions` 会自动拼接（已带该后缀则原样使用）。

## 4. 安全提示

- **API Key 只存设置表**：落库在全局设置键 `llm_api_key`（数据库 settings 表），
  不进配置文件、不进日志；读取（GET /v1/admin/settings）恒打码显示 `****`+末 4 位，
  打码值写回不覆盖真实 Key；**留空保存 = 保持原值不覆盖**（x-secret 语义），显式清除用字段旁的「清除」按钮。
- **请求只发给配置的 base_url**：生成与测试请求只指向你填写的 `llm_base_url`（`/chat/completions`），
  不经过任何第三方中转；描述内容会作为 prompt 发给该端点——内网/本地模型（Ollama）不出公网。
- 公网端点请使用 `https://`；管理台与 API 的鉴权（Bearer API Key）见 [security.md](security.md)。

## 5. 生成可信度说明

| | 规则模板生成 | AI 模型生成 |
| --- | --- | --- |
| 结果确定性 | 确定性：同描述 → 同模板 | 非确定性：同描述可能不同图 |
| DSL 校验 | 必过 flow.Validate + 干跑 | 必过 flow.Validate + 干跑 |
| 失败处理 | 意图未命中走兜底「单发」模板 | 智能体回路内工具自查修正；出口失败：**已自查 → 不再重试直接报错**，未自查 → 回传错误重试一次，仍失败报错、不落画布 |
| 生成依据 | notes 标注命中的意图规则 | notes 标注 `LLM 后端（model: …）产出` |

- 无论哪条通路，落画布前都过 `flow.Validate`（节点类型、边标签、loop 闭合、孤岛/环、表达式可解析）
  与 dry_run 语义推演（沙箱假插件 + 样例输入，要求无失败节点）；
- LLM 通路是 tool-calling 智能体：模型可在回路里调 `validate_workflow` / `dry_run_workflow` 自查、
  `list_channels` 查真实渠道、`list_nodes` 查节点目录（与系统提示同源）；
  **工具结果只是参考，出口校验才是裁决**（工具说好不算好，Check 不过就是不过）；
- 生成结果只是起点：画布上可自由修改，**保存即落地**；
- `send` 节点优先使用**真实渠道**（按描述匹配渠道表，其次用绑定路由的渠道），未匹配到才用 `ch-N` 占位；
  生成完成后请在画布核对，占位渠道在保存时会被渠道存在性校验拦下。

## 6. 常见问题

- **测试连接报 HTTP 401**：Key 不对或过期——重新创建/粘贴 Key 再测。
- **生成/测试报 401 Authentication Fails**：检查 key 是否为**平台密码误贴**（应贴 API Keys 页创建的
  `sk-…`，不是登录密码）、`llm_model` 是否为 `deepseek-chat`（DeepSeek 预置）。
- **生成报 `context deadline exceeded` / `Client.Timeout`（生成超时）**：大 DSL / 思考型模型
  （如 `deepseek-reasoner`）生成耗时长。智能体回路**总预算缺省 300s**（回路内所有请求与工具执行
  共享），单次请求可用完整剩余预算（不再有 60s 请求级上限）。仍超时就到
  **设置 → AI 模型 → 生成超时**调大 `llm_timeout_seconds`（如 600），或换更快的模型（如 `deepseek-chat`）。
- **测试连接报超时（10s）**：Base 不可达（服务没起 / 端口错 / 防火墙）——本地先 `curl` 一下
  `{base_url}/chat/completions` 看通不通；Ollama 确认 `ollama serve` 在跑。
- **HTTP 404 / model not found**：模型名与服务不匹配——用服务的模型列表核对 `llm_model`
  （Ollama 用 `ollama list`）。
- **想回到规则模板生成**：弹层里取消勾选「使用 LLM」即可（徽标变灰）；或清空设置里的 Base/模型。
