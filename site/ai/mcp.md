---
title: MCP Server 接入
description: 把 Herald 的管理面接进 Claude Desktop、Claude Code 或任意 MCP 客户端：两种运行形态、全部 22 个工具、安全模型与一次真实对话。
---

# MCP Server 接入

> 读完你能选对形态（stdio 子进程或主服务内置 HTTP）、配好客户端、看懂每个工具的危险级别，并知道写操作为什么必须三步走。

## 它是什么

MCP（Model Context Protocol）是 AI 助手调用外部工具的标准协议。Herald 的 MCP Server 是**管理面 REST API 的薄适配**：每个工具是一次 REST 调用的语义包装，没有并行业务逻辑，也不进 Herald 进程库。

- 协议实现：官方 [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) v1.8.0。
- 权限面：**工具权限 = 这把 API Key 在管理面上的权限**，MCP 不另建一套权限系统。

## 两种运行形态

| 维度 | stdio 子进程 | 主服务内置 HTTP |
|---|---|---|
| 入口 | `cmd/herald-mcp` 编译出的独立二进制 | 主服务的 `POST /mcp` |
| 传输 | stdin/stdout，换行分隔 JSON-RPC 2.0 | MCP Streamable HTTP（无会话模式、单条 JSON 响应） |
| 鉴权 | 进程级环境变量 `HERALD_API_KEY` | 每请求 `Authorization: Bearer <Key>` |
| 工具执行 | 真实 HTTP 回调管理面，可跨机器 | 进程内回落到本服务 handler，零网络往返 |
| 适用 | 本机 IDE / 桌面客户端拉起子进程 | 远程或容器化部署、无 stdio 的宿主、多客户端共享端点 |
| 依赖 | 需要 `HERALD_API_BASE` 从 MCP 进程可达 | 不需要配地址，服务自身就是端点 |

构建 stdio 版（stdout 是协议通道，日志只走 stderr，直接在终端跑它没有输出是正常的）：

```bash
# 仓库根目录
go build -o bin/herald-mcp ./cmd/herald-mcp
# Windows 产物为 bin\herald-mcp.exe
```

## 环境变量

| 变量 | 必填 | 缺省 | 说明 |
|---|---|---|---|
| `HERALD_API_BASE` | 否 | `http://127.0.0.1:8080` | Herald 管理面 API 基地址；stdio 版作为 HTTP 客户端访问它 |
| `HERALD_API_KEY` | **是** | — | 管理台创建的 API Key 或主密钥；作为 `Authorization: Bearer` 发送，永不打印、永不回显 |

`HERALD_API_KEY` 缺失时进程启动即失败并把原因写到 stderr，客户端通常表现为"server disconnected"。HTTP 形态不需要这两个变量，凭证由每个请求的请求头携带。

## 客户端配置

### Claude Desktop（`claude_desktop_config.json`）

```json
{
  "mcpServers": {
    "Herald": {
      "command": "/path/to/herald-mcp",
      "env": {
        "HERALD_API_BASE": "http://127.0.0.1:8080",
        "HERALD_API_KEY": "your-api-key"
      }
    }
  }
}
```

Windows 上 `command` 必须写成 `.exe` 的绝对路径，例如 `C:\\tools\\herald-mcp.exe`（JSON 里反斜杠要转义）。

### Claude Code（项目根目录 `.mcp.json`）

键名与结构同上，Claude Code 读的是项目根目录的 `.mcp.json`：`{"mcpServers":{"Herald":{"command":"/path/to/herald-mcp","env":{"HERALD_API_BASE":"http://127.0.0.1:8080","HERALD_API_KEY":"your-api-key"}}}}`。

### 任意 MCP 客户端（通用 stdio）

启动命令就是 MCP server 进程，stdin/stdout 走 JSON-RPC，日志在 stderr：

```bash
HERALD_API_BASE=http://127.0.0.1:8080 \
HERALD_API_KEY=your-api-key \
/path/to/herald-mcp
```

### 内置 HTTP 形态

```json
{
  "mcpServers": {
    "Herald": {
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {
        "Authorization": "Bearer your-api-key"
      }
    }
  }
}
```

端点由设置键 `mcp_enabled` 控制（缺省 `true`）。设为 `false` 后每次请求立即返回 `503 {"error":"MCP 端点已在设置中禁用"}`，改回 `true` 热生效、无需重启。

