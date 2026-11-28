# Herald MCP Server 接入指南

> **本文读者**：想让 AI 助手（IDE Agent、聊天机器人）运维 Herald 的用户与平台管理员；
> 读完能配置 MCP 客户端接入 stdio / HTTP 两种模式，并清楚每个工具的危险性与安全模型。
> MCP Server 是 Herald 的 AI 运维面（[ADR-0005](adr/0005-ai-capability-via-mcp.md)）：
> 任何 MCP 兼容的 AI 助手（IDE、Agent、聊天机器人）都可以通过它运维 Herald。
> 它是管理面 REST API 的**薄适配**——不进 Herald 进程库、不复制业务逻辑，
> 所有工具都是 REST 调用的语义包装。API 本身见 [api.md](api.md)。

## 1. 协议与运行形态

- **协议选型**：官方 SDK [`github.com/modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk)（v1.8.0）。
- **传输**：stdio（换行分隔 JSON-RPC 2.0）：`initialize` → `notifications/initialized` → `tools/list` / `tools/call`。
- **架构**：MCP Server 是 Herald 的 **HTTP 客户端**，通过管理面 REST API 访问 Herald；
  可以与 Herald 部署在不同机器。
- **stdout 是协议通道**：进程只在 stderr 打日志（启动信息、错误）。

### 环境变量

| 变量 | 必填 | 缺省 | 说明 |
| --- | --- | --- | --- |
| `HERALD_API_BASE` | 否 | `http://127.0.0.1:8080` | Herald 管理面 API 基地址 |
| `HERALD_API_KEY` | **是** | — | 管理面凭证（管理台创建的 API Key，或主密钥）。作为 `Authorization: Bearer` 发送，**永不打印、永不回显** |

## 2. 客户端配置示例

先构建（或 `go install ./cmd/herald-mcp`）：

```bash
go build -o bin/herald-mcp.exe ./cmd/herald-mcp
```

### Claude Desktop / Claude Code（`claude_desktop_config.json` / `.mcp.json`）

```json
{
  "mcpServers": {
    "Herald": {
      "command": "E:\\codes\\herald\\bin\\herald-mcp.exe",
      "env": {
        "HERALD_API_BASE": "http://127.0.0.1:8080",
        "HERALD_API_KEY": "pk_xxxxxxxxxxxxxxxx"
      }
    }
  }
}
```

### DeepSeek Harness（DSH，MCP 连接配置）

在 DSH 的 MCP 连接里添加 stdio server：

```json
{
  "name": "Herald",
  "transport": "stdio",
  "command": "E:\\codes\\herald\\bin\\herald-mcp.exe",
  "env": {
    "HERALD_API_BASE": "http://127.0.0.1:8080",
    "HERALD_API_KEY": "pk_xxxxxxxxxxxxxxxx"
  }
}
```

### 任意 MCP 客户端（通用 stdio 形态）

启动命令即 MCP server 进程，stdin/stdout 走 JSON-RPC，日志在 stderr：

```bash
HERALD_API_BASE=http://127.0.0.1:8080 \
HERALD_API_KEY=pk_xxxxxxxxxxxxxxxx \
./bin/herald-mcp
```

> API Key 属于敏感凭证：请放在客户端的密钥存储 / 环境注入里，不要写进会入库的明文配置。

## 3. 工具表

写操作遵循 **validate → dry_run → apply**；写结果结构含 `changed` 与 `summary`（摘要），
细节在 `result` / `preview` 等字段（明文 JSON）。

### 读工具

| 工具 | 参数 | 对应 REST | 说明 |
| --- | --- | --- | --- |
| `route_list` | — | `GET /v1/admin/routes` | 路由列表 |
| `route_get` | `id` | `GET /v1/admin/routes/{id}` | 路由详情 |
| `channel_list` | — | `GET /v1/admin/channels` | 渠道列表 |
| `channel_get` | `id` | `GET /v1/admin/channels/{id}` + `GET /v1/admin/channels/{id}/health` | 渠道详情 + 健康度（熔断器状态） |
| `message_list` | `status?`, `route_id?`, `limit?`, `offset?` | `GET /v1/admin/messages` | 消息历史（分页/过滤） |
| `message_get` | `id` | `GET /v1/messages/{id}` | 消息详情（含逐渠道投递与重试记录） |
| `run_list` | `route_id` | `GET /v1/admin/routes/{id}/runs` | 工作流运行列表 |
| `run_get` | `id` | `GET /v1/admin/runs/{id}` | 运行详情（节点级输出） |
| `plugin_list` | — | `GET /v1/admin/plugins` | 已安装插件 |
| `plugin_get_config` | `id` | `GET /v1/admin/plugins`（按 id 过滤） | 插件配置模型 `config_schema`（生成/校验渠道 config 用） |
| `metrics_summary` | `window?`（1h/24h/7d） | `GET /v1/admin/metrics/summary` | 指标汇总 |
| `log_query` | `limit?` | `GET /v1/admin/logs` | 最近系统日志 |
| `audit_list` | `limit?` | `GET /v1/admin/audit` | 审计日志（核对写操作留痕） |

### 写工具（危险性见描述；返回 `changed` + `summary`）

| 工具 | 参数 | 对应 REST | 危险性与流程 |
| --- | --- | --- | --- |
| `notify_send` | `route_id`, `payload`, `idempotency_key?`, `format?`, `metadata?`, `attachments?`, `params?`, `targets?`, `priority?`, `ttl?`, `schedule_at?`, **`dry_run?`（缺省 true）** | `POST /v1/notify` | **注意：缺省 `dry_run=true` 只预览零写入**；显式 `dry_run=false` 才真实发送（不可撤销），且内嵌 dry_run 预检先行，预检失败即中止 |
| `route_apply` | `id`, `name`, `channel_ids`, `strategy?`, `workflow?`, `enabled?`, `dry_run?` | `POST /v1/admin/workflow/validate`（workflow 非空先校验，400 原文透传）→ `GET` 现状 → `POST/PUT /v1/admin/routes` | **注意：修改路由立即影响后续投递**；`dry_run=true` 只校验+预览不落库 |
| `channel_apply` | `id`, `provider_id`, `name`, `config`, `enabled?`, `dry_run?` | `GET` 现状 → `POST/PUT /v1/admin/channels` | **注意：修改渠道立即影响投递与试发**；`config` 含凭证（不回显）；`dry_run=true` 只预览不落库 |
| `channel_test` | `id`, `target?`, `payload?` | `POST /v1/admin/channels/{id}/test` | **注意：真实试发**一条测试消息（不可撤销），返回脱敏报告；`target` 缺省用渠道 `default_target` |
| `plugin_install` | `url`, `plugin_id?` | `POST /v1/admin/market/resolve`（识别，不落库）→ `POST /v1/admin/market/sources` + `POST /v1/admin/market/sources/{id}/install` | **注意：登记市场源并安装插件代码**，只用可信仓库；`plugin_id` 可省略（单插件仓库自动选择） |
| `plugin_upload` | — | — | **未实现（占位）**：`.heraldplugin` 二进制包不适合文本协议上传，请用管理台（`/admin` → 插件）上传安装 |
| `message_replay` | `id` | `POST /v1/messages/{id}/replay` | **注意：真实重发**死信（不可撤销），返回 `replayed` 数量 |

### 插件开发引导工具（零 REST 调用，本地生成）

| 工具 | 参数 | 对应 REST | 说明 |
| --- | --- | --- | --- |
| `plugin_dev_guide` | `topic?`（`overview`/`declarative`/`script-js`/`config-schema`/`host-functions`/`debug`/`publish`，缺省 `overview`） | —（教程内嵌在二进制，运行时不读文件） | 返回插件开发教程速查（纯 markdown，AI 直接引用），末尾引导调用 `plugin_scaffold` |
| `plugin_scaffold` | `id`, `name`, `runtime`（`declarative`/`script-js`）, `description?`, `webhook_mode?` | —（本地生成，不写文件、不安装） | 返回完整插件文件集（plugin.yaml + declarative.yaml 或 send.js + config.schema.json + README.md，markdown 代码块包裹），照抄即通过校验与加载；`id` 按 `^[a-z][a-z0-9-]{1,63}$` 校验 |

> 全部工具的参数都有显式 JSON Schema（`tools/list` 返回），
> 描述文本中写明危险性（如 notify_send 的 dry_run 缺省、message_replay 的不可撤销）。

## 4. 安全模型

- **API Key 权限 = 工具权限**：MCP 不做自己的权限系统——工具暴露面就是该 API Key
  在管理面 REST API 上的权限面。给 AI 的 Key 建议按最小权限原则单独签发（管理台创建），
  可随时吊销（`DELETE /v1/admin/api-keys/{id}`）。
- **dry_run 缺省**：`notify_send` 缺省 `dry_run=true`（零写入预览，AI 必须看到预览后显式传
  `dry_run=false` 才会发送）；`route_apply` / `channel_apply` 支持 `dry_run` 预览。
  写操作流程固定 **validate → dry_run → apply**（ADR-0005）。
- **审计留痕**：全部写操作由 Herald 管理面记录审计（`audit_list` 可查：
  actor 为 API Key 名、action 如 `notify.send` / `route.update` / `market.install`），
  出问题可回溯"哪个 AI/Key 在何时改了什么"。
- **凭证不回显**：API Key 只进 `Authorization` 头，不写日志、不出现在任何工具结果；
  渠道 `config` 里的凭证由管理面持有，工具结果为 API 原样响应（管理面已脱敏存储）。
- **错误原文透传**：管理面非 2xx 的 `{"error"}` 文案以 MCP tool result 的 `isError` + 明文
  原样返回（如 route_apply 的工作流校验 400），便于 AI 直接修正，不吞错、不改写。
- **薄适配 = 无额外攻击面**：MCP 暴露的就是受审计的管理面 API（ADR-0005 后果）；
  不引入并行业务逻辑、不进进程库。

## 5. 与 ADR-0005 的对应关系

| ADR-0005 要求 | 本实现 |
| --- | --- |
| MCP 是管理面 API 的薄适配，不另起业务逻辑 | `internal/mcp` 只做协议转换 + REST 调用；无状态、无本地业务 |
| 工具面：工作流编辑 / 路由与渠道配置 / 日志与指标分析 / 插件管理 | `route_apply`（含 `workflow` 走 `POST /v1/admin/workflow/validate`）、`channel_apply`/`channel_test`、`log_query`/`metrics_summary`/`message_*`/`run_*`/`audit_list`、`plugin_*` |
| 写操作固定 `validate → dry_run → apply` | notify_send 内嵌 dry_run 先行（缺省只预览）；route_apply 先 workflow validate 再预览再 apply；apply 类工具支持 `dry_run` |
| 全部审计留痕 | 复用管理面审计（`s.audit`），`audit_list` 可查 |
| 凭证永不返回 | API Key 只进请求头，任何日志/结果不回显 |
| NL 生成工作流走同一通路（DSL 是唯一协议） | `route_apply` 的 `workflow` 参数即 PipelineSpec DSL JSON：校验（validate）→ 预览（dry_run）→ 用户确认（AI 显式 apply） |

## 6. 开发与测试

```bash
go build ./...                 # 全仓库构建（含 cmd/herald-mcp）
go test ./internal/mcp/...     # 单元测试（httptest 假 Herald API）
go vet ./internal/mcp/... ./cmd/herald-mcp/...
```

测试覆盖（`internal/mcp`）：
① 工具→REST 方法/路径/请求体映射逐工具断言；
② `notify_send` 缺省 dry_run 只打 `POST /v1/notify {dry_run:true}`；
③ `route_apply` 带 workflow 先调 `POST /v1/admin/workflow/validate`、400 原文透传；
④ `tools/list` 返回全部工具与参数 JSON Schema；
⑤ `initialize` 握手（SDK 握手 + 换行分隔 JSON-RPC 2.0 裸线格式全握手）；
⑥ `plugin_dev_guide` / `plugin_scaffold`：七个 topic 关键术语、骨架 plugin.yaml / send.js 结构、
id 校验（拒绝大写等非法 id）、declarative 与 script-js 两形态各一例、webhook_mode 表单差异。

## 7. HTTP 端点模式（主服务内置）

除 stdio 二进制外，**Herald 主服务内置 MCP 端点**（Streamable HTTP），
MCP 客户端直接连主服务即可，不必另起进程：

| 项 | 值 |
| --- | --- |
| **endpoint** | `http://127.0.0.1:8080/mcp`（`POST` JSON-RPC；`GET`/`DELETE` 随传输语义，无会话模式返回 405） |
| **传输** | MCP Streamable HTTP（官方 go-sdk `StreamableHTTPHandler`，无会话模式 + 单条 JSON 响应） |
| **鉴权** | `Authorization: Bearer <API Key>`（会话 token / API Key / 主密钥均可；MCP 客户端带 API Key 即可） |
| **开关** | 设置页「MCP 端点」（设置键 `mcp_enabled`，合法值 `true`/`false`，缺省 `true`）。`false` 时端点返回 `503 {"error":"MCP 端点已在设置中禁用"}`，**热生效无需重启**（每次请求读设置） |
| **工具面** | 与 stdio 模式完全一致（同一套 `internal/mcp` 工具注册表） |

### 客户端配置示例（Streamable HTTP）

```json
{
  "mcpServers": {
    "Herald": {
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {
        "Authorization": "Bearer pk_xxxxxxxxxxxxxxxx"
      }
    }
  }
}
```

裸 HTTP 调试（响应为单条 JSON-RPC）：

```bash
curl -s http://127.0.0.1:8080/mcp \
  -H "Authorization: Bearer pk_xxxxxxxxxxxxxxxx" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}'
```

### 与 stdio 模式对照

| 维度 | stdio 模式（`cmd/herald-mcp`） | HTTP 端点模式（主服务内置 `/mcp`） |
| --- | --- | --- |
| 进程 | 独立二进制，客户端按需拉起 | 主服务自带，随主服务常驻 |
| 端点 | stdin/stdout（换行分隔 JSON-RPC） | `POST http://127.0.0.1:8080/mcp`（Streamable HTTP） |
| 鉴权 | 环境变量 `HERALD_API_KEY`（进程级） | 每请求 `Authorization: Bearer`（会话 / API Key / 主密钥） |
| 工具执行 | REST 回调 Herald（HTTP 客户端，可跨机器） | 进程内回落本服务 REST handler（零网络往返；审计 actor = 调用方身份） |
| 开关 | 不部署即无 | 设置页 `mcp_enabled`，热生效 |
| 适用 | 本机 IDE / Agent（Claude Desktop 等拉起子进程） | 远程/容器化部署、无 stdio 的宿主、多客户端共享一个端点 |
| 依赖 | 需 `HERALD_API_BASE` 可达 | 无需配置地址（服务自身即端点） |

两种模式共享同一工具注册表、同一安全模型（dry_run 缺省、审计留痕、凭证不回显、错误原文透传）。
传输选型：go-sdk v1.8.0 原生 `NewStreamableHTTPHandler`（无需自研传输）；
配置为**无会话模式 + 单条 JSON 响应**——每请求独立建会话（免会话粘滞，多实例部署无需共享状态），
响应取 `application/json`（Streamable HTTP 允许 JSON/SSE 二选一；无会话即无服务端推送可流）。
MCP 请求内的工具调用经进程内客户端继承调用方 Bearer 身份执行 REST，访问日志与审计与 stdio 模式一致。

## 8. 插件开发引导

两个工具专为「AI 辅助用户写 Herald 自定义插件」设计（教程内嵌在二进制里，
stdio 版运行时不读文件；均零 REST 调用、零写入）：

- **`plugin_dev_guide`（查教程）**：按 `topic` 返回插件开发教程速查（纯 markdown，AI 可直接引用），
  每篇含可复制代码片段，末尾统一引导 `plugin_scaffold`。topic 清单：
  - `overview`：插件 = 通知方式（只管怎么发）、边界（重试/路由/死信归引擎）、三条路径选择表（declarative / script-js / builtin 不使用）、目录结构；
  - `declarative`：plugin.yaml / declarative.yaml / config.schema.json 三件套 + 钉钉最小示例 + success_when / retryable_when 表达式（**空值是 nil 不是 null**）；
  - `script-js`：`send(msg, config, host)` 契约、返回值语义（ok / retryable / external_id）、完整签名示例；
  - `config-schema`：字段约定（title / description / x-secret / x-ui / enum / default）与自动表单关系；
  - `host-functions`：http / crypto（`hmac_sha256` 与 `hmac_sha256_base64`）/ render / smtp / json / log / time / `url_encode` 函数表；
  - `debug`：本地装载 → 渠道试发 → 系统日志闭环、常见错误速查表；
  - `publish`：打包规则（zip / 大小 / 版本递增）、市场安装、发布前检查清单。
- **`plugin_scaffold`（生成骨架）**：按 `id` / `name` / `runtime` 返回完整插件文件集
  （plugin.yaml + declarative.yaml 或 send.js + config.schema.json + README.md，markdown 代码块包裹），
  开箱即用——照抄即通过校验与加载。`webhook_mode=true` 时配置表单为 webhook 类（endpoint / method），
  否则生成含 x-secret 的 3 个示例字段。**只生成文本**：不写文件、不安装，落盘由用户/AI 完成。

### AI 从零引导用户做插件（对话流程建议）

1. **查教程**：`plugin_dev_guide` topic=overview —— 确认插件边界（只管怎么发）与路径选择
   （一个 HTTP 请求能发就 declarative，要签名/多步再 script-js）；
2. **定字段**：topic=config-schema 与用户确认渠道配置字段（凭证一律标 x-secret，required 只列真必填）；
3. **生成骨架**：`plugin_scaffold`（id / name / runtime，webhook 类加 webhook_mode=true）
   → 把返回的文件集逐文件指导用户落盘到 `plugins/<id>/`（目录名与 id 一致）；
4. **改写入口**：按用户协议改 declarative.yaml（表达式空值是 nil）或 send.js
   （返回值三态、host 能力函数对照 topic=host-functions / script-js）；
5. **安装**：开发期放 `plugins/<id>/` 重启即装载；分发走 `plugin_install`（Git 市场源）
   或管理台上传 .heraldplugin（`plugin_upload` 为占位，二进制包只能管理台上传）；
6. **验证**：`channel_test` 渠道试发——成功与失败两条路径都要验，报错对照 topic=debug 的常见错误表；
   发布前过一遍 topic=publish 的检查清单。

---

## 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [api.md](api.md) | 工具背后的管理面 REST 端点全参考 |
| [integration.md](integration.md) | 对接方发送 API（`notify_send` 的字段语义同 `POST /v1/notify`） |
| [plugin-development.md](plugin-development.md) | `plugin_dev_guide` / `plugin_scaffold` 对应的插件开发教程 |
| [specs/plugin-spec.md](specs/plugin-spec.md) | 插件包规范 |
| [specs/pipeline-dsl.md](specs/pipeline-dsl.md) | `route_apply` 的 `workflow` 参数（DSL 唯一事实源） |
| [security.md](security.md) | 安全说明 |
