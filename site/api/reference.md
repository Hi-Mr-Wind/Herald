---
title: 完整 API 参考
description: 54 个端点的完整参考：鉴权、发送与查询、渠道、路由与工作流、插件与市场、运维与观测，附 curl 示例。
---

# 完整 API 参考

> 54 个端点：参数、返回值、curl 示例。鉴权与通用约定见[接入概览](/api/)；错误码与重试见[错误与重试](/api/errors)。


> **本文读者**：要把 Herald 接进自己系统的开发者（发送方与管理端集成方）；
> 读完能拿着 curl 逐条接入全部 54 个端点，并掌握鉴权、幂等、错误与分页约定。
> 只想发消息的对接方看 [integration.md](/api/)（对接方接入指南）——
> 精简版只含发送方需要的 API；**字段以本文为准**（两文字段表均对照
> `internal/api/*.go` 的 JSON 标签校核）。

**目录**

- [1. 概览](#overview)
  - [1.1 Base URL 与版本](#base-url)
  - [1.2 鉴权](#auth)
  - [1.3 通用约定](#conventions)
    - [错误形状与状态码](#errors) · [幂等](#idempotency) · [时间格式](#time) · [分页](#pagination) · [dry_run 约定](#dry-run)
- [2. 端点参考](#endpoints)
  - [2.0 端点速查表](#endpoint-index)
  - [2.1 认证](#api-auth)
    - [POST /v1/auth/login](#post-login) · [POST /v1/auth/change-password](#post-change-password) · [POST /v1/auth/logout](#post-logout)
    - [GET /v1/admin/api-keys](#get-api-keys) · [POST /v1/admin/api-keys](#post-api-keys) · [DELETE /v1/admin/api-keys/{id}](#delete-api-key)
  - [2.2 发送与查询](#api-notify)
    - [POST /v1/notify](#post-notify)（重点） · [POST /v1/notify/batch](#post-notify-batch) · [GET /v1/messages/{id}](#get-message) · [POST /v1/messages/{id}/replay](#post-replay)
    - [GET /v1/admin/messages](#get-admin-messages) · [GET /v1/admin/dead-letters](#get-dead-letters)
    - 附件资产库：[POST /v1/assets](#post-assets) · [GET /v1/assets/{id}](#get-asset) · [GET /v1/admin/assets](#get-admin-assets) · [DELETE /v1/admin/assets/{id}](#delete-asset)
  - [2.3 渠道](#api-channels)
    - [GET /v1/admin/channels](#get-channels) · [POST /v1/admin/channels](#post-channels) · [GET /v1/admin/channels/{id}](#get-channel) · [PUT /v1/admin/channels/{id}](#put-channel) · [DELETE /v1/admin/channels/{id}](#delete-channel)
    - [POST /v1/admin/channels/{id}/test](#post-channel-test) · [GET /v1/admin/channels/{id}/health](#get-channel-health) · [GET /v1/admin/health](#get-all-health)
  - [2.4 路由与工作流](#api-routes)
    - [GET /v1/admin/routes](#get-routes) · [POST /v1/admin/routes](#post-routes) · [GET /v1/admin/routes/{id}](#get-route) · [PUT /v1/admin/routes/{id}](#put-route) · [DELETE /v1/admin/routes/{id}](#delete-route)
    - [GET /v1/admin/routes/{id}/runs](#get-route-runs) · [POST /v1/admin/routes/{id}/dry-run](#post-route-dry-run) · [GET /v1/admin/runs/{id}](#get-run) · [POST /v1/admin/workflow/validate](#post-workflow-validate)
  - [2.5 插件](#api-plugins)
    - [GET /v1/admin/plugins](#get-plugins) · [GET /v1/admin/plugins/{id}/readme](#get-plugin-readme) · [POST /v1/admin/plugins](#post-plugins) · [POST /v1/admin/plugins/{id}/enable](#post-plugin-enable) · [POST /v1/admin/plugins/{id}/disable](#post-plugin-disable) · [DELETE /v1/admin/plugins/{id}](#delete-plugin)
  - [2.6 插件市场](#api-market)
    - [POST /v1/admin/market/resolve](#post-market-resolve) · [GET /v1/admin/market/sources](#get-market-sources) · [POST /v1/admin/market/sources](#post-market-sources)
    - [POST /v1/admin/market/sources/{id}/refresh](#post-market-refresh) · [POST /v1/admin/market/sources/{id}/install](#post-market-install) · [POST /v1/admin/market/sources/{id}/install_batch](#post-market-install-batch) · [DELETE /v1/admin/market/sources/{id}](#delete-market-source)
  - [2.7 运维](#api-ops)
    - [GET /v1/admin/settings](#get-settings) · [PUT /v1/admin/settings](#put-settings) · [GET /v1/admin/metrics/summary](#get-metrics-summary) · [GET /v1/admin/logs](#get-logs) · [GET /v1/admin/audit](#get-audit) · [GET /healthz](#get-healthz) · [GET /metrics](#get-metrics) · [POST /mcp](#post-mcp)
- [3. 端到端示例](#e2e)
- [4. 富消息 payload 指引](#rich-message)

---

<a id="overview"></a>
## 1. 概览

<a id="base-url"></a>
### 1.1 Base URL 与版本

| 项 | 值 |
|---|---|
| Base URL | `http://<host>:<port>`，端口由 `HERALD_ADDR` 决定（缺省 `:8080`，即 `http://127.0.0.1:8080`） |
| API 前缀 | `/v1`（管理面与发送面同前缀） |
| 请求体 | `application/json`（除插件安装为 zip 字节流）；普通 JSON 请求体上限 **1 MB**，插件包上限 **8 MB** |
| 响应体 | `application/json; charset=utf-8`（`GET /metrics` 为 Prometheus 文本，`POST /mcp` 为 JSON-RPC） |
| 管理台 | Web 管理台在 `/`（或 `/admin`），旧版控制台在 `/v0`；页面本身免鉴权，其调用的 API 走鉴权 |

环境变量、启动方式见 [docs/development.md](/reference/development)。

<a id="auth"></a>
### 1.2 鉴权

除白名单外的所有端点都要求请求头：

```
Authorization: Bearer <凭据>
```

服务端依次尝试三种凭据（命中即止，`internal/auth` 的 `Authenticate`）：

| # | 凭据类型 | 形态 | 获取方式 | 有效期/撤销 |
|---|---|---|---|---|
| ① | **会话 token** | 64 位 hex（32 随机字节） | `POST /v1/auth/login` 用用户名口令换取 | 7 天过期；`POST /v1/auth/logout` 作废；改密后当前会话作废。仅以 SHA-256 哈希落库 |
| ② | **API Key** | `pk_` + 32 位 hex（共 35 字符） | `POST /v1/admin/api-keys` 创建（明文只在创建响应出现一次） | 无过期；`DELETE /v1/admin/api-keys/{id}` 吊销后立即 401。落库为哈希 + 前 8 位 `key_prefix` |
| ③ | **主密钥** | 部署时配置的任意串 | 环境变量 `HERALD_API_KEY`（或装配时的 `Server.APIKey`） | 随部署管理；适合服务端对服务端的机器调用 |

**免鉴权白名单**：`/healthz`、`/v1/auth/login`、`/`、`/admin`、`/v0`、`/favicon.ico`、`/assets/*`。

**兼容旧部署**：未配置任何凭据主体（无主密钥、无用户、无 API Key）且请求不带
`Authorization` 时不鉴权（旧版开放语义）。其余情况一律鉴权，失败统一返回
`401 {"error":"未登录或凭据无效"}`——不泄露是过期、吊销还是不匹配。

**选择建议**：

- 人用管理台 / 脚本一次性操作 → 会话 token（登录后带 `Bearer <token>`）；
- 业务系统发通知 → API Key（按最小权限单独签发、可随时吊销，actor 记录为 Key 名）；
- CI / 运维工具 / MCP 客户端 → API Key 或主密钥。

<a id="conventions"></a>
### 1.3 通用约定

<a id="errors"></a>
#### 错误形状与状态码

**所有非 2xx 响应**统一为：

```json
{"error": "人类可读的错误原因"}
```

| 状态码 | 含义 | 典型触发 |
|---|---|---|
| `200` | 成功（查询 / 更新 / 幂等命中 / dry_run） | — |
| `201` | 创建成功 | 渠道 / 路由 / API Key / 插件 / 市场源创建 |
| `202` | 已接受入队 | `POST /v1/notify` 新消息 |
| `204` | 删除成功（无响应体） | 渠道 / 路由 / API Key / 插件 / 市场源删除 |
| `400` | 请求错误 | JSON 非法、字段校验失败、路由不存在/禁用/缺渠道/缺插件、工作流校验失败、dry-run 失败 |
| `401` | 鉴权失败 | Bearer 缺失 / 无效 / 过期 / 已吊销 |
| `404` | 记录不存在 | 消息 / 渠道 / 路由 / 运行 / 用户 / 市场源 / API Key 不存在 |
| `409` | 冲突 | ID 重复、渠道仍被路由引用、插件仍被渠道引用、插件版本冲突/重复安装 |
| `500` | 内部错误 | 存储/系统错误 |
| `503` | 服务不可用 | `POST /mcp`：设置 `mcp_enabled=false` 时返回 `{"error":"MCP 端点已在设置中禁用"}` |

<a id="idempotency"></a>
#### 幂等

`POST /v1/notify` 支持幂等键，两种传法**等价**，**body 字段优先**：

- 请求头 `Idempotency-Key: order-1001`；
- 请求体字段 `"idempotency_key": "order-1001"`。

语义（`(app_id, idempotency_key)` 联合唯一，见 `internal/store`）：

- **作用域** = `app_id` × `idempotency_key`。`app_id` 不传时缺省为 `"_"`，
  多租户/多业务方请各自传 `app_id`，同键互不干扰；
- 命中已有消息：**不产生新消息与新投递**，返回 `200 {"message_id": "<已有ID>", "created": false}`；
- 建议把幂等键做成业务侧可重放的稳定值（订单号、事件 ID），
  网络重试直接重发同一请求即可。

另有**策略级窗口去重**（路由 `strategy.dedup_window`，与幂等键正交）：同去重键在
窗口内只放行首条，重复请求返回首条消息 ID 且 `"deduped": true`，同样不产生新投递。

<a id="time"></a>
#### 时间格式

- 请求/响应中的时刻一律 **RFC 3339** 字符串（如 `"2026-01-02T15:04:05+08:00"`），
  毫秒入库、RFC3339 出 JSON（[docs/development.md](/reference/development) 约定）；
- 时长字段：`ttl` 用 Go duration 字符串（`"30s"` / `"5m"` / `"1h"`，非法值 400）；
  路由策略里的 `delay` / `dedup_window` 兼容 `"5m"` 字符串或纳秒数值。

<a id="pagination"></a>
#### 分页

查询参数 `?limit=&offset=`（`limit <= 0` 取 50，`limit > 200` 按 200 —— 防超大
limit 拖垮库，`offset < 0` 取 0）。
**审计与死信**列表返回统一分页外壳：

```text
{"items": [ … ], "total": 128, "limit": 50, "offset": 0}
```

- `total` 是当前过滤条件下的总数，`items` 是当前页；
- `offset` 越界时 `items` 为空数组、`total` 照常返回。

> 例外：`GET /v1/admin/messages` 同样接受 `limit`/`offset`（以及过滤参数），
> 但返回**裸数组**（无 `total` 外壳）——需要总数时用死信/审计的分页形状或自行翻页判断。

<a id="dry-run"></a>
#### dry_run 约定

| 端点 | 形式 | 语义 |
|---|---|---|
| `POST /v1/notify` | body `"dry_run": true` | **零写入预演**：与真实入队同路径校验与展开（路由/策略/渠道选择/定时），返回 `{"dry_run": true, "preview": {…}}`；不落库、不占用幂等键与去重键 |
| `POST /v1/notify/batch` | — | **不支持**：带 `dry_run` 的条目被逐条拒绝（`error`="批量发送不支持 dry_run"），预演请逐条用 `POST /v1/notify` |
| `POST /v1/admin/routes/{id}/dry-run` | 独立端点 | 工作流路由的**内存推演**：逐节点虚拟执行，返回 `{nodes:[…]}` 预览；不落库、不真实投递 |
| `POST /v1/admin/channels/{id}/test` | 独立端点 | **注意：不是 dry_run**——真实发出一条测试消息（不可撤销），返回脱敏报告 |

`preview` 形状（`internal/engine.DryRunPreview`）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `route_id` | string | 路由 ID |
| `strategy_type` | string | `fanout` / `failover` / `weighted` / `canary` / `quorum` / `conditional` |
| `workflow` | bool | 是否工作流路由（true 时 `channels` 只列 `send` 节点引用的渠道） |
| `channels` | array | 投递预览 `[{id, provider_id, target}]` |
| `scheduled_at` | string? | 将生效的投递时刻（延迟/定时/免打扰导致 >1s 才出现） |
| `notes` | string[]? | 提示：去重窗口、免打扰挂起、定时投递、TTL、随机策略的抽样提示 |

---

<a id="endpoints"></a>
## 2. 端点参考

> **示例约定**：以下 curl 命令统一用 `curl.exe`（Windows 自带）+ **双引号 JSON**，
> 外层用单引号包裹请求体，PowerShell 与 Git Bash 可直接复制。
> cmd.exe 下请把外层单引号换成双引号并对内部双引号转义：
> `-d "{\"route_id\":\"r-demo\"}"`。
>
> ```bash
> BASE=http://127.0.0.1:8080   # PowerShell: $BASE='http://127.0.0.1:8080'
> TOKEN=pk_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx   # 会话 token / API Key / 主密钥
> ```
>
> 除特别标注的免鉴权端点外，所有示例都隐含请求头
> `-H "Authorization: Bearer $TOKEN"` 与（对带 JSON 体的请求）
> `-H "Content-Type: application/json"`，下文示例中照写。

<a id="endpoint-index"></a>
### 2.0 端点速查表（54 个）

| # | 方法 | 路径 | 一句话 |
|---|---|---|---|
| 1 | POST | `/v1/auth/login` | 登录换会话 token |
| 2 | POST | `/v1/auth/change-password` | 修改密码（需会话） |
| 3 | POST | `/v1/auth/logout` | 作废当前会话 |
| 4 | GET | `/v1/admin/api-keys` | API Key 列表 |
| 5 | POST | `/v1/admin/api-keys` | 创建 API Key（明文一次性） |
| 6 | DELETE | `/v1/admin/api-keys/{id}` | 吊销 API Key |
| 7 | POST | `/v1/notify` | **发送通知**（幂等 / 定时 / dry_run） |
| 8 | POST | `/v1/notify/batch` | **批量发送**（≤100 条，逐条独立） |
| 9 | GET | `/v1/messages/{id}` | 消息详情（投递与尝试记录） |
| 10 | POST | `/v1/messages/{id}/replay` | 重放消息的死信投递 |
| 11 | GET | `/v1/admin/messages` | 消息历史（状态/路由/**内容检索**/分页） |
| 12 | GET | `/v1/admin/dead-letters` | 死信列表（分页） |
| 13 | POST | `/v1/assets` | 上传附件（内容寻址，≤5MB） |
| 14 | GET | `/v1/assets/{id}` | 读附件（**免鉴权**，immutable 缓存） |
| 15 | GET | `/v1/admin/assets` | 资产列表（分页） |
| 16 | DELETE | `/v1/admin/assets/{id}` | 删除资产（元数据+文件） |
| 17 | GET | `/v1/admin/channels` | 渠道列表 |
| 18 | POST | `/v1/admin/channels` | 创建渠道 |
| 19 | GET | `/v1/admin/channels/{id}` | 渠道详情 |
| 20 | PUT | `/v1/admin/channels/{id}` | 更新渠道 |
| 21 | DELETE | `/v1/admin/channels/{id}` | 删除渠道 |
| 22 | POST | `/v1/admin/channels/{id}/test` | 渠道试发（真实发送） |
| 23 | GET | `/v1/admin/channels/{id}/health` | 单渠道健康度（熔断器） |
| 24 | GET | `/v1/admin/health` | 全渠道健康度 |
| 25 | GET | `/v1/admin/routes` | 路由列表 |
| 26 | POST | `/v1/admin/routes` | 创建路由 |
| 27 | GET | `/v1/admin/routes/{id}` | 路由详情 |
| 28 | PUT | `/v1/admin/routes/{id}` | 更新路由 |
| 29 | DELETE | `/v1/admin/routes/{id}` | 删除路由 |
| 30 | GET | `/v1/admin/routes/{id}/runs` | 路由的工作流运行列表 |
| 31 | POST | `/v1/admin/routes/{id}/dry-run` | 工作流干跑预览 |
| 32 | GET | `/v1/admin/runs/{id}` | 运行详情（节点级） |
| 33 | POST | `/v1/admin/workflow/validate` | 工作流 DSL 校验 |
| 34 | GET | `/v1/admin/plugins` | 已安装插件列表 |
| 35 | GET | `/v1/admin/plugins/{id}/readme` | 插件 README（markdown 原文） |
| 36 | POST | `/v1/admin/plugins` | 安装/升级 .heraldplugin（zip 字节体） |
| 37 | POST | `/v1/admin/plugins/{id}/enable` | 启用插件 |
| 38 | POST | `/v1/admin/plugins/{id}/disable` | 禁用插件 |
| 39 | DELETE | `/v1/admin/plugins/{id}` | 卸载插件 |
| 40 | POST | `/v1/admin/market/resolve` | 识别 Git 仓库插件清单（不落库） |
| 41 | GET | `/v1/admin/market/sources` | 市场源列表 |
| 42 | POST | `/v1/admin/market/sources` | 登记市场源 |
| 43 | POST | `/v1/admin/market/sources/{id}/refresh` | 重新识别市场源 |
| 44 | POST | `/v1/admin/market/sources/{id}/install` | 从市场源安装插件 |
| 45 | POST | `/v1/admin/market/sources/{id}/install_batch` | 批量安装/更新该源插件（逐条结果） |
| 46 | DELETE | `/v1/admin/market/sources/{id}` | 删除市场源 |
| 47 | GET | `/v1/admin/settings` | 读取全局设置（16 键） |
| 48 | PUT | `/v1/admin/settings` | 更新全局设置（热生效） |
| 49 | GET | `/v1/admin/metrics/summary` | 指标汇总（首页图表） |
| 50 | GET | `/v1/admin/logs` | 最近系统日志 |
| 51 | GET | `/v1/admin/audit` | 审计日志（分页） |
| 52 | GET | `/healthz` | 存活检查（免鉴权） |
| 53 | GET | `/metrics` | Prometheus 指标 |
| 54 | POST | `/mcp` | MCP Streamable HTTP 端点 |

<a id="api-auth"></a>
### 2.1 认证

<a id="post-login"></a>
#### POST /v1/auth/login

**用途**：用用户名/口令登录，换 7 天有效的会话 token。免鉴权。

**请求参数**（body）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `username` | string | 是 | 用户名（种子管理员为 `admin`） |
| `password` | string | 是 | 口令（种子初始口令 `123456`，首次登录强制改密） |

**返回值**（200）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `token` | string | 会话 token（64 hex），仅此一次返回；后续放 `Authorization: Bearer` |
| `username` | string | 登录用户名 |
| `must_change_password` | bool | `true` 时应先调 `POST /v1/auth/change-password`（管理台会强制引导） |

错误：`400` 请求体格式错误；`401` `{"error":"用户名或密码错误"}`（用户不存在与口令错误同文案，不泄露）；`500`。

**curl 示例**：

```bash
curl.exe -sS -X POST $BASE/v1/auth/login -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}'
# → {"token":"9f8e…（64 hex）","username":"admin","must_change_password":true}
```

**注意事项**：

- token 只以 SHA-256 哈希落库，明文仅在本响应出现一次，丢了重新登录；
- 登录成功/失败均记审计（`auth.login` / `auth.login_failed`）。

<a id="post-change-password"></a>
#### POST /v1/auth/change-password

**用途**：修改当前用户口令；成功后**作废当前会话**，需重新登录。

**请求参数**（body）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `old_password` | string | 是 | 旧口令 |
| `new_password` | string | 是 | 新口令，**至少 6 位**（Unicode 字符计数） |

**返回值**（200）：`{"ok": true}`

错误：`400`（`旧密码错误` / `新密码至少 6 位` / 请求体格式错误 / 非会话凭据时 `修改密码需要会话登录`）；`404` `用户不存在`；`500`。

**curl 示例**：

```bash
curl.exe -sS -X POST $BASE/v1/auth/change-password \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"old_password":"123456","new_password":"new-pass-1"}'
```

**注意事项**：

- **必须用会话 token 调用**（API Key / 主密钥会得到 400）；
- 改密成功只删除当前会话；同用户其他并存会话等 7 天自然过期（Store 契约限制）。

<a id="post-logout"></a>
#### POST /v1/auth/logout

**用途**：作废当前会话 token（尽力而为，幂等）。

**请求参数**：无（凭据在 `Authorization` 头）。

**返回值**（200）：`{"ok": true}`（不带 token 调用也返回 200）；存储错误 `500`。

**curl 示例**：

```bash
curl.exe -sS -X POST $BASE/v1/auth/logout -H "Authorization: Bearer $TOKEN"
```

**注意事项**：登出后再用同一 token 请求将 401；API Key/主密钥调用本端点不产生效果（它们没有"会话"）。

<a id="get-api-keys"></a>
#### GET /v1/admin/api-keys

**用途**：列出全部 API Key 元信息（不含明文）。

**请求参数**：无。

**返回值**（200）：`ApiKeyInfo` 数组。

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | Key ID（`key_` 前缀） |
| `name` | string | 创建时起的名字（审计 actor 用它） |
| `key_prefix` | string | 明文前 8 位（如 `pk_3fa2`），用于对账识别 |
| `revoked` | bool | 是否已吊销 |
| `created_at` | string | 创建时间（RFC3339） |
| `last_used_at` | string? | 最近一次使用时间 |

**curl 示例**：

```bash
curl.exe -sS $BASE/v1/admin/api-keys -H "Authorization: Bearer $TOKEN"
```

<a id="post-api-keys"></a>
#### POST /v1/admin/api-keys

**用途**：创建 API Key；**明文只在本响应出现一次**，此后仅存哈希。

**请求参数**（body）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `name` | string | 是 | Key 名（去首尾空白后不得为空） |

**返回值**（201）：`ApiKeyInfo` 全部字段 + `key`：

| 字段 | 类型 | 说明 |
|---|---|---|
| `key` | string | 明文 Key：`pk_` + 32 hex（35 字符），**仅此一次** |

错误：`400`（请求体格式错误 / `name 必填`）；`409` ID 冲突；`500`。

**curl 示例**：

```bash
curl.exe -sS -X POST $BASE/v1/admin/api-keys \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"billing-service"}'
# → 201 {"id":"key_…","name":"billing-service","key_prefix":"pk_3fa2","key":"pk_3fa2…","revoked":false,…}
```

**注意事项**：立刻把 `key` 存进你的密钥管理；丢了无法找回，只能吊销重建。

<a id="delete-api-key"></a>
#### DELETE /v1/admin/api-keys/\{id\}

**用途**：吊销 API Key，**立即生效**（后续该 Key 请求 401）。

**请求参数**：路径 `id`（Key ID）。

**返回值**：`204` 无响应体；`404` 记录不存在；`500`。

**curl 示例**：

```bash
curl.exe -sS -X DELETE $BASE/v1/admin/api-keys/key_abc123 -H "Authorization: Bearer $TOKEN"
```

**注意事项**：吊销是软删除（`revoked=true`），列表里仍可见以便审计。

<a id="api-notify"></a>
### 2.2 发送与查询

<a id="post-notify"></a>
#### POST /v1/notify

**用途**：**发送一条通知**——业务侧唯一必调的发送接口，只传 `route_id` 与 `payload`，
渠道/策略/工作流由路由配置决定。

**请求参数**（body，全部字段）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `route_id` | string | **是** | 目标路由 ID。不存在 / 已禁用 / 未绑渠道 / 引用插件缺失均 `400` |
| `app_id` | string | 否 | 幂等键作用域，缺省 `"_"`；`(app_id, idempotency_key)` 联合唯一 |
| `idempotency_key` | string | 否 | 幂等键；与请求头 `Idempotency-Key` 等价，**body 优先** |
| `format` | string | 否 | `text`（缺省）/ `markdown` / `card` / `custom`，其余值 `400` |
| `targets` | array | 否 | 接收方数组 `[{kind, id}]`；消息级 target **优先于**渠道配置的 `default_target` |
| `payload` | object | 否 | 结构化消息负载（缺省 `{}`）。规范键 `title`/`content`/`markdown`/`card`/`attachments`，见 [§4 富消息指引](#rich-message) |
| `variables` | object(string→string) | 否 | 策略表达式变量（`conditional` 的 `when`、`dedup_key_expr` 环境：`payload/variables/priority/target`） |
| `metadata` | object(string→string) | 否 | 追踪/计费/来源标签，**不进业务渲染**，随消息原样保存并出现在消息详情 |
| `attachments` | array | 否 | 附件引用 `[{type, url, name?, mime?, size?}]`；每项 `type` 与 `url` **必填**，否则 `400` |
| `callback_url` | string | 否 | **结果回调地址**（http/https，非法 400）：每条投递到终态时 POST 回调事件（见 [integration.md](/api/)「结果回调」） |
| `callback_events` | string[] | 否 | 订阅事件：`delivery.succeeded` / `delivery.dead` / `all`（缺省=全订；含非法值 `400`） |
| `params` | object | 否 | 工作流显式控制参数：覆盖同名 payload 派生值，再由 `spec.params` 默认值补缺 |
| `priority` | string | 否 | `low` / `normal`（缺省）/ `high` / `urgent` |
| `ttl` | string | 否 | 有效期，Go duration（`"30m"`/`"1h"`）；到期未投递的任务按失败落账 |
| `schedule_at` | string(RFC3339) | 否 | 定时投递；与策略 `delay`/`quiet_hours` 取**较晚**者生效 |
| `digest` | object | 否 | 聚合降噪：`{window:"5m", key:"payload.alert", template:"…"}`——窗口内同 key 首条即时投递、后续挂起，窗口尾合并一条摘要消息（原消息置 suppressed）。window≤1h；key 为 expr 分组表达式（空=同路由同组）；template 为摘要文案模板（变量 `.key/.count/.summary/.lines/.route/.window`）。工作流路由暂不支持（`400`） |
| `dry_run` | bool | 否 | `true` = 只预演零写入（见 [dry_run 约定](#dry-run)） |

**返回值**：

| 状态 | 时机 | 响应体 |
|---|---|---|
| `202` | 新消息入队成功 | `{"message_id":"msg_…","status":"queued","created":true}` |
| `200` | 幂等键命中已有消息 | `{"message_id":"msg_…（已有）","created":false}` |
| `200` | 策略去重窗口命中 | `{"message_id":"msg_…（首条）","created":false,"deduped":true}` |
| `200` | `dry_run: true` | `{"dry_run":true,"preview":{…}}`（形状见 [dry_run 约定](#dry-run)） |
| `400` | 校验失败 | `{"error":"…"}`：JSON 非法 / `route_id 必填` / format、priority、ttl、attachments 非法 / 路由不存在、禁用、未绑渠道 / 策略未选中渠道 / 插件未安装 |

`status` 为消息初始状态，当前恒为 `"queued"`；消息终态由投递推进
（`queued → sending → sent | partially_sent | failed`）。

**curl 示例（普通文本 + 幂等键 + TTL）**：

```bash
curl.exe -sS -X POST $BASE/v1/notify \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -H "Idempotency-Key: order-1001" \
  -d '{"route_id":"r-demo","app_id":"billing","payload":{"title":"支付超时率 >5%","content":"支付超时率 5.2%，请关注"},"priority":"high","ttl":"2h"}'
# → 202 {"message_id":"msg_…","status":"queued","created":true}
```

**curl 示例（dry_run 预演，零写入）**：

```bash
curl.exe -sS -X POST $BASE/v1/notify \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-demo","dry_run":true,"payload":{"title":"hello"}}'
```

dry_run 预演响应示例（策略路由）：

```json
{
  "dry_run": true,
  "preview": {
    "route_id": "r-demo",
    "strategy_type": "failover",
    "workflow": false,
    "channels": [
      {"id": "ch-sms", "provider_id": "sms-generic", "target": "13800000000"},
      {"id": "ch-mail", "provider_id": "email", "target": "ops@example.com"}
    ],
    "scheduled_at": "2026-01-02T15:30:00+08:00",
    "notes": [
      "去重窗口 5m0s（同键窗口内只放行首条，dry-run 不占用去重键）",
      "定时投递：2026-01-02T15:30:00+08:00",
      "TTL 2h0m0s：到期未投递的任务按失败落账"
    ]
  }
}
```

工作流路由的 dry_run：`workflow` 为 `true`，`channels` 只列 `send` 节点引用的渠道
（无 `provider_id`），并附注"条件/循环的分支在运行时决定"。

**curl 示例（富消息 card + 附件）**：

```bash
curl.exe -sS -X POST $BASE/v1/notify \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-demo","format":"card","payload":{"title":"发布完成","content":"v1.4.2 已全量，错误率 0.01%","markdown":"# 发布完成\n**v1.4.2** 已全量\n[变更清单](https://example.com/changelog)","card":{"image":"https://cdn.example.com/release.png","link":"https://example.com/changelog","link_text":"查看变更清单"}},"attachments":[{"type":"file","url":"https://cdn.example.com/report.pdf","name":"发布报告.pdf","mime":"application/pdf","size":20480}],"metadata":{"trace_id":"t-42","biz":"release"}}'
```

**注意事项**：

- 时序：策略 `delay`、`quiet_hours`（免打扰挂起到窗口结束）与请求级 `schedule_at`
  **取较晚者**作为实际投递时刻；
- `attachments` 只传 URL 引用不传二进制，大文件先传平台附件资产库
  [`POST /v1/assets`](#post-assets)（或自己的对象存储）拿公网 URL；
- 幂等命中与去重命中都返回 200 + `created:false`，以 `deduped` 区分两者；
- 发送成功记审计 `notify.send`；
- 富文本/卡片/降级规则见 [§4](#rich-message) 与 [docs/message-format.md](/reference/message-format)。

<a id="post-notify-batch"></a>
#### POST /v1/notify/batch

**用途**：批量发送（**≤100 条/次**）。`messages[]` 每条与 [`POST /v1/notify`](#post-notify)
的 body 同形（字段表同上），**逐条独立**走同一条 Enqueue 路径——幂等、去重、
策略各自生效。

**请求体**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `messages` | array | 是 | 1~100 条，每条 = 单条 notify 字段（`route_id`/`payload`/…） |

**返回值**（**恒 200**，207 Multi-Status 语义用逐条结果表达）：
`{"results":[BatchItemResult, …]}`，与请求顺序对齐：

| 字段 | 类型 | 说明 |
|---|---|---|
| `index` | int | 对应请求 `messages[]` 下标 |
| `message_id` | string | 成功 / 幂等命中 / 去重命中时为对应消息 ID；失败为空串 |
| `created` | bool | true = 新消息已入队；false = 幂等/去重命中或该条失败 |
| `deduped` | bool | true = 被去重窗口抑制（`message_id` 为首条消息） |
| `error` | string? | 该条失败原因；成功为 `null` |

**错误**：

| 状态码 | 场景 |
|---|---|
| 200 | 请求合法（哪怕全部条目失败——逐条看 `results[].error`） |
| 400 | `messages` 缺失/为空、超过 100 条、body 超 4 MB、JSON 非法 |
| 401 | 未鉴权 |

**部分成功语义**：单条坏字段（缺 `route_id`、坏 `format`/`priority`/`ttl`/`attachments`、
路由不存在/禁用等）只让**该条** `error` 非空，其余条目照常入队；**不要因单条失败
重发整批**（成功的条已受理，重发走幂等键才安全）。

**注意事项**：

- `Idempotency-Key` 请求头**不适用**于批量（无法映射到多条），逐条用 body
  `idempotency_key`；
- `dry_run` 逐条拒绝（`error`="批量发送不支持 dry_run"），预演请逐条走
  [`POST /v1/notify`](#post-notify)；
- 成功条目照常记审计 `notify.send`。

**curl 示例**：

```bash
curl.exe -sS -X POST $BASE/v1/notify/batch \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"messages":[{"route_id":"r-demo","payload":{"title":"A","content":"…"}},{"route_id":"r-demo","idempotency_key":"job-42","payload":{"title":"B","content":"…"}},{"payload":{"title":"坏条目"}}]}'
# → 200 {"results":[
#   {"index":0,"message_id":"msg_001a…","created":true,"deduped":false,"error":null},
#   {"index":1,"message_id":"msg_001b…","created":true,"deduped":false,"error":null},
#   {"index":2,"message_id":"","created":false,"deduped":false,"error":"route_id 必填"}]}
```

<a id="get-message"></a>
#### GET /v1/messages/\{id\}

**用途**：查消息详情：信封字段 + 每渠道投递行 + 每次尝试记录（排障首选）。

**请求参数**：路径 `id`（消息 ID）。

**返回值**（200）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 消息 ID |
| `app_id` | string? | 幂等作用域（缺省 `"_"`） |
| `route_id` | string | 路由 ID |
| `idempotency_key` | string? | 幂等键 |
| `format` | string? | `text`/`markdown`/`card`/`custom` |
| `targets` | array? | `[{kind,id}]` |
| `payload` | object | 消息负载 |
| `variables` | object? | 变量 |
| `metadata` | object? | 标签 |
| `attachments` | array? | 附件引用 |
| `priority` | string | `low`/`normal`/`high`/`urgent` |
| `status` | string | `queued`/`sending`/`sent`/`partially_sent`/`failed` |
| `schedule_at` | string? | 定时时刻 |
| `created_at` / `updated_at` | string | 时间戳 |
| `deliveries` | array | 投递行（每个渠道一条），字段见下 |

`deliveries[]`：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 投递行 ID |
| `channel_id` / `provider_id` / `plugin_version` | string | 渠道、插件与入队时固化的插件版本快照 |
| `target` | string? | 解析后的接收方（消息级 target 或渠道 `default_target`） |
| `status` | string | `pending`/`waiting`/`leased`/`succeeded`/`dead`/`suppressed` |
| `attempts` / `max_attempts` | int | 已尝试 / 上限（缺省 5） |
| `next_attempt_at` | string | 下次尝试时刻 |
| `last_error` / `external_id` | string? | 最近错误 / 对端业务 ID |
| `attempt_logs` | array | 尝试记录 `[{attempt, started_at, finished_at, ok, retryable, error?, external_id?}]` |

错误：`404` `记录不存在`；`500`。

**curl 示例**：

```bash
curl.exe -sS $BASE/v1/messages/msg_abc123 -H "Authorization: Bearer $TOKEN"
```

**注意事项**：入队时固化**渠道配置快照与策略快照**，改配置/策略不影响在途消息——
详情里看到的是"发送那一刻"的版本（`plugin_version` 可对账）。

<a id="post-replay"></a>
#### POST /v1/messages/{id}/replay

**用途**：把一条消息下的**全部死信投递**重置为待投递重新入队（尝试数清零），
用于死信修复后的重放。

**请求参数**：路径 `id`（消息 ID）；无 body。

**返回值**（200）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `replayed` | int | 本次重放的死信投递条数（无死信则为 0） |

错误：`404` `消息不存在`；`500` `重放失败: …`。

**curl 示例**：

```bash
curl.exe -sS -X POST $BASE/v1/messages/msg_abc123/replay -H "Authorization: Bearer $TOKEN"
# → 200 {"replayed":2}
```

**注意事项**：

- 语义是**整消息重放**（死信行属于消息）：非死信状态的投递行不动；
- 重放是真实发送（不可撤销），成功记审计 `message.replay`。

<a id="get-admin-messages"></a>
#### GET /v1/admin/messages

**用途**：分页浏览消息历史（管理台消息页），支持按内容检索。

**请求参数**（query）：

| 参数 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `status` | string | 否 | 按消息状态过滤（`queued`/`sending`/`sent`/`partially_sent`/`failed`；逗号分隔多状态） |
| `route_id` | string | 否 | 按路由过滤 |
| `q` | string | 否 | **内容检索**：对 payload JSON 文本做大小写不敏感子串匹配，`%` 与 `_` 按字面量（不是通配符）；可与 `status`/`route_id` 组合 |
| `limit` / `offset` | int | 否 | 分页（见 [分页约定](#pagination)，limit 上限 200） |

> **性能声明**：`q` 是**慢检索**（payload 文本 LIKE 全表扫描，无索引），
> 适合管理台低频查找；**生产大数据量建议外部检索**（ES/Meili 等），
> 不要依赖它做高频或长列表查询。

**返回值**（200）：`MessageSummary` **裸数组**（注意：本端点无 `items/total` 外壳）。

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 消息 ID |
| `route_id` | string | 路由 ID |
| `status` | string | 消息状态 |
| `priority` | string | 优先级 |
| `idempotency_key` | string? | 幂等键 |
| `created_at` / `updated_at` | string | 时间戳 |

错误：`500`。

**curl 示例**：

```bash
curl.exe -sS "$BASE/v1/admin/messages?status=failed&route_id=r-demo&limit=20&offset=0" \
  -H "Authorization: Bearer $TOKEN"
```

<a id="get-dead-letters"></a>
#### GET /v1/admin/dead-letters

**用途**：列死信投递（`status=dead`，`updated_at` 新→旧），运维排障与批量重放入口。

**请求参数**（query）：`limit` / `offset`（见 [分页约定](#pagination)）。

**返回值**（200）：`{"items":[…],"total":N,"limit":L,"offset":O}`，`items[]` 为 `DeadLetter`：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 投递行 ID |
| `message_id` | string | 所属消息（重放用它调 `POST /v1/messages/{id}/replay`） |
| `channel_id` / `provider_id` | string | 渠道与插件 |
| `attempts` / `max_attempts` | int | 尝试次数 / 上限 |
| `last_error` | string | 最后一次错误 |
| `created_at` / `updated_at` | string | 时间戳 |

错误：`500`。

**curl 示例**：

```bash
curl.exe -sS "$BASE/v1/admin/dead-letters?limit=50&offset=0" -H "Authorization: Bearer $TOKEN"
```

**注意事项**：重放走 `POST /v1/messages/{id}/replay`（按消息整重放），
本端点只读。

<a id="post-assets"></a>
#### POST /v1/assets

**用途**：上传附件进资产库（内容寻址），把返回的 `url` 放进消息 `attachments`：

```text
"attachments": [{ "type": "image", "url": "https://push.example.com/v1/assets/ast_3fa2…", "name": "chart.png" }]
```

**请求**：`multipart/form-data`，字段 `file`：

| 约束 | 说明 |
|---|---|
| 大小 | ≤5 MB（超过 → 413） |
| 类型白名单 | `image/png` / `image/jpeg` / `image/gif` / `image/webp` / `application/pdf` / `text/plain` |
| 类型判定 | **以魔数嗅探为准**（`http.DetectContentType`）；扩展名与客户端 `Content-Type` 不采信，白名单外 → 415 |
| 文件名 | 只存**展示名**（剥离任何路径部分），不落路径；空名回落 `asset` |

**内容寻址与去重**：`id = ast_ + sha256(内容) 前 32 hex`；文件存
`data/assets/<id2>/<id>`（两级目录，`id2` = id 的 hex 前 2 位分片）。
**同内容重复上传返回原条目**：`200`（而非 `201`），保留原展示名与 `created_at`。

**返回值**（201 新建 / 200 重复）：`Asset`：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | `ast_` + 32 hex（内容寻址） |
| `name` | string | 展示名 |
| `mime` | string | 魔数嗅探的 MIME |
| `size` | int | 字节数 |
| `url` | string | 公开只读地址 `/v1/assets/{id}`（可直接进 `attachments.url`） |
| `created_at` | string | 首次入库时间（重复上传不刷新） |

错误：`400`（缺 `file` 字段 / 空文件 / multipart 非法）、`401`（未鉴权）、
`413`（>5MB）、`415`（白名单外）、`500`。

**curl 示例**：

```bash
curl.exe -sS -X POST $BASE/v1/assets -H "Authorization: Bearer $TOKEN" -F "file=@chart.png"
# → 201 {"id":"ast_3fa2…","name":"chart.png","mime":"image/png","size":1234,"url":"/v1/assets/ast_3fa2…","created_at":"…"}
```

<a id="get-asset"></a>
#### GET /v1/assets/\{id\}

**用途**：公开只读取附件字节 —— **免鉴权**（auth 白名单，前端 `<img>` 直连 /
渠道侧拉取均无需凭据）。

| 情况 | 状态码 | 响应 |
|---|---|---|
| 存在 | 200 | 文件字节；`Content-Type` = 入库 MIME；`Cache-Control: public, max-age=31536000, immutable`（内容寻址不可变，永久强缓存） |
| id 非法 / 不存在 | 404 | `{"error":"资产不存在"}` |

<a id="get-admin-assets"></a>
#### GET /v1/admin/assets

**用途**：资产列表分页（管理台附件库页）。参数 `limit` / `offset`
（见 [分页约定](#pagination)）。

**返回值**（200）：`{"items":[Asset, …],"total":N,"limit":L,"offset":O}`
（`created_at` 新→旧；`Asset` 形状见 [`POST /v1/assets`](#post-assets)）。

<a id="delete-asset"></a>
#### DELETE /v1/admin/assets/\{id\}

**用途**：删除资产（元数据 + 文件；文件与空分片目录清理为 best-effort）。

返回 `204`；`400`（id 格式非法）；`404`（不存在）。删除后公开读即 404。
> 注意：已发送消息的 `attachments.url` 不会跟随失效——删除前确认无在用引用。

<a id="api-channels"></a>
### 2.3 渠道

渠道 = 插件（Provider）的一个配置实例：`provider_id` + `config`（凭证/默认目标/选项）。
写操作统一校验：`id` 匹配 `^[a-z][a-z0-9-]{1,63}$`（与插件 ID 同规则）、
`provider_id` 对应插件必须已安装、`config` 必须过插件的 `config.schema.json` 校验。

**渠道对象**（`Channel`，创建/详情/更新响应同形）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 渠道 ID |
| `provider_id` | string | 插件 ID |
| `name` | string | 显示名 |
| `config` | object | 插件配置（原样 JSON）；可含 `default_target`、限流/熔断参数（见下） |
| `enabled` | bool | 是否启用（缺省 `true`） |
| `version` | int | 乐观版本号，每次更新 +1 |
| `created_at` / `updated_at` | string | 时间戳 |

`config` 里的**平台级可选键**（引擎读取，插件不感知）：
`rate_per_sec`（限流速率）、`rate_burst`（突发容量）、`breaker_failures`（熔断阈值）、
`breaker_cooldown_s`（冷却秒数）、`default_target`（缺省接收方）。

<a id="get-channels"></a>
#### GET /v1/admin/channels

**用途**：列全部渠道。

**请求参数**：无。 **返回值**（200）：`Channel` 数组；`500`。

```bash
curl.exe -sS $BASE/v1/admin/channels -H "Authorization: Bearer $TOKEN"
```

<a id="post-channels"></a>
#### POST /v1/admin/channels

**用途**：创建渠道。

**请求参数**（body）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `id` | string | 是 | 渠道 ID，`^[a-z][a-z0-9-]{1,63}$` |
| `provider_id` | string | 是 | 已安装插件 ID，否则 `400 插件 xxx 未安装` |
| `name` | string | 是 | 显示名 |
| `config` | object | 否 | 插件配置（缺省 `{}`，须过插件 schema 校验） |
| `enabled` | bool | 否 | 缺省 `true` |

**返回值**（201）：`Channel` 对象。错误：`400`（校验失败，如 `渠道配置校验失败: …`）；`409` ID 冲突；`500`。

```bash
curl.exe -sS -X POST $BASE/v1/admin/channels \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"ch-demo","provider_id":"webhook","name":"演示渠道","config":{"endpoint":"https://example.com/hook","method":"POST","default_target":"ops"}}'
```

**注意事项**：`config` 含凭证——管理面存储/展示会按插件 schema 的 `x-secret` 脱敏，
日志不落明文。

<a id="get-channel"></a>
#### GET /v1/admin/channels/\{id\}

**用途**：渠道详情。 **请求参数**：路径 `id`。
**返回值**（200）：`Channel` 对象；`404`；`500`。

```bash
curl.exe -sS $BASE/v1/admin/channels/ch-demo -H "Authorization: Bearer $TOKEN"
```

<a id="put-channel"></a>
#### PUT /v1/admin/channels/\{id\}

**用途**：全量更新渠道（**路径 ID 优先**，body 里的 `id` 被忽略）。`version` 自动 +1。

**请求参数**（body）：同创建（`id` 可省略；`enabled` 缺省按 `true` 处理）。

**返回值**（200）：更新后的 `Channel` 对象。错误：`400`/`404`/`409`/`500`。

```bash
curl.exe -sS -X PUT $BASE/v1/admin/channels/ch-demo \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"provider_id":"webhook","name":"演示渠道-改","config":{"endpoint":"https://example.com/hook2","method":"POST"},"enabled":true}'
```

**注意事项**：更新即热生效；在途投递仍用入队时的配置快照。

<a id="delete-channel"></a>
#### DELETE /v1/admin/channels/\{id\}

**用途**：删除渠道。 **返回值**：`204`；`404`；`409` `渠道仍被路由引用，请先解除绑定`；`500`。

```bash
curl.exe -sS -X DELETE $BASE/v1/admin/channels/ch-demo -H "Authorization: Bearer $TOKEN"
```

<a id="post-channel-test"></a>
#### POST /v1/admin/channels/{id}/test

**用途**：对渠道做一次**真实试发**（不可撤销），返回脱敏报告，用于配置验收。

**请求参数**（body，可整体省略）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `target` | string | 否 | 试发接收方（缺省用渠道 `default_target`） |
| `payload` | object | 否 | 试发负载；缺省发一条固定测试消息（`title`=`"Herald 测试消息"`） |

**返回值**（200）：`TestReport`（plugin-spec §10）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `ok` | bool | 试发是否成功 |
| `request` | string? | **脱敏后**的请求摘要（凭证打码） |
| `response` | string? | 截断的响应摘要（状态码 + 正文前缀） |
| `external_id` | string? | 对端业务 ID |
| `error` | string? | 失败原因（`ok=false` 时） |

错误：`400`（body 非法 / 插件未安装或已禁用）；`404` 渠道不存在；`500` `试发失败: …`。

```bash
curl.exe -sS -X POST $BASE/v1/admin/channels/ch-demo/test \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"target":"ops","payload":{"title":"试发","content":"test-send 验证"}}'
```

**注意事项**：本端点会**真实发出**一条消息（不可撤销）；`ok:false` 是"试发失败"的正常报告（200），
HTTP 500 只在平台自身出错时出现。接收方与真实投递同语义：请求体 `target` → 渠道配置 `default_target`；
两者都没有时，按 target 定位收件人的插件（邮件 / 短信 / QQ 等）会在 `error` 里说明原因（例如
`收件人为空：email 渠道需要消息 target（收件人邮箱）`）。

<a id="get-channel-health"></a>
#### GET /v1/admin/channels/{id}/health

**用途**：单渠道健康度（熔断器快照，policy-spec §6/§7）。

**返回值**（200）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `channel_id` / `provider_id` / `enabled` | — | 渠道标识与启用态 |
| `breaker` | object | `{"state":"closed|open|half-open","consecutive_failures":N,"opened_at":"…?","last_outcome":"…?"}` |

错误：`404`；`500`。

```bash
curl.exe -sS $BASE/v1/admin/channels/ch-demo/health -H "Authorization: Bearer $TOKEN"
```

<a id="get-all-health"></a>
#### GET /v1/admin/health

**用途**：全部渠道健康度一览（上式对象的数组）。

```bash
curl.exe -sS $BASE/v1/admin/health -H "Authorization: Bearer $TOKEN"
# → [{"channel_id":"ch-demo","provider_id":"webhook","enabled":true,"breaker":{"state":"closed","consecutive_failures":0}}, …]
```

<a id="api-routes"></a>
### 2.4 路由与工作流

路由把「消息」导向「渠道」：绑定渠道集 + 投递策略（`strategy`），
或直接携带工作流定义（`workflow`，PipelineSpec DSL）。`POST /v1/notify` 只传 `route_id` 即可。

**路由对象**（`Route`）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 路由 ID |
| `name` | string | 显示名 |
| `strategy` | object\|string | 策略对象（policy-spec §2）或旧式字符串如 `"fanout"`；缺省 `"fanout"` |
| `workflow` | object? | PipelineSpec DSL（完整文档或裸 `spec`，见 [pipeline-dsl](/workflow/)）；非空走工作流执行 |
| `channel_ids` | string[] | 绑定渠道（工作流路由会自动并入 `send` 节点引用的渠道） |
| `enabled` | bool | 缺省 `true` |
| `version` | int | 每次更新 +1 |
| `created_at` / `updated_at` | string | 时间戳 |

**strategy 对象字段**（按 `type` 取用；时长接受 `"5m"` 字符串或纳秒数值）：

| 字段 | 类型 | 适用 | 说明 |
|---|---|---|---|
| `type` | string | 必填 | `fanout`（缺省）/ `failover` / `weighted` / `canary` / `quorum` / `conditional` |
| `order` | string[] | failover | 备选顺序（缺省=绑定顺序）；未绑定渠道被忽略 |
| `weights` | `map<string,int>` | weighted | `channel_id → 权重(>0)`，每条消息加权随机选一个 |
| `percent` | int | canary | 走灰度渠道的流量百分比 |
| `primary` | string | canary | 主渠道 |
| `canary` | string[] | canary | 灰度渠道列表 |
| `k` | int | quorum | 成功数阈值（缺省=全部） |
| `cases` | `[{when,channels}]` | conditional | 按序求值 `when` 表达式，首个为真取其 `channels` |
| `default_channels` | string[] | conditional | 全假兜底渠道 |
| `delay` | duration | 通用 | 全部投递延迟（与 `schedule_at` 取较晚者） |
| `dedup_window` | duration | 通用 | 去重窗口（缺省键=route_id） |
| `dedup_key_expr` | string | 通用 | 去重键表达式（环境：`payload/variables/priority/target`） |
| `quiet_hours` | `{start,end,behavior,tz}` | 通用 | 免打扰，`behavior` 目前仅 `hold`（挂起到窗口结束）；可跨午夜，`tz` 缺省服务器时区 |

**创建/更新的校验规则**（`validateRoute`）：`id` 格式同渠道；`name` 必填；
策略引用的渠道必须在 `channel_ids` 内（防拼写错误静默丢通知）；
`workflow` 非空时先 JSON 解析再 `flow.Validate` 结构校验，并把 `send` 节点引用的
渠道**自动并入** `channel_ids`（保证列表展示与实际投递一致）；
`channel_ids` 不能为空（或由 workflow 提供）；每个渠道必须存在。

<a id="get-routes"></a>
#### GET /v1/admin/routes

**用途**：列全部路由。 **返回值**（200）：`Route` 数组；`500`。

```bash
curl.exe -sS $BASE/v1/admin/routes -H "Authorization: Bearer $TOKEN"
```

<a id="post-routes"></a>
#### POST /v1/admin/routes

**用途**：创建路由。

**请求参数**（body）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `id` | string | 是 | 路由 ID（同渠道 ID 规则） |
| `name` | string | 是 | 显示名 |
| `strategy` | object\|string | 否 | 缺省 `"fanout"` |
| `workflow` | object | 否 | 工作流 DSL；提供时走工作流执行 |
| `channel_ids` | string[] | 条件 | 不能为空（除非 workflow 的 send 节点已带渠道） |
| `enabled` | bool | 否 | 缺省 `true` |

**返回值**（201）：`Route` 对象。错误：`400`（校验失败，如 `策略引用了未绑定的渠道 xxx`、`工作流校验失败: …`、`渠道 xxx 不存在`）；`409` ID 冲突；`500`。

**curl 示例（failover 备选链）**：

```bash
curl.exe -sS -X POST $BASE/v1/admin/routes \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"r-demo","name":"演示路由","strategy":{"type":"failover","order":["ch-sms","ch-demo"],"dedup_window":"5m"},"channel_ids":["ch-sms","ch-demo"]}'
```

**curl 示例（conditional 条件分支）**：

```jsonc
// body.json —— 表达式内有单引号，建议写进文件发送，任何 shell 都不用转义
{
  "id": "r-alert",
  "name": "告警路由",
  "strategy": {
    "type": "conditional",
    "cases": [
      {"when": "priority == 'urgent' || payload.severity == 'P1'", "channels": ["ch-sms"]}
    ],
    "default_channels": ["ch-demo"]
  },
  "channel_ids": ["ch-sms", "ch-demo"]
}
```

```bash
curl.exe -sS -X POST $BASE/v1/admin/routes \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d @body.json
```

<a id="get-route"></a>
#### GET /v1/admin/routes/\{id\}

**用途**：路由详情。 **返回值**（200）：`Route`；`404`；`500`。

```bash
curl.exe -sS $BASE/v1/admin/routes/r-demo -H "Authorization: Bearer $TOKEN"
```

<a id="put-route"></a>
#### PUT /v1/admin/routes/\{id\}

**用途**：全量更新路由（路径 ID 优先）。`version` +1；**立即影响后续投递**，在途消息用旧策略快照。

**请求参数**（body）：同创建。 **返回值**（200）：`Route`；`400`/`404`/`409`/`500`。

```bash
curl.exe -sS -X PUT $BASE/v1/admin/routes/r-demo \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"演示路由-改","strategy":"fanout","channel_ids":["ch-demo"],"enabled":true}'
```

<a id="delete-route"></a>
#### DELETE /v1/admin/routes/\{id\}

**用途**：删除路由。 **返回值**：`204`；`404`；`500`。

```bash
curl.exe -sS -X DELETE $BASE/v1/admin/routes/r-demo -H "Authorization: Bearer $TOKEN"
```

<a id="get-route-runs"></a>
#### GET /v1/admin/routes/{id}/runs

**用途**：列该路由的工作流运行，分页（`?limit=&offset=`，`limit` 缺省 50、上限 200；按 `created_at` 新→旧）。

**返回值**（200）：`{items, total, limit, offset}`，`items` 为 `Run` 数组：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 运行 ID |
| `route_id` / `message_id` | string | 所属路由 / 触发消息 |
| `status` | string | `queued`/`running`/`waiting`/`succeeded`/`failed`/`cancelled` |
| `error` | string? | 失败原因 |
| `wake_at` | string? | 延迟/免打扰挂起的唤醒时刻 |
| `input` | object? | 触发输入（payload/variables/params/targets/priority） |
| `created_at` / `updated_at` | string | 时间戳 |

错误：`500`。

```bash
curl.exe -sS $BASE/v1/admin/routes/r-demo/runs -H "Authorization: Bearer $TOKEN"
```

<a id="post-route-dry-run"></a>
#### POST /v1/admin/routes/{id}/dry-run

**用途**：工作流干跑——内存虚拟执行整个 run（mock 投递），逐节点给预览，零写入。

**请求参数**（body，可整体省略）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `payload` | object | 否 | 模拟消息负载 |
| `variables` | object(string→string) | 否 | 模拟变量 |
| `targets` | array | 否 | 模拟接收方 `[{kind,id}]` |
| `priority` | string | 否 | 模拟优先级 |

**返回值**（200）：`{"nodes":[NodePreview…]}`（顺序同 DSL `nodes`）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` / `type` | string | 节点 ID 与类型 |
| `status` | string | 虚拟推演状态（`succeeded`/`skipped`/`failed`…） |
| `output_preview` | string? | 输出预览（截断 512 字节） |
| `error` | string? | 节点错误 |
| `would_send` | string[]? | `send` 节点：将投递的渠道 ID |

错误：`400`（`该路由没有工作流定义，无法干跑` / `干跑失败: …`）；`404` 路由不存在；`500`。

```bash
curl.exe -sS -X POST $BASE/v1/admin/routes/r-wf/dry-run \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"payload":{"severity":"P1","title":"磁盘告警"},"priority":"urgent"}'
```

**注意事项**：仅工作流路由可用（普通策略路由请用 `POST /v1/notify {"dry_run":true}`）。

<a id="get-run"></a>
#### GET /v1/admin/runs/\{id\}

**用途**：运行详情（含节点级输出，断点续跑与排障用）。

**返回值**（200）：

```text
{"run": {…Run…}, "nodes": [{…NodeRun…}]}
```

`NodeRun`：`{node_id, status, iteration, output?, error?, started_at?, finished_at?}`，
`status` ∈ `pending`/`running`/`waiting`/`succeeded`/`failed`/`skipped`。
错误：`404`；`500`。

```bash
curl.exe -sS $BASE/v1/admin/runs/run_abc123 -H "Authorization: Bearer $TOKEN"
```

<a id="post-workflow-validate"></a>
#### POST /v1/admin/workflow/validate

**用途**：静态校验工作流 DSL（编辑器"校验"按钮、NL 生成结果验证都走这里）：
schema + 图连通 + 表达式编译 + 语义 + 护栏检查（pipeline-dsl §9）。

**请求参数**（body）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `workflow` | object | 是 | 完整 DSL 文档（`{apiVersion,kind,metadata,spec}`）或裸 `spec` 对象 |

**返回值**（200）：`{"valid": true}`；错误：`400`（`缺少 workflow 字段` / `工作流定义解析失败: …` / 校验错误原文）。

```bash
curl.exe -sS -X POST $BASE/v1/admin/workflow/validate \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"workflow":{"trigger":{"type":"api"},"nodes":[{"id":"s1","type":"send","with":{"channel":"ch-demo"}}],"edges":[]}}'
```

<a id="api-plugins"></a>
### 2.5 插件

插件 = 一种通知方式（Provider），`.heraldplugin`（zip 包）格式，
规范见 [docs/specs/plugin-spec.md](/plugins/development)。生命周期全部热生效。

**插件对象**（`PluginInfo`）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 插件 ID |
| `name` | string | 显示名 |
| `version` | string | 语义化版本 |
| `runtime` | string | `declarative` / `script-js`（`builtin` 为保留位） |
| `mode` | string | `outbound` / `hosted` |
| `description` | string? | 描述 |
| `capabilities` | string[]? | `text`/`markdown`/`card`/`attachment`/`scheduled`/`read-receipt` |
| `permissions` | object? | 权限声明（`http`/`crypto`/`render`/`smtp`/`hosts`…） |
| `enabled` | bool | 启用态（`.disabled` 标记持久化） |
| `config_schema` | object? | 渠道配置的 JSON Schema（管理台自动表单用） |

<a id="get-plugins"></a>
#### GET /v1/admin/plugins

**用途**：列已安装插件。 **返回值**（200）：`PluginInfo` 数组。

```bash
curl.exe -sS $BASE/v1/admin/plugins -H "Authorization: Bearer $TOKEN"
```

<a id="get-plugin-readme"></a>
#### GET /v1/admin/plugins/{id}/readme

**用途**：返回插件自带 README 的 markdown 原文（管理台用内置渲染器展示）。

**请求参数**：路径 `id`（插件 ID）。 **返回值**（200）：`{"id":"…","readme":"…"}`
（无 README 时 `readme` 为空串）；`404` 插件不存在；`500`。

```bash
curl.exe -sS $BASE/v1/admin/plugins/webhook/readme -H "Authorization: Bearer $TOKEN"
```

<a id="post-plugins"></a>
#### POST /v1/admin/plugins

**用途**：安装/升级插件——**请求体即 `.heraldplugin` zip 字节**（非 JSON）。

**请求参数**（body）：zip 字节流，建议头 `Content-Type: application/zip`；上限 **8 MB**
（单文件 ≤4MB、条目 ≤200、解压总量 ≤8MB，zip-slip/符号链接全防）。

**返回值**（201）：精简 `PluginInfo`（`id`/`name`/`version`/`mode`/`enabled:true`）。

错误：`400`（`请求体为空：请上传 .heraldplugin（zip）` / `安装失败: …` 包损坏或校验失败）；
`409`（版本冲突或重复安装：同 id 须**严格更高版本**才升级）；`500`。

```bash
curl.exe -sS -X POST $BASE/v1/admin/plugins \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/zip" \
  --data-binary @my-push.heraldplugin
```

**注意事项**：升级时在途投递继续用旧版本配置快照，新投递用新版本。

<a id="post-plugin-enable"></a>
#### POST /v1/admin/plugins/{id}/enable

**用途**：启用插件。 **返回值**（200）：`{"id":"…","version":"…","enabled":true}`；
`404` 未安装；`400` 其他错误。

```bash
curl.exe -sS -X POST $BASE/v1/admin/plugins/my-push/enable -H "Authorization: Bearer $TOKEN"
```

<a id="post-plugin-disable"></a>
#### POST /v1/admin/plugins/{id}/disable

**用途**：禁用插件（`.disabled` 标记持久化，重启保持）。 **返回值**：`204`；`404`；`400`。

```bash
curl.exe -sS -X POST $BASE/v1/admin/plugins/my-push/disable -H "Authorization: Bearer $TOKEN"
```

<a id="delete-plugin"></a>
#### DELETE /v1/admin/plugins/\{id\}

**用途**：卸载插件。 **返回值**：`204`；`404`；`409` `插件仍被渠道 xxx 引用，请先删除或迁移该渠道`。

```bash
curl.exe -sS -X DELETE $BASE/v1/admin/plugins/my-push -H "Authorization: Bearer $TOKEN"
```

<a id="api-market"></a>
### 2.6 插件市场

从 Git 仓库识别、登记、安装插件。支持 GitHub、Gitee 与自建 Git（Gitea、GitLab、Gogs）：

- 地址形如 `https://{host}/{owner}/{repo}`（`.git` 后缀可省），可带 `/tree/<branch>`
  （GitLab 的 `/-/tree/`、Gitea 的 `/src/branch/` 同样识别）；省略分支时按平台默认分支探测
  （GitHub 与自建 Git 用 `main`，Gitee 用 `master`，默认分支 404 会回退另一条主干名）。
- 识别以**仓库归档里的每个 `plugin.yaml`** 为解析点：官方仓库的 `plugins/` 与社区仓库的
  `community/` 都会被一次性识别，不需要把地址指到子目录。
- 发布包首次启动会预置官方源（GitHub 主站 + Gitee 镜像），可用配置 `market.sources`
  或环境变量 `HERALD_MARKET_SOURCES` 换成自建 Git；源列表为空时才会写入，之后以管理台为准。
- **签名**：市场安装是把仓库源码现场重打包，源码树里没有 `SIGNATURE`，因此默认放行「缺签名」
  并在结果/审计里标记 `signed=false`、「未签名·市场来源」；带签名但校验失败（哈希不符、
  不受信公钥）仍然拒绝。需要市场来源也必须签名时设 `market.require_signature=true`。
  上传 `.heraldplugin` 的路径始终严格验签，不受该开关影响。

**市场源对象**（`MarketSource`）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string? | 源 ID（`resolve` 不落库时无此字段） |
| `url` | string | 仓库地址 |
| `host` / `owner` / `repo` / `branch` | string | 解析出的仓库坐标（`branch` 从 URL 现解析） |
| `last_error` | string? | 最近识别失败原因（识别失败也返回 200 + 此字段） |
| `last_checked_at` / `created_at` | string? | 时间戳 |
| `plugins` | array? | 仓库插件清单 `[{id,name,version,description?,installed_version?,up_to_date?}]`（列表接口不含） |

<a id="post-market-resolve"></a>
#### POST /v1/admin/market/resolve

**用途**：识别仓库的插件清单（**不落库**），安装前先看有什么。

**请求参数**（body）：`{"url": "https://github.com/org/repo"}`。

**返回值**（200）：`MarketSource`（含 `plugins`）。错误：`400`（URL 非法 / `仓库地址不合法`）。
识别失败（网络/404）也返回 200，`last_error` 带原因（形状不变，便于前端内联展示）。

```bash
curl.exe -sS -X POST $BASE/v1/admin/market/resolve \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"url":"https://github.com/hi-mr-wind/plugins"}'
```

<a id="get-market-sources"></a>
#### GET /v1/admin/market/sources

**用途**：列已登记市场源；`plugins` 为最近一次识别结果的缓存（从未识别过的源为空，可点刷新）。 **返回值**（200）：`MarketSource` 数组；`500`。

```bash
curl.exe -sS $BASE/v1/admin/market/sources -H "Authorization: Bearer $TOKEN"
```

<a id="post-market-sources"></a>
#### POST /v1/admin/market/sources

**用途**：登记市场源（解析 host/owner/repo 落库）。

**请求参数**（body）：`{"url": "…"}`。 **返回值**（201）：`MarketSource`；`400`/`409`/`500`。

```bash
curl.exe -sS -X POST $BASE/v1/admin/market/sources \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"url":"https://github.com/hi-mr-wind/plugins"}'
```

<a id="post-market-refresh"></a>
#### POST /v1/admin/market/sources/{id}/refresh

**用途**：重新识别该源并刷新 `last_checked_at`/`last_error`（识别失败也刷新记录）。

**返回值**（200）：`MarketSource`（含 `plugins`）；`404`/`500`。

```bash
curl.exe -sS -X POST $BASE/v1/admin/market/sources/src_abc123/refresh -H "Authorization: Bearer $TOKEN"
```

<a id="post-market-install"></a>
#### POST /v1/admin/market/sources/{id}/install

**用途**：从市场源下载并安装指定插件。

**请求参数**（body）：`{"plugin_id": "my-push"}`（必填非空）。

**返回值**（200）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 插件 ID |
| `version` | string | 安装的版本 |
| `updated` | bool | 是否为升级（false=全新安装） |

错误：`400`（`plugin_id 不能为空` / 下载、校验、版本低于已装等失败原文）；`404` 源不存在；`500`。

```bash
curl.exe -sS -X POST $BASE/v1/admin/market/sources/src_abc123/install \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"plugin_id":"my-push"}'
```

**注意事项**：只用可信仓库——安装即执行插件代码（沙箱与权限模型见 plugin-spec §8）。

<a id="post-market-install-batch"></a>
#### POST /v1/admin/market/sources/{id}/install_batch

**用途**：从同一市场源批量安装/更新多个插件 —— 归档只下载一次，逐个重打包、验签、安装。
单个插件失败不影响其它插件（原因记在该条结果里），整体仍返回 200。

**请求参数**（body）：`{"plugin_ids": ["my-push", "other-push"]}`（必填非空；重复 id 自动去重）。

**返回值**（200）：`{"results":[{"id":"my-push","version":"1.2.0","updated":true},{"id":"other-push","error":"版本 0.9.0 低于已装 1.0.0"}]}`。

| 字段 | 类型 | 说明 |
|---|---|---|
| `results[].id` | string | 插件 ID |
| `results[].version` / `updated` | string? / bool? | 成功时的版本与是否升级 |
| `results[].error` | string? | 该插件失败原因（成功时为空） |

错误：`400`（`plugin_ids 不能为空` / 归档下载、解析等整体失败）；`404` 源不存在；`500`。

```bash
curl.exe -sS -X POST $BASE/v1/admin/market/sources/src_abc123/install_batch \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"plugin_ids":["my-push","other-push"]}'
```

**注意事项**：与单个安装共用同一条验签与版本闸门。

<a id="delete-market-source"></a>
#### DELETE /v1/admin/market/sources/\{id\}

**用途**：删除市场源（不影响已装插件）。 **返回值**：`204`；`404`；`500`。

```bash
curl.exe -sS -X DELETE $BASE/v1/admin/market/sources/src_abc123 -H "Authorization: Bearer $TOKEN"
```

<a id="api-ops"></a>
### 2.7 运维

<a id="get-settings"></a>
#### GET /v1/admin/settings

**用途**：读取全部全局设置（缺失键给默认值，固定 16 键固定顺序）。

**返回值**（200）：`{"settings": [{"key":"…","value":"…"}, …]}`。

**16 键表**（`PUT` 的值域与缺省同表）：

| key | 值域 | 缺省 | 说明 |
|---|---|---|---|
| `breaker_failure_threshold` | 正整数 | `5` | 连续失败开路阈值 |
| `breaker_cooldown_s` | 正数（秒，可小数） | `30` | 开路冷却秒数 |
| `rate_burst_default` | 正整数 | `100` | 限流缺省突发容量 |
| `log_level` | `debug`\|`info`\|`warn`\|`error` | `info` | 日志级别 |
| `mcp_enabled` | `true`\|`false` | `true` | MCP HTTP 端点开关（`false` → `/mcp` 返回 503） |
| `alert_enabled` | `true`\|`false` | `false` | 告警联动总开关（死信/失败率越限走 `alert_route_id` 路由发告警） |
| `alert_route_id` | 任意串（可空） | 空 | 告警消息走的路由 ID |
| `alert_dead_letter_threshold` | 非负整数（0=关） | `5` | 统计窗口内死信数阈值 |
| `alert_failure_rate_threshold` | 0-100 整数（0=关） | `30` | 统计窗口失败率百分比阈值 |
| `alert_window_minutes` | 非负整数 | `10` | 告警统计窗口（分钟） |
| `alert_cooldown_minutes` | 非负整数 | `30` | 告警抑制窗口（分钟） |
| `retention_action` | `delete`\|`archive`\|`upload` | `delete` | 过期数据动作：删除 / 冷备到目录 / 上传 URL |
| `retention_keep_days` | 非负整数（0=关） | `30` | 按时间保留天数 |
| `retention_keep_count` | 非负整数（0=关） | `0` | 按条数保留最新 N 条 |
| `retention_target` | 任意串（可空） | 空 | `archive` 填目录；`upload` 填 URL |
| `retention_interval_minutes` | 非负整数 | `60` | 保留任务检查周期（分钟） |

```bash
curl.exe -sS $BASE/v1/admin/settings -H "Authorization: Bearer $TOKEN"
```

<a id="put-settings"></a>
#### PUT /v1/admin/settings

**用途**：更新设置，落库并**热生效**（熔断/限流/日志级别即时应用；`mcp_enabled` 每请求读取；
告警联动与数据保留由后台任务按周期读取生效）。

**请求参数**（body）：

```json
{"settings": [{"key": "breaker_failure_threshold", "value": "8"}]}
```

**返回值**（200）：合并默认值后的完整 `{"settings":[…]}`。
错误：`400`（请求体非法 / `设置 xxx 需为正整数` / `需为 debug|info|warn|error` / `需为 true|false` / `未知设置键`）；`500`。

```bash
curl.exe -sS -X PUT $BASE/v1/admin/settings \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"settings":[{"key":"log_level","value":"debug"},{"key":"mcp_enabled","value":"true"}]}'
```

<a id="get-metrics-summary"></a>
#### GET /v1/admin/metrics/summary

**用途**：窗口内投递指标汇总（管理台首页图表）。

**请求参数**（query）：`window` = `1h`/`24h`/`7d`（缺省 `24h`，非法值 400）。

**返回值**（200）：

| 字段 | 类型 | 说明 |
|---|---|---|
| `window` | string | 窗口 |
| `totals` | object | `{sent, retried, dead, suppressed}` |
| `success_rate` / `avg_latency_ms` | number | 全局成功率 / 平均延迟 |
| `buckets` | array | 时序桶 `[{t, sent, retried, dead}]`（`t` 为 Unix 秒） |
| `channels` | array | 按渠道 `[{channel_id, sent, dead, success_rate, avg_latency_ms}]` |

```bash
curl.exe -sS "$BASE/v1/admin/metrics/summary?window=24h" -H "Authorization: Bearer $TOKEN"
```

**注意事项**：内存时序汇总，服务重启后从零累计。

<a id="get-logs"></a>
#### GET /v1/admin/logs

**用途**：最近系统日志（slog 文本行，含访问日志 `http method=… path=… status=…`）。

**请求参数**（query）：`limit`（返回最近 N 行；`<=0` 返回全部留存，环形缓冲缺省容量 2000 行）。

**返回值**（200）：`{"lines": ["…", …]}`（旧→新）。

```bash
curl.exe -sS "$BASE/v1/admin/logs?limit=100" -H "Authorization: Bearer $TOKEN"
```

<a id="get-audit"></a>
#### GET /v1/admin/audit

**用途**：审计日志（写操作留痕，新→旧）。

**请求参数**（query）：`limit` / `offset`（见 [分页约定](#pagination)）。

**返回值**（200）：`{"items":[…],"total":N,…}`，`items[]` 为 `Audit`：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | string | 审计 ID |
| `at` | string | 时间 |
| `actor` | string | 操作者（用户名 / API Key 名 / `master_key`；未鉴权场景可由 `X-Actor` 头指定） |
| `action` | string | 如 `notify.send`、`message.replay`、`auth.login`、`api_key.create`、`channel.update`、`route.delete`、`plugin.install`、`market.install` |
| `target_type` / `target_id` | string | 目标对象类型与 ID |
| `detail` | string? | 补充信息 |

```bash
curl.exe -sS "$BASE/v1/admin/audit?limit=50&offset=0" -H "Authorization: Bearer $TOKEN"
```

<a id="get-healthz"></a>
#### GET /healthz

**用途**：存活检查。**免鉴权。** **返回值**（200）：`{"status":"ok"}`。

```bash
curl.exe -sS $BASE/healthz
```

<a id="get-metrics"></a>
#### GET /metrics

**用途**：Prometheus 指标（`notify_received_total`、`delivery_attempts_total{channel,provider,outcome}`、
`delivery_duration_seconds`、`rate_limited_total`、`breaker_transitions_total`、
`strategy_suppressed_total{reason}` 等，见 policy-spec §7）。返回 Prometheus 文本格式。

```bash
curl.exe -sS $BASE/metrics
```

**注意事项**：默认装配（`cmd/herald`）；未装配 MetricsHandler 时该路由不注册（404）。

<a id="post-mcp"></a>
#### POST /mcp

**用途**：内置 **MCP（Model Context Protocol）Streamable HTTP 端点**——
AI 助手通过 JSON-RPC 2.0 调用与 REST 同一套工具面（路由/渠道/日志/插件运维）。
工具清单、安全模型与 stdio 模式对照见 **[docs/mcp.md](/ai/mcp)**。

**请求参数**：JSON-RPC 2.0 请求体（`initialize` / `tools/list` / `tools/call`…），
头 `Authorization: Bearer <凭据>`（三种凭据均可）、`Content-Type: application/json`、
`Accept: application/json, text/event-stream`。

**返回值**：单条 `application/json` 的 JSON-RPC 响应（无会话模式）；
`401` 鉴权失败；`503` `{"error":"MCP 端点已在设置中禁用"}`（设置 `mcp_enabled=false`，热生效）。

```bash
curl.exe -sS -X POST $BASE/mcp \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}'
```

**注意事项**：写工具遵循 `validate → dry_run → apply`，`notify_send` 缺省只预演；
工具执行继承你的 Bearer 身份记审计。

---

<a id="e2e"></a>
## 3. 端到端示例

一条脚本串起：**登录 → 建渠道 → 建路由 → dry_run → 发送 → 查消息 → 重放死信**。
在 Git Bash / WSL / Linux 下直接跑（Windows 自带 `curl.exe`）；
PowerShell 可按同顺序改用 `Invoke-RestMethod`，字段完全一致。

```bash
#!/usr/bin/env bash
set -e
BASE=http://127.0.0.1:8080
JSON='Content-Type: application/json'

# 0) 登录拿会话 token（种子管理员 admin/123456；must_change_password=true 时先改密）
TOKEN=$(curl.exe -sS -X POST $BASE/v1/auth/login -H "$JSON" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
AUTH="Authorization: Bearer $TOKEN"

# 1) 建渠道（webhook 是官方声明式插件）
curl.exe -sS -X POST $BASE/v1/admin/channels -H "$AUTH" -H "$JSON" \
  -d '{"id":"ch-demo","provider_id":"webhook","name":"演示渠道","config":{"endpoint":"https://example.com/hook","method":"POST","default_target":"ops"}}'
echo

# 2) 建路由并绑定渠道（failover 备选链 + 5 分钟去重窗口）
curl.exe -sS -X POST $BASE/v1/admin/routes -H "$AUTH" -H "$JSON" \
  -d '{"id":"r-demo","name":"演示路由","strategy":{"type":"failover","order":["ch-demo"],"dedup_window":"5m"},"channel_ids":["ch-demo"]}'
echo

# 3) dry_run 预演（零写入：看策略会选中哪些渠道、何时投递）
curl.exe -sS -X POST $BASE/v1/notify -H "$AUTH" -H "$JSON" \
  -d '{"route_id":"r-demo","dry_run":true,"payload":{"title":"hello Herald"}}'
echo

# 4) 真实发送（幂等键防重复）
MSG=$(curl.exe -sS -X POST $BASE/v1/notify -H "$AUTH" -H "$JSON" \
  -H "Idempotency-Key: demo-1" \
  -d '{"route_id":"r-demo","app_id":"demo","payload":{"title":"hello Herald"},"priority":"normal"}' \
  | sed -n 's/.*"message_id":"\([^"]*\)".*/\1/p')
echo "message_id=$MSG"

# 5) 查消息（投递状态 + 每次尝试记录）
curl.exe -sS $BASE/v1/messages/$MSG -H "$AUTH"
echo

# 6) 若出现死信：先看死信列表，再整消息重放
curl.exe -sS "$BASE/v1/admin/dead-letters?limit=10" -H "$AUTH"
echo
curl.exe -sS -X POST $BASE/v1/messages/$MSG/replay -H "$AUTH"
echo
```

**配套小抄**：

- 首次登录 `must_change_password=true` 时补一步改密：
  `POST /v1/auth/change-password {"old_password":"123456","new_password":"<新口令>"}`；
- 同一 `Idempotency-Key` 重发 → `200 {"created":false}`，不产生新消息；
- 想验证"发到哪几个渠道"不用真发：第 3 步的 `preview.channels` 就是答案；
- 工作流路由把第 3 步换成 `POST /v1/admin/routes/{id}/dry-run`，可看到逐节点推演。

---

<a id="rich-message"></a>
## 4. 富消息 payload 指引

`payload` 是**结构化**的（渲染在渠道层），所有渠道共享五个规范键——
完整规范、extras 约定与四渠道对照渲染见 **[docs/message-format.md](/reference/message-format)**，此处只给接入摘要：

| 规范键 | 类型 | 语义 |
|---|---|---|
| `title` | string | 短标题（一行） |
| `content` | string | 纯文本正文——**永远填**，是所有降级路径的兜底 |
| `markdown` | string | 富文本正文（存在即触发富渲染） |
| `card` | object | 卡片装饰 `{image?, link?, link_text?}`（`link_text` 缺省"查看详情"） |
| `attachments` | array | 附件引用数组（与信封字段 `attachments` 同形，**信封字段优先**） |

**发送方三条军规**：

1. `format` 按消息最强形态声明（`text`/`markdown`/`card`/`custom`），
   能力不匹配**不是错误**——渠道按降级矩阵尽力渲染，最差也发出 `content` 纯文本；
2. `content` 永远填（一行摘要即可）；大附件先传对象存储拿公网 URL 再引用；
3. 渠道私有富数据放 `payload.extras.<插件id>`，主 payload 保持可移植。

**降级矩阵摘要**（行=payload 字段，列=渠道，详见 message-format.md §4）：

| 字段 | 钉钉 | 飞书 | 企微 | 邮件 | 短信/QQ | webhook |
|---|---|---|---|---|---|---|
| `markdown` | markdown 正文 | 卡片 markdown 元素 | markdown 正文 | 极简转 HTML | 提纯忽略 | 透传 |
| `card.image` | 图片内嵌 | 原图内嵌 | 降级为 `[图片](url)` | `<img>` 内嵌 | 提纯忽略 | 透传 |
| `card.link` | 链接行 | primary 按钮 | 链接行 | 按钮行 | 提纯忽略 | 透传 |
| `attachments` | 链接列表 | 链接列表 | 链接列表 | 列表/罗列 | 提纯忽略 | 透传 |

> 渲染优先级：**card > markdown > content/title**；
> 任何渠道都不会因为富格式不支持而发不出消息（降级必有兜底）。

---

## 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [integration.md](/api/) | 对接方精简版（发送 API + 结果回调） |
| [message-format.md](/reference/message-format) | payload 规范键、format 与降级矩阵 |
| [plugin-development.md](/plugins/development) | 渠道插件开发（config.schema.json / 试发报告） |
| [mcp.md](/ai/mcp) | `POST /mcp` 的工具面与安全模型 |
| [configuration.md](/guide/configuration) | 启动配置（监听地址 / 鉴权主密钥） |
| [development.md](/reference/development) | 环境变量、启动与测试 |
| [security.md](/architecture/security) | 安全说明 |