## 完整工具表

### 读工具（13 个，全部只读）

| 工具 | 一句话 | 危险级别 |
|---|---|---|
| `route_list` | 列出全部路由 | 低 |
| `route_get` | 按 id 取路由详情 | 低 |
| `channel_list` | 列出全部渠道（返回 `config`，注意外传） | 低 |
| `channel_get` | 渠道详情 + 健康度（熔断器状态） | 低 |
| `message_list` | 消息历史，可按状态 / 路由过滤、分页 | 低 |
| `message_get` | 消息详情，含逐渠道投递与重试记录 | 低 |
| `run_list` | 某路由的工作流运行列表 | 低 |
| `run_get` | 运行详情，含每个节点的输出 | 低 |
| `plugin_list` | 已安装插件 | 低 |
| `plugin_get_config` | 插件的 `config_schema`（写渠道配置前先查） | 低 |
| `metrics_summary` | 指标汇总，`window` 取 `1h` / `24h` / `7d` | 低 |
| `log_query` | 最近系统日志 | 低 |
| `audit_list` | 审计日志，核对写操作留痕 | 低 |

### 写工具（6 个）

| 工具 | 一句话 | 关键参数 | 危险级别 |
|---|---|---|---|
| `notify_send` | 发一条通知；缺省只预览，显式 `dry_run:false` 才发送 | `route_id`、`payload`、`dry_run` | 高 |
| `route_apply` | 创建或更新路由，`workflow` 字段即工作流 DSL | `id`、`name`、`channel_ids`、`workflow`、`dry_run` | 高 |
| `channel_apply` | 创建或更新渠道，`config` 过插件 schema 校验 | `id`、`provider_id`、`config`、`dry_run` | 高 |
| `channel_test` | 对渠道真实试发一条测试消息 | `id`、`target`、`payload` | 高 |
| `plugin_install` | 从 Git 市场源识别、登记并安装插件 | `url`、`plugin_id` | 高 |
| `message_replay` | 重放死信，真实重新投递 | `id` | 高 |

### 辅助工具（3 个）

| 工具 | 一句话 | 危险级别 |
|---|---|---|
| `plugin_upload` | **未实现占位**：二进制包请走管理台上传 | 无（调用只返回指引） |
| `plugin_dev_guide` | 返回内嵌的插件开发教程，`topic` 可选七类主题 | 无（零 REST 调用） |
| `plugin_scaffold` | 生成一套插件文件文本，不写文件、不安装 | 无（只生成文本） |

`plugin_dev_guide` 与 `plugin_scaffold` 的配合方式是：先查教程确认插件边界与字段，再生成骨架，然后你落盘、`plugin_install` 安装、`channel_test` 验证。详见 [开发自己的插件](/plugins/development)。

## 安全模型

**鉴权**：MCP 不自建权限。给 AI 单独签一把 Key、按最小权限授权、不用了就 `DELETE /v1/admin/api-keys/{id}` 吊销。工具能做什么，取决于这把 Key 在 REST API 上能做什么。

**审计**：配置变更、`notify_send`、`message_replay`、`plugin_install` 都会留痕，`audit_list` 可查 `route.create`、`route.update`、`channel.create`、`channel.update`、`notify.send`、`market.install`、`message.replay`，actor 是 Key 名。`channel_test` 不改变配置，不产生配置类审计条目，但每次调用都进访问日志。

**脱敏**：MCP 的 API Key 只进请求头；试发报告里的请求头与 URL 凭证打码成 `***`，错误文本里回显的 URL 也会打码。当前边界是渠道 `config` 由管理面原样返回——读工具可能把渠道配置带进上下文，别把生产渠道配置贴给公网模型。

**错误原文透传**：管理面非 2xx 的 `{"error"}` 文案原样作为工具错误返回，不改写、不吞掉。模型看到的是"渠道 ch-sms 不存在"这种可修正的信息。

### 三步走的 dry_run 语义

| 工具 | validate | dry_run | apply | `dry_run` 缺省 |
|---|---|---|---|---|
| `notify_send` | 先发 `POST /v1/notify {dry_run:true}` 预检 | 同上，返回 `preview` | 传 `dry_run:false` 才真实发送 | `true` |
| `route_apply` | `workflow` 非空先打 `POST /v1/admin/workflow/validate` | 读现状，返回 `action` / `before` 预览 | `POST` 或 `PUT /v1/admin/routes` | `false` |
| `channel_apply` | 字段校验，`config` 交插件 schema | 读现状，返回变更预览 | `POST` 或 `PUT /v1/admin/channels` | `false` |
| `plugin_install` | `POST /v1/admin/market/resolve` 识别仓库 | 无（识别结果即预览；多个插件时返回清单待指定） | 登记市场源 + 安装 | 无此参数 |

