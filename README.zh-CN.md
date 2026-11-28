[English](README.md) | **简体中文**

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/logo-dark.png">
    <img src="docs/brand/logo.png" alt="Herald" width="560">
  </picture>
</p>

[![CI](https://github.com/Hi-Mr-Wind/Herald/actions/workflows/ci.yml/badge.svg)](https://github.com/Hi-Mr-Wind/Herald/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Hi-Mr-Wind/Herald?label=release)](https://github.com/Hi-Mr-Wind/Herald/releases)
[![Go](https://img.shields.io/badge/go-1.27%2B-00ADD8.svg)](go.mod)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

# Herald

**Herald 是可靠的通知聚合平台。** 投递按消息队列的语义来做：重试、死信、幂等。

一次调用，通知发到钉钉、飞书、企微、邮件、短信、QQ、Webhook、MQTT、
WebSocket、SSE 等渠道。

## 它做什么

| 能力 | 说明 |
|---|---|
| **可靠投递** | 事务性 outbox；at-least-once 加指数退避重试；死信与重放；幂等键；TTL；投递结果回调带完整重试轨迹。 |
| **渠道即插件** | 10 个官方渠道——钉钉、飞书、企微、邮件、短信、QQ、Webhook、MQTT、SSE、WebSocket——都是 `.heraldplugin` 包，安装、升级、禁用热生效。三档实现：声明式 HTTP 模板、goja 沙箱 JS 脚本、托管 WS/SSE。 |
| **工作流编排** | 复杂通知跑在 JSON DSL 上：条件、循环、跳出、错误处理。可视化编辑器另有预设库、干跑预览、撤销/重做。 |
| **投递策略** | 广播、备选链、加权、灰度、定数（k of n）、去重窗口、定时发送、免打扰时段，全部写在配置里，不改代码。 |
| **可观测** | Prometheus 指标、趋势图、死信页、审计日志、死信数/失败率越限的告警联动、数据保留与冷备任务。 |
| **MCP** | AI 助手经 MCP 读写路由、渠道、插件、日志。发通知先干跑：validate → dry_run → apply。 |

## 安装

Linux / macOS / Windows（amd64、arm64、armv7）的预编译包在两个 Release 页同时发布，
Web 管理台已内嵌进二进制，下载即完整部署：

- GitHub Releases — <https://github.com/Hi-Mr-Wind/Herald/releases>
- Gitee Releases — <https://gitee.com/MR-wind/herald/releases>

```bash
tar -xzf herald_v0.1.0_linux_amd64.tar.gz
cd herald_v0.1.0_linux_amd64
cp config.example.toml config.toml   # 填 [db] 两行
./herald -version                    # v0.1.0 (…, linux/amd64, go1.27)
```

压缩包里含 `herald`、`herald-mcp`、`plugesign`、配置示例、文档与官方插件；
校验和见 `SHA256SUMS`。

## 快速开始（源码运行）

需要 Go 1.27+ 和一个 PostgreSQL 数据库（或 MySQL ≥ 8.0）。

**第 1 步：配置。** 把 [config.example.toml](config.example.toml) 复制为
`config.toml`，填好 `[db]` 两行：

```bash
cp config.example.toml config.toml
```

```toml
[db]
driver = "postgres"
dsn = "postgres://postgres:@127.0.0.1:5432/herald?sslmode=disable"
```

**第 2 步：启动。** 表结构自动迁移，`./plugins` 下的官方插件自动加载：

```bash
go run ./cmd/herald
```

打开 http://127.0.0.1:8080，用 `admin / 123456` 登录，首次登录强制改密。
管理台里管渠道、路由、插件和工作流。前端资源已内嵌进二进制，
一个可执行文件就是全部部署。

**第 3 步：发第一条通知。** 在 Git Bash / WSL / Linux 下整段可复制
（管理台里点几下是同样的四步）：

```bash
BASE=http://127.0.0.1:8080

# 登录拿会话 token（种子账号 admin/123456）
TOKEN=$(curl -sS -X POST "$BASE/v1/auth/login" -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')

# 建渠道（官方 webhook 插件；endpoint 换成你的接收地址）
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"ch-demo","provider_id":"webhook","name":"演示渠道","config":{"endpoint":"https://example.com/hook","method":"POST"}}'

# 建路由并绑定渠道
curl -sS -X POST "$BASE/v1/admin/routes" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"r-demo","name":"演示路由","channel_ids":["ch-demo"]}'

# 发第一条通知（幂等键防重复；202 = 已受理入队）
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-demo","idempotency_key":"demo-1","payload":{"title":"hello Herald","content":"hello Herald"}}'
```

投递是异步的，202 只代表已入队。`GET /v1/messages/{message_id}` 能看到
每次尝试和它的错误。API Key、结果回调、富消息见
[docs/integration.md](docs/integration.md)。

## 各部分如何协作

```mermaid
flowchart LR
    B["业务系统<br/>POST /v1/notify"] --> A["REST API · MCP · Web 管理台"]
    A --> R["路由<br/>策略 + 工作流"]
    R --> O[("事务性 Outbox")]
    O --> W["Worker<br/>重试 · 退避 · 死信"]
    W --> C["渠道插件（.heraldplugin）"]
    C --> T["钉钉 · 飞书 · 企微 · 邮件 · 短信 · QQ · Webhook · MQTT"]
    C --> S["SSE / WebSocket → 你的前端"]
```

存储用 PostgreSQL，或 MySQL ≥ 8.0。SSE、WebSocket 渠道直达你的前端；
其余渠道由平台主动调目标服务。完整设计见
[docs/architecture.md](docs/architecture.md)。

## 插件与社区插件仓库

渠道即插件，本仓库同时是插件发布地：

- `plugins/` —— 十个官方渠道，由项目维护；
- `community/` —— 社区提交的插件，同包格式、同权限模型，走 PR 审核。

每次发布会把每个插件打成签名 `.heraldplugin`，并附 `plugins.json` 索引（含 SHA-256）。
管理台「插件 → 市场」接受仓库地址：填本仓库（GitHub 或 Gitee 镜像），
树里所有 `plugin.yaml` 会被一次性识别，支持版本比对与一键升级。

发布自己的插件：新增 `community/<id>/`，本地跑通，提 PR。
详见 [community/README.md](community/README.md) 与
[docs/plugin-development.md](docs/plugin-development.md)。

## 文档

| 文档 | 内容 |
|---|---|
| [docs/integration.md](docs/integration.md) | 对接接入：发消息 API、结果回调、常见场景 |
| [docs/api.md](docs/api.md) | API 全量参考：48 个端点的参数、返回值与 curl 示例 |
| [docs/message-format.md](docs/message-format.md) | 消息格式：payload 规范键、format、附件、降级矩阵 |
| [docs/plugin-development.md](docs/plugin-development.md) | 插件开发：declarative 与 script-js 上手 |
| [docs/configuration.md](docs/configuration.md) | 配置：配置文件键、环境变量、日志 |
| [docs/security.md](docs/security.md) | 安全说明 |
| [docs/mcp.md](docs/mcp.md) | MCP Server：工具表、安全模型、stdio / HTTP 接入 |
| [docs/specs/](docs/specs/) | 规范：插件包、Pipeline DSL、投递策略、hosted 与 MQTT |
| [docs/releasing.md](docs/releasing.md) | 发布流程：一键构建、签名、同时发布到 GitHub 与 Gitee |
| [site/](site/) | **官方文档站**（VitePress）：指南、教程、工作流节点手册、API 参考。本地预览 cd site && npm install && npm run dev |

## 参与贡献

欢迎 issue 和 PR，开发流程与提交前必过的检查见 [CONTRIBUTING.md](CONTRIBUTING.md)。
做插件先读 [docs/plugin-development.md](docs/plugin-development.md)；
发现安全问题请按 [SECURITY.md](SECURITY.md) 私密报告，不要开公开 issue。

## 许可

[Apache License 2.0](LICENSE)
