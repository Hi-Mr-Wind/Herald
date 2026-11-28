# Herald（herald）安全审计报告

> 审计范围：HTTP 接入层（internal/api）、鉴权（internal/auth）、插件市场（internal/market）、
> 回调投递（internal/engine/callback.go）、插件运行时（internal/plugin、internal/plugin/scriptjs）。
> 审计与加固日期：2026-11-26。本报告同时是威胁模型与部署硬化清单的长期维护文档。

## 目录

1. [审计矩阵（结论一览）](#1-审计矩阵结论一览)
2. [修复清单（本次已修）](#2-修复清单本次已修)
3. [逐项审计详情](#3-逐项审计详情)
   - 3.1 [登录爆破](#31-登录爆破) · 3.2 [callback_url SSRF](#32-callback_url-ssrf) · 3.3 [凭据泄漏](#33-凭据泄漏)
   - 3.4 [响应头](#34-响应头) · 3.5 [鉴权边界](#35-鉴权边界) · 3.6 [上传/市场](#36-上传市场)
   - 3.7 [配置](#37-配置) · 3.8 [其他发现（CORS/TLS/多实例等）](#38-其他发现)
4. [威胁模型](#4-威胁模型)
5. [部署硬化清单](#5-部署硬化清单)
6. [残余风险与后续建议](#6-残余风险与后续建议)

---

## 1. 审计矩阵（结论一览）

| # | 审计项 | 结论 | 说明 |
|---|--------|------|------|
| 1 | 登录爆破（POST /v1/auth/login 限速） | **已修** | 原无任何频率限制；新增内存令牌桶（每 IP+用户名 10 次/分钟，超 429） |
| 2 | callback_url SSRF | **已修** | 原仅校验 http/https；新增私网/环回/链路本地拒绝 + `allow_private_callbacks` 开关；market 源防护一致性复核通过 |
| 3 | 凭据泄漏（日志/错误/审计） | **已修（部分）** | 复核发现 5 处泄漏面，已全部打码；另有 2 项低风险建议（见 3.3） |
| 4 | 安全响应头 | **已修** | 原无安全头；新增 nosniff / DENY / no-referrer，SSE/WS 豁免 |
| 5 | 鉴权边界 | **已安全（1 项建议）** | 白名单最小、主密钥常数时间比较、hosted 渠道 token 常数时间比较均通过；改密后全量会话作废受 Store 接口限制，给建议 |
| 6 | 上传/市场（zip 炸弹/穿越/README XSS） | **已安全（1 项建议）** | 4MB/200 条/8MB + zip-slip/符号链接拒绝已就位；README 前端 HTML 转义已就位；markdown 链接 scheme 白名单给建议 |
| 7 | 配置（master_key 明文） | **建议** | config.toml 明文主密钥风险，给出 env/文件权限/轮换建议（不在本次改动） |
| 8 | 其他（CORS/TLS/多实例） | **建议** | SSE `ACAO:*` + query token 的取舍、TLS 终止、进程内限流多实例缺口等，见 3.8 与第 5 章 |

---

## 2. 修复清单（本次已修）

| 修复 | 文件 | 测试 |
|------|------|------|
| 登录令牌桶限流（10 次/分钟/IP+用户名，超 429 + Retry-After） | `internal/auth/ratelimit.go`（新增）、`internal/api/auth.go`、`internal/api/server.go` | `internal/auth/ratelimit_test.go`、`internal/api/security_test.go#TestLogin_限流429` |
| callback_url SSRF 校验（私网/环回/链路本地/本机名/DNS 兜底/用户信息拒绝；`HERALD_ALLOW_PRIVATE_CALLBACKS` 开关） | `internal/engine/callback.go`（仅 ValidateCallbackURL 及日志） | `internal/api/security_test.go#TestCallbackURL_*` |
| 安全响应头（nosniff / X-Frame-Options: DENY / Referrer-Policy: no-referrer，SSE/WS 豁免） | `internal/api/middleware.go`、`internal/api/server.go` | `internal/api/security_test.go#TestSecurity_*` |
| 凭据打码（URL/错误文本里的 access_token 等） | `internal/plugin/redact.go`（新增）、`internal/plugin/declarative.go`、`internal/plugin/scriptjs/host.go`、`internal/engine/callback.go` | `internal/plugin/redact_test.go` |

验证：`go test ./internal/api/... ./internal/auth/... ./internal/market/...` 全绿；
`go vet ./internal/...` 与 `gofmt -l` 对本次触及包干净（`internal/store/sqlstore/sqlstore.go`
的 gofmt 欠账属并行任务文件，未触碰）。

---

## 3. 逐项审计详情

### 3.1 登录爆破

**修复前**：`POST /v1/auth/login` 无任何频率限制，攻击者可无限速尝试口令（种子用户
admin/123456 初始口令公开可猜，风险放大）。

**已修**：内存令牌桶（`internal/auth/ratelimit.go`）：
- 键 = 客户端 IP + 用户名（`auth.LoginRateKey`，用户名大小写/空白不敏感）；
- 每键容量 10 令牌、回填速率 10/分钟；无令牌返回 429 + `Retry-After: 60`；
- 限流先于凭据校验（失败请求同样耗额度，爆破无法绕过）；
- 键表有界（4096 桶上限 + 空闲 10 分钟回收 + 随机逐出），恶意放大键名不耗尽内存。

**残余与建议**：
- 限流是**进程内**的：多实例部署各自计数（见 3.8）；网关层按 IP 限速可弥补；
- 不信任 `X-Forwarded-For`（可伪造）：反代部署需在网络层保证来源可信；
- 可选增强：登录失败告警、全局限速、口令强度策略（当前最小长度 6 位偏弱，建议 ≥12）。

### 3.2 callback_url SSRF

**修复前**：`POST /v1/notify` 的 `callback_url` 只校验「http/https + 主机非空」，
服务端会向任意 URL 发 POST —— 内网探测、打内部服务（Redis/元数据端点/内网 API）的跳板。

**已修**（`internal/engine/callback.go` 的 `ValidateCallbackURL`，入队前调用）：
- 拒绝私网（RFC1918）/环回/链路本地/未指定/组播地址（IPv4、IPv6 及 IPv4-mapped）；
- 拒绝本机/内网主机名：`localhost`、`*.localhost`、`*.local`、`*.internal`、`ip6-localhost`；
- 非字面 IP 做一次 DNS 解析兜底：解析到内网地址即拒（解析失败不拦截——域名可能
  暂不可解析，投递失败自会重试放弃）；
- 拒绝 URL 内嵌用户信息（`user:pass@`）；
- 放行例外：全局设置键 **`allow_private_callbacks=true`**（设置机制归 b-metrics，尚未
  接入前用环境变量过渡：`HERALD_ALLOW_PRIVATE_CALLBACKS=true/1/yes`）。默认拒绝。

**一致性复核**：market 源 URL 防护（`internal/market`）本就完整——仅收 github.com/gitee.com、
owner/repo/branch 字符集白名单、仅访问官方下载端点、建连前 DNS 解析到内网/环回即拒
（`guardedDialContext`/`isForbiddenIP`）。本次回调判定与其口径一致（并补了组播）。

**残余与建议**：
- **DNS 重绑定**：校验时解析到公网、投递时被重绑定到内网——校验期检查拦不住。
  建议后续给回调投递（`dispatchCallback`）也加建连期 IP 检查（仿 market 的
  guardedDialContext），形成双保险；
- 修复前入库的历史消息带私网 callback_url 的，重放（replay）不会重新校验——升级后建议
  清理存量或接受风险；
- 设置机制正式接入 `allow_private_callbacks` 键后可移除环境变量过渡实现。

### 3.3 凭据泄漏

**复核已有的防护**（无需改）：
- scriptjs `host.log` 字段级打码（`maskSecrets`，命中 password/token/secret/key/authorization 的键值 → `***`）；
- 声明式插件试发报告的凭证类请求头打码（Authorization 等 → `***`）；
- 访问日志只记 `r.URL.Path` **不含 query** —— hosted `?token=` 不进访问日志；
- 会话 token / API Key 明文只在签发响应出现一次，落库为 SHA-256 哈希；
- 审计表（audit）字段为 action/target/detail（ID 与短文本级），不落凭据值。

**发现并已修的泄漏**（`internal/plugin/redact.go` 提供 `MaskURLSecrets` / `MaskSecretsInText`，
统一打码 URL 用户信息与敏感 query 参数值）：

| 泄漏面 | 原状 | 现状 |
|--------|------|------|
| 声明式插件网络错误 `err.Error()`（`*url.Error` 回显完整 webhook URL 含 `access_token`）→ 投递错误链/审计 detail | 明文 | 已打码（`internal/plugin/declarative.go`） |
| 声明式试发报告 Request 摘要的 URL | 明文 | 已打码（`formatTestRequest`） |
| scriptjs `host.http` 失败抛出的 URL + 错误文本 → SendResult.Error | 明文 | 已打码（`internal/plugin/scriptjs/host.go`） |
| scriptjs 试发报告的请求 URL 与错误行 | 明文 | 已打码（`recorder.recordHTTP`） |
| 回调投递日志里的 `callback_url`（可能带 token） | 明文 | 已打码（`internal/engine/callback.go`） |

**建议（未改）**：
- 试发报告的**响应体**摘要（前 2KB）未打码——上游若回显 token 可能入库；建议对响应摘要
  也过 `MaskSecretsInText`；
- 模板渲染错误偶尔回显配置值（低风险）；新增写审计/错误透传的调用方应过 `MaskSecretsInText`。

### 3.4 响应头

**修复前**：SPA/API 响应无任何安全头。

**已修**（`internal/api/middleware.go` 的 `securityHeadersMiddleware`，挂在 handler 链最外层，
错误响应同样带头）：
- `X-Content-Type-Options: nosniff` —— 禁 MIME 嗅探；
- `X-Frame-Options: DENY` —— 防点击劫持；
- `Referrer-Policy: no-referrer` —— Referer 不外泄（兼防 hosted `?token=` 经 Referer 外流）。

豁免：hosted 流式端点 `/sse/`、`/ws/`（保留其自有 CORS 语义，见 `internal/hosted`）。

**建议**：CSP（需配合 web 前端构建 nonce/hash，web/ 不在本次改动范围）；HSTS 在 TLS 终止层配。

### 3.5 鉴权边界

复核结论（均为**已安全**，除注明项）：
- **白名单最小**：`/`、`/admin`、`/assets/`、`/favicon.ico`、`/favicon.svg`、`/healthz`、
  `/v1/auth/login`，外加 hosted `/sse/`、`/ws/` 前缀（渠道级 token 在 hosted 运行时内鉴权）。
  `/metrics`、`/mcp` 均走 Bearer 鉴权 ✓；
- **hosted SSE/WS 渠道 token**：`internal/hosted/server.go` 用 `subtle.ConstantTimeCompare`
  常数时间比较 ✓；未注入 TokenSource 时 fail-closed ✓。注意：**渠道 token 为空 = 该渠道
  不鉴权（auth: none）**，是配置面风险（见第 5 章）；
- **主密钥常数时间比较** ✓（`internal/auth/auth.go` `subtle.ConstantTimeCompare`）；
- **会话 TTL**：7 天（`auth.SessionTTL`），过期即删 ✓；
- **改密后旧会话失效（建议）**：当前改密只作废**当前**会话——Store 契约没有按用户枚举/
  删除会话的接口，其余并存会话要等 7 天自然过期。建议 Store 增加 `DeleteSessionsByUser`
  或用户级会话版本号（改密 bump），在 `handleChangePassword` 全量作废；
- **必须改密（MustChangePassword）**只驱动前端改密流程，服务端不强制 403 拦截（`auth.ErrMustChange`
  已预留）。建议后续在中间件/处理器加强制拦截；
- **旧版开放模式**（无主密钥、无用户、无 API Key 且请求不带 Authorization 时不鉴权）为兼容
  语义保留 —— 部署必须配置凭据主体，否则管理面裸奔（见第 5 章）。

### 3.6 上传/市场

- **.heraldplugin zip 炸弹**：单文件 ≤4MB、条目 ≤200、解压总量 ≤8MB，解压流按限长拷贝
  （防伪报 size 的炸弹），zip-slip（`..`、绝对路径、盘符）与符号链接一律拒绝
  （`internal/plugin/manager.go`）✓。市场重打包沿用同一组上限 ✓；
- **README 渲染 XSS**：`web/src/components/Markdown.tsx` 先把 `&<>` 转义再交给 marked，
  原始 HTML（`<script>`/`onerror` 等）以字面文本呈现，不进 DOM ✓。**残余（建议）**：
  markdown 链接/图片的 URI scheme 未白名单——`[x](javascript:...)` 点击可执行、
  `![x](http://tracker)` 外带访问 IP；建议前端渲染器限制 http/https/mailto；
- **市场源 URL**：仅 github.com/gitee.com + 字符集白名单 + 官方端点 + 建连前内网 IP 拒绝
  + 30s/50MB/2000 条目下载上限 ✓（详见 3.2 一致性复核）。市场插件包走**包签名校验**
  （`internal/plugin/sign.go`，重打包不改文件内容故签名仍有效）：上传路径未签名默认拒绝；
  市场来源的源码重打包天然没有 SIGNATURE，默认放行「缺签名」并在结果/审计标记
  `signed=false`，篡改/增删/不受信公钥仍拒；需要市场来源也强制签名时设
  `market.require_signature=true`（见第 6 章「插件包签名」）。

### 3.7 配置

**建议（未改）**：`config.toml` 的 `auth.master_key` 明文落盘风险：
1. 优先用环境变量 `HERALD_API_KEY` 注入（config 已支持，文件值显式为空时以 env 为准的
   优先级语义见 `internal/config`），或对接部署环境的 secret 管理；
2. 保留明文文件时 `chmod 600 config.toml`，并确保不入版本库（仓库内 `config.toml` 若含
   真实密钥应移除/轮换；`config.example.toml` 保持空值即可）；
3. 主密钥等同超级凭据，纳入轮换周期；轮换后吊销/重建长寿命 API Key。

### 3.8 其他发现

- **CORS 与 SSE query token（取舍）**：hosted SSE 设 `Access-Control-Allow-Origin: *` 并以
  `?token=` 鉴权（EventSource 无法带自定义头）。取舍：任意源凭 token 可订阅；token 可能
  进浏览器历史/代理日志（服务端访问日志已不记 query ✓）。建议：渠道级 origin 白名单、
  token 短期轮换、敏感渠道改走可带 header 的 WS（WS 握手支持 Authorization 头）；
- **TLS**：应用不做 TLS 终止（明文 HTTP）。生产必须在反代终止 TLS（见第 5 章）；
- **多实例**：会话/API Key 落 SQL store 可多实例共享 ✓；**登录限流是进程内内存**（多实例
  各自计数）——网关层按 IP 限速或后续做共享限流；memstore/内存队列为单实例约束（已知，
  可靠性靠 DB outbox）；
- **回调签名**：`callback_secret` 非空时回调带 `X-Herald-Signature`（HMAC-SHA256）——
  建议生产启用，供接收方验签；
- **请求体上限**：1MB（`http.MaxBytesReader`）✓；
- **登录/审计**：登录成功/失败均入审计 ✓（被限流的尝试不入审计，防审计表被刷爆）。

---

## 4. 威胁模型

**资产**：渠道凭据（webhook access_token、SMTP 口令、API Key、会话 token、master_key）、
消息内容与投递记录、审计/系统日志、宿主内网可达性、插件代码。

**攻击者与入口**：

| 攻击者 | 入口 | 缓解（现状） |
|--------|------|--------------|
| 未认证网络攻击者 | 登录爆破 | 令牌桶限速 10/分钟（本次新增）+ 口令哈希 bcrypt |
| 未认证/低权 API 调用方 | `callback_url` SSRF 内网跳板 | 私网/环回拒绝（本次新增）+ 默认关放行开关 |
| 恶意仓库内容 | 市场源 URL / README | 域名白名单 + 建连 IP 检查 + README HTML 转义 |
| 恶意插件作者（供应链） | .heraldplugin / 插件脚本 | zip 上限与穿越防护；**包签名 ed25519**（安装期验签+清单核对+信任表；上传未签名默认拒绝，市场来源缺签名默认放行并标记）；scriptjs 沙箱（caps/AllowedHosts/超时/步数） |
| 持渠道 token 的订阅方 | SSE/WS 越权订阅他渠道 | 渠道级 token 隔离 + 常数时间比较；空 token 渠道需配置面保证 |
| 能读日志/报告的内部人员 | 凭据二次泄漏 | 打码（本次补全）+ 日志不记 query |

**信任边界**：客户端 ↔ HTTP API（Bearer / 渠道 token）；服务端 ↔ 渠道上游（出站
HTTP/SMTP/MQTT，含 callback_url）；插件沙箱 ↔ 宿主（host.* 注入面）；运维 ↔ 配置文件/
环境变量。

**不在范围**：进程被攻破后的宿主横向移动、数据库层访问控制、物理安全、拒绝服务
（网关层限速/容量另论）。

---

## 5. 部署硬化清单

1. **凭据主体必配**：设置主密钥（env `HERALD_API_KEY` 或 config）或创建用户；否则为
   旧版开放模式（管理面无鉴权）；
2. **改掉种子口令** admin/123456（首次登录强制改密流程走完），口令 ≥12 位；
3. **master_key 不落明文**：env/secret 注入；保留 config.toml 时 `chmod 600` 且不入库；
4. **TLS 终止**：nginx/caddy 反代终止 TLS（HSTS、HTTP→HTTPS 跳转），应用端口不对公网直曝；
5. **网关限速**：按 IP 对 `/v1/auth/login` 与 `/v1/*` 限速（弥补进程内限流多实例缺口）；
6. **allow_private_callbacks 默认关闭**；确需内网回调仅在受信环境显式开启；
7. **hosted 渠道必须配置 token**（空 token = 该渠道免鉴权）；优先 WS + Authorization 头；
8. **启用 callback_secret**（回调 HMAC 签名），接收方验签；
9. **插件来源治理**：只装可信仓库/自建插件；部署目录放 `keys/official.pub` 启用包签名校验，
   第三方公钥入 `keys/trusted/`；私钥（`keys/*.key`）另行保管、绝不入库；
10. **密钥轮换**：API Key/主密钥/渠道 token 纳入轮换周期；吊销泄露 key；
11. **监控与日志**：`/metrics` 仅内网暴露（走 Bearer）；审计与系统日志纳入留存/轮换
    （retention 任务）；关注 `auth.login_failed` 与 429 频次；
12. **多实例**：共用 SQL store（会话/API Key 共享）；注意登录限流按实例独立计数。

---

## 6. 残余风险与后续建议

| 风险 | 级别 | 建议 |
|------|------|------|
| callback DNS 重绑定（校验期公网、投递期内网） | 中 | 回调投递加建连期 IP 检查（仿 market guardedDialContext） |
| 改密后其他并存会话不失效（≤7 天） | 中 | Store 增加 `DeleteSessionsByUser` / 会话版本号 |
| 插件包签名（供应链） | **已实现** | .heraldplugin 内 `SIGNATURE`（ed25519 + 全文件 sha256 清单），安装期验签/逐项核哈希/公钥命中信任表（`keys/official.pub` + `keys/trusted/*.pub`），上传路径未签名默认拒绝、市场来源缺签名默认放行并标记（`HERALD_ALLOW_UNSIGNED_PLUGINS` 全局逃生阀，`market.require_signature` 收紧市场来源）；残余：私钥保管与信任表变更需重启（见 plugin-development.md §7） |
| markdown 链接 `javascript:` scheme（README） | 低 | 前端渲染器 URI scheme 白名单 |
| 试发报告响应体摘要未打码 | 低 | 对响应摘要过 `MaskSecretsInText` |
| MustChangePassword 无服务端强制拦截 | 低 | 复用 `auth.ErrMustChange` 在鉴权层 403 |
| 口令最小长度 6 位 | 低 | 提升到 ≥12 并加复杂度/泄露口令库校验 |
| 进程内限流多实例缺口 | 低 | 网关限速或共享限流后端 |
| `allow_private_callbacks` 环境变量过渡实现 | 低 | 设置机制接入后收敛为全局设置键 |

---

*本报告由安全审计任务生成；修复的最小测试见 `internal/auth/ratelimit_test.go`、
`internal/api/security_test.go`、`internal/plugin/redact_test.go`。*