写操作的成功返回都带 `changed` 与 `summary`（人话摘要），细节在 `result` / `preview` 里，都是明文 JSON。`channel_test` 与 `message_replay` 是单步真实操作，没有 `dry_run` 参数——调用即发送。

::: warning 路由与渠道更新是整行覆盖
`route_apply` 不传 `workflow` 就会把该路由的工作流清空；`channel_apply` 只传部分 `config` 就会把其余字段（含凭证）覆盖掉。改之前先 `route_get` / `channel_get` 取完整对象，改完整体回传。
:::

## 一次真实对话

场景：给 `ops-alert` 路由加一条短信渠道，先干跑。

**你**：把 `ops-alert` 加上短信渠道 `ch-sms`，先给我看预览，别直接改。

**助手调用 `route_get`**（返回节选，省略时间戳与空字段）：

```json
{ "id": "ops-alert" }
```

```json
{
  "id": "ops-alert",
  "name": "运维告警",
  "strategy": "fanout",
  "channel_ids": ["ch-dingtalk"],
  "enabled": true,
  "version": 3
}
```

**助手调用 `route_apply`（显式干跑）**：

```json
{"id":"ops-alert","name":"运维告警","channel_ids":["ch-dingtalk","ch-sms"],"dry_run":true}
```

```json
{
  "changed": false,
  "dry_run": true,
  "summary": "校验通过，变更预览如下（未写入）",
  "preview": {
    "action": "update",
    "id": "ops-alert",
    "name": "运维告警",
    "channel_ids": ["ch-dingtalk", "ch-sms"],
    "has_workflow": false,
    "enabled": true
  }
}
```

预览里还有 `before`（现状快照），助手应当把它和你的预期逐项对照：`enabled` 是否保持、渠道列表是否只多了一个、`has_workflow` 是否与事实相符。`ch-sms` 不存在的话，这一步之后的 apply 会 400。

**你**：确认，改吧。

**助手调用 `route_apply`（去掉 dry_run）**，返回节选：

```json
{
  "changed": true,
  "summary": "路由已更新: ops-alert",
  "created": false,
  "api_call": "PUT /v1/admin/routes/ops-alert"
}
```

**核对与验证**：`audit_list` 里应出现 `action` 为 `route.update`、`target_type` 为 `route`、`target_id` 为 `ops-alert` 的一条记录，`actor` 是这把 Key 的名字；`run_list`（`route_id` = `ops-alert`）找到新运行，`run_get` 看节点级输出；真实发一条后，`message_list` / `message_get` 能看到每个渠道的投递结果。

## 常见问题

| 现象 | 原因 | 处理 |
|---|---|---|
| server disconnected / 进程立刻退出 | `HERALD_API_KEY` 没设 | 启动时就校验，缺失会写 stderr 后退出；先在终端手工跑一次看报错 |
| `tools/list` 返回空 | 握手没完成，或端点不对 | 确认 `initialize` → `notifications/initialized` → `tools/list`；HTTP 形态确认 URL 是 `/mcp`、`mcp_enabled` 没关 |
| 401 Unauthorized | Key 错、被吊销，或连到别的服务 | 用同一 Key `curl $BASE/v1/admin/routes -H "Authorization: Bearer your-api-key"` 对照 |
| 连接超时 / 拒连 | `HERALD_API_BASE` 不可达 | stdio 版是 HTTP 客户端；容器里 `127.0.0.1` 指容器自己，要写宿主地址或服务名 |
| HTTP 端点 503 | `mcp_enabled` 为 `false` | `PUT /v1/admin/settings` 改回 `true`，热生效 |

## 下一步

- 让 AI 生成工作流而不是手改配置：[用自然语言生成工作流](/ai/generation)
- 消息、运行与死信怎么读：[排障：干跑、运行记录与死信](/tutorials/observability)
- 管理面端点的完整定义：[API 参考](/api/reference)
- 权限与凭证的设计取舍：[安全模型](/architecture/security)
