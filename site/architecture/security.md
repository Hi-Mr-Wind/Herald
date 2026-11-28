---
title: 安全模型
description: "信任边界、鉴权与会话、凭证保护的现状与缺口、SSRF 防护、两层沙箱、MCP 的写操作纪律、审计覆盖与部署硬化清单。"
---

# 安全模型

> 一句话：Herald 的信任边界画在"HTTP 接入层"和"插件沙箱"上——进来的每个请求要过 Bearer，插件里的每行代码只能碰权限表给的宿主函数。**边界之外的东西（同网段、数据库、磁盘）默认是可信的**，这是部署假设，不是疏忽。

## 信任边界

```mermaid
flowchart TD
    C["调用方 / 控制台 / AI 助手"] -->|"Bearer：会话 token / API Key / 主密钥"| API["接入层"]
    API --> ENG["引擎（可信）"]
    ENG --> SBX["插件沙箱<br/>能力白名单 + 资源上限"]
    SBX -->|"出站 HTTP / SMTP / MQTT"| UP["渠道上游"]
    ENG -->|"callback_url"| CB["回调接收方"]
    OP["运维：配置文件 / 环境变量 / keys"] --> API
    DB[("数据库 / Redis / 磁盘")] --- ENG
```

| 边界 | 保护手段 | 假设 |
|---|---|---|
| 客户端 → HTTP API | Bearer 鉴权、白名单最小、请求体 1MB 上限、安全响应头 | 传输层 TLS 由反代终止（应用本身不做 TLS） |
| 服务端 → 渠道上游 | 插件出站白名单（仅脚本插件）、回调 SSRF 校验、试发报告打码 | 出站网络可按域名/网段管控 |
| 插件 → 宿主 | 能力白名单注入、超时/深度/输入上限、每投递新 VM | 装进来的插件代码"半可信"（见残余风险） |
| 运维 → 配置 | 主密钥/签名私钥不入库、`keys/` 目录权限 | 部署机本身不被攻破 |

**不在防护范围内**：进程被攻破后的横向移动、数据库层的访问控制、宿主的物理与网络安全、拒绝服务（靠网关限速与容量规划）。

## 鉴权与会话

所有 `/v1/*` 与 `/mcp`、`/metrics` 都走同一套 `Authorization: Bearer <token>`，token 可以是三种东西之一：

| 凭据类型 | 怎么获得 | 存储形态 | 用途 |
|---|---|---|---|
| 会话 token | `POST /v1/auth/login` | `sessions.token_hash`（SHA-256），有效期 7 天 | 控制台登录 |
| API Key | `POST /v1/admin/api-keys` | `api_keys.key_hash`（SHA-256）+ `key_prefix` 供界面识别 | 程序化接入；可吊销 |
| 主密钥 | 配置项 `auth.master_key` / 环境变量 `HERALD_API_KEY` | 不落库；比较用常数时间 | 引导与应急（等同超级凭据） |

::: warning 三种凭据权限相同，没有作用域
当前实现里 API Key **不分作用域、不分角色**——一把 key 能做所有事（读消息、改路由、装插件、重放）。"隔离"只体现在两处：消息幂等域按 `app_id` 隔离（`(app_id, idempotency_key)` 唯一），hosted 订阅按**渠道级 token** 隔离。给不同团队发 key 时，请当作"发了一把管理员钥匙"来管理。
:::

其余要点：

- **白名单最小**：`/healthz`、`/v1/auth/login`、SPA 静态资源、`/sse/` 与 `/ws/`（渠道级 token 在 hosted 运行时内校验）、`GET /v1/assets/{id}`（前端 `<img>` 直连）。`/metrics` 与 `/mcp` **不在**白名单里；
- **首登强制改密**：空库自动创建 `admin / 123456` 并置 `must_change_password`。注意这个标记目前只驱动**前端流程**，服务端不会对未改密用户返 403（`auth.ErrMustChange` 已预留）；
- **改密只作废当前会话**：`Store` 没有"按用户枚举/删除会话"的接口，其余并存会话要等 7 天自然过期。轮换口令后请手动吊销旧会话（或接受这个窗口）；
- **登录爆破防护**：进程内令牌桶，键 = `客户端 IP + 用户名`（用户名大小写/空白不敏感），容量 10、回填 10/分钟，超限 `429` + `Retry-After: 60`；限流**先于**凭据校验（失败的猜测同样耗额度），桶表有界（4096 + 空闲 10 分钟回收 + 随机逐出）；
- **不信任 `X-Forwarded-For`**：反代部署需在网络层保证来源 IP 真实，否则限流键可被伪造绕过；
- **旧版开放模式**：若既没配主密钥、又没有任何用户与 API Key，且请求不带 `Authorization`，则**不鉴权**。这是为兼容保留的语义——生产部署必须配凭据主体。

## 凭证保护：现状比宣传保守

渠道配置里的凭证字段用 `config.schema.json` 的 `x-secret: true` 标记。这个标记的**真实作用域**是：

| 生效的地方 | 具体表现 |
|---|---|
| 控制台表单 | 按密码框渲染（`x-secret` 只被前端读取） |
| 插件试发报告 | 凭证类请求头打码为 `***`（`Authorization` 及名字含 `token` / `secret` / `key` 的头） |
| 插件日志 | `host.log` 按字段名打码（含 `password` / `token` / `secret` / `key` / `authorization`） |
| 错误文本 | `MaskURLSecrets` / `MaskSecretsInText` 打码 URL 用户信息与敏感 query（`?access_token=…`） |
| 数据保留冷备 | 名字含 `secret` / `token` / `password` / `key` 的配置值替换为 `***` |
| 全局设置读接口 | `llm_api_key` 按 `maskSecret` 显示（保留末 4 位） |

::: danger `x-secret` 不加密，也不影响 API 返回值
`x-secret` **不是加密标记**。渠道配置落在 `channels.config` 是明文 TEXT，`GET /v1/admin/channels` 与 `GET /v1/admin/channels/{id}` 的 `channelDTO` **原样返回 `config`**——没有掩码、没有脱敏。也就是说：任何能读这两个接口的客户端都能拿到渠道凭证。

因此把它当天花板而不是保险箱：控制台不是凭证保险库，**渠道列表接口不应暴露给前端之外的客户端，更不应暴露给低权限调用方**。这条是已知的加固方向（服务端脱敏或字段级加密），在落地之前请用网络隔离与最小权限兜住。
:::

其他已经做得比较干净的地方：

- 会话 token 与 API Key 的明文**只在签发响应里出现一次**，落库即 SHA-256；
- 访问日志只记 `r.URL.Path`，**不含 query**——hosted 的 `?token=` 不会进访问日志；
- 回调的 `callback_url` 在写日志前先打码（它可能自带 token）；
- 审计表只存 `action` / `target_id` / 短文本 `detail`，不落凭据值；
- 响应头带 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`（SSE/WS 端点豁免，保留其自有 CORS 语义）；
- 请求体上限 1MB（`http.MaxBytesReader`）。

**回调签名**：设置全局键 `callback_secret` 后，回调请求带 `X-Herald-Signature: sha256=<hex(hmac_sha256(secret, body))>`。验签必须用**原始 body**（不要先反序列化再重排）。默认不签名——生产建议开。

## SSRF 防护

三处出站，三种现状，别混为一谈：

| 出站方向 | 现状 | 缺口 |
|---|---|---|
| `callback_url`（调用方提供的地址） | 入队前校验：仅 http/https、拒 URL 内嵌用户信息、拒私网/环回/链路本地/未指定/组播地址、拒 `localhost` / `*.local` / `*.internal` 等主机名、非字面 IP 再做一次 DNS 解析兜底（解析到内网即拒） | 校验期通过、投递时被 **DNS 重绑定**到内网拦不住；投递用 `http.DefaultClient`，**重定向不复验** |
| 插件出站（`script-js` 的 `host.http`） | `hosts` 白名单（精确域名或 `*.example.com`），**重定向链逐跳复验** | 白名单空 = 不限域名；**没有内网段判定** |
| 插件出站（`declarative` 执行器） | 无白名单、无内网判定（直接用 `http.DefaultClient`） | 完全依赖部署侧网络策略 |
| 插件市场下载 | 只收 `github.com` / `gitee.com`，`owner/repo/branch` 字符集白名单，建连前把解析到的内网/环回地址拒掉（`guardedDialContext`） | 只对默认端点生效（测试注入端点不拦） |

放行内网回调的开关：全局设置键 `allow_private_callbacks`（设置机制接入前用环境变量 `HERALD_ALLOW_PRIVATE_CALLBACKS=true/1/yes` 过渡）。**默认关闭**，只在受信环境开。

::: warning 判断口径
"内网段防护"目前只在回调地址与市场下载两处实现。插件出站的内网段拦截属于**部署级策略**（egress 防火墙 / 出口代理 / 专用网络），写插件文档时不要把 `hosts` 白名单说成 SSRF 防护——它只防"打错域名"，不防"打内网 IP"。
:::

## 两层沙箱

平台有两个都跑 JS 的地方，边界完全不同：

| | 插件脚本（`script-js`） | 工作流 `script` 节点 |
|---|---|---|
| 执行载体 | goja VM，每次 `send()` 新建 | goja VM，每次节点执行新建 |
| 宿主能力 | 按 `permissions` 注入 `http` / `crypto` / `render` / `smtp` / `mqtt` | **零注入**：只有 `payload` / `variables` / `nodes` / `item` / `index` 等只读绑定 |
| 数据隔离 | 入参是 `msg` + `config` 的 JSON | 绑定是 env 的 JSON 拷贝，**深冻结**成只读全局；改写抛 `TypeError` |
| 逃逸面 | `host.http` 是唯一网络出口；`hosts` 白名单复验重定向 | `eval` / `Function` 已移除；没有网络、没有文件、没有环境变量读取 |
| 资源上限 | `timeout_ms` + `max_depth` + `max_input_bytes`（`max_steps` 只记录） | `timeout_ms`，缺省 2000ms、上限 30000ms；`vm.Interrupt` 强制中断 |
| 失控后果 | 一次投递失败（超时算可重试） | 该节点失败，走 `error` 边或整个运行失败 |

两者的共同点是"超时一定生效"：`vm.Interrupt` 不依赖脚本配合，`try/catch` 抓不住。共同的缺口是 `max_steps` 缺失——goja 没有指令计数钩子，CPU 密集的脚本只能等超时。**沙箱是能力白名单级隔离，不是硬隔离**：装一个恶意插件等于让它在你的进程里跑，能拿到的上限是你的内存与 CPU 预算。

## MCP 与 AI 操作面

MCP 端点挂在主服务的 `/mcp`（Streamable HTTP，无状态 + JSON 响应，每个请求按调用方的 Bearer 建独立会话）。它的安全设计只有四条，但每条都重要：

1. **鉴权与 REST 同链**：MCP 工具执行时把 REST 调用**回落到本服务自己的 handler 链**，并继承调用方的 Bearer 身份——审计里的 `actor`、访问日志、权限判定与人工操作完全一致，没有"AI 特权通道"；
2. **工具白名单**：工具表是代码里写死的注册表（二十多个），不是在 schema 里反射出来的；没有"通用 SQL / 通用 HTTP"这类后门工具；
3. **写操作三步走**：`validate → dry_run → apply`。`notify_send` 的 `dry_run` **缺省为 `true`**（只预览不发），要显式传 `false` 才真发；`route_apply` / `channel_apply` / `plugin_install` 都是"先校验、再落库"。唯一的例外是 `message_replay`——它没有 dry_run，调用即真实重发。
4. **MCP 层不做额外脱敏**：工具返回的就是 REST 的响应，`channel_get` / `channel_apply` 因此会带出渠道 `config`（与 `GET /v1/admin/channels/{id}` 同一份 DTO，见上文）。唯一天然脱敏的是试发报告（`channel_test`），凭证类请求头已打码。给 AI 助手开 MCP 之前先想清楚：它看到的是完整渠道配置。

工具面按危险度分三组：

| 组 | 代表工具 | 危险度 |
|---|---|---|
| 读 | `route_list/get`、`channel_list/get`、`message_list/get`、`run_list/get`、`plugin_list`、`metrics_summary`、`log_query`、`audit_list` | 低（但 `channel_get` 会带出渠道配置，见上文） |
| 写 | `notify_send`、`route_apply`、`channel_apply`、`plugin_install`、`message_replay` | 高：前四个带 `dry_run`，`message_replay` 直接重发，全部落审计 |
| 辅助 | `channel_test`（真实发一条）、`plugin_dev_guide`、`plugin_scaffold`（纯文本，零网络）；`plugin_upload` 是占位（返回"请走管理台上传"的指引错误） | 中：试发会产生真实外呼 |

**开关**：全局设置 `mcp_enabled`（缺省 `true`）。设为 `false` 后 `/mcp` 与 `/mcp/*` 一律 `503`，**下次请求即生效**（不缓存，无重启）。不需要 AI 操作面的部署建议直接关掉。

**LLM 侧**：自然语言生成工作流的 `llm_base_url` / `llm_model` / `llm_api_key` 存在 `settings` 表，其中 `llm_api_key` 是**明文 TEXT**（只是在 HTTP 响应里打码）。它和渠道凭证同级敏感，备份与库访问要按同一标准管。

## 审计留痕

审计写 `audit_events`（`at` / `actor` / `action` / `target_type` / `target_id` / `detail`），`GET /v1/admin/audit` 分页读。`actor` 从鉴权上下文取，所以三种凭据都能追到人（或追到那把 key）。

| 已覆盖 | 未覆盖 |
|---|---|
| `channel.create/update/delete`、`route.create/update/delete` | `plugin.enable/disable`（启停不写审计） |
| `plugin.install`、`plugin.uninstall`、`market.*` | `PUT /v1/admin/settings`（阈值/开关变更） |
| `notify.send`、`message.replay` | 渠道试发、`dry-run`、工作流生成/校验 |
| `auth.login`、`auth.login_failed`、`auth.change_password(_failed)`、`auth.logout` | 被登录限流拒绝的尝试（**故意不记**，防审计表被刷爆） |
| `api_key.create/revoke`、`asset.upload/delete` | —— |

"未覆盖"那几行不是设计意图，是待补的实现缺口：改阈值、关 MCP、启停插件都属于"能让平台改变行为"的操作，理应留痕。需要严格留痕的环境，先按上表自己在外围补日志。

## 部署硬化清单

- [ ] **配凭据主体**：设置主密钥（env `HERALD_API_KEY`）或创建用户；否则是开放模式。
- [ ] **改掉 `admin/123456`**：走完首登改密，口令 ≥ 12 位。
- [ ] **主密钥不落明文**：用 env / secret 注入；保留 `config.toml` 时 `chmod 600` 且不入库。
- [ ] **TLS 在反代终止**：应用端口不直曝公网；开 HSTS 与 HTTP→HTTPS 跳转。
- [ ] **网关限速**：对 `/v1/auth/login` 与 `/v1/*` 按 IP 限速（补进程内限流的缺口）。
- [ ] **`allow_private_callbacks` 保持关闭**；确需内网回调仅在受信环境显式开。
- [ ] **hosted 渠道必须配 token**：空 token 等于该渠道免鉴权；优先 WS + `Authorization` 头（SSE 只能 `?token=`）。
- [ ] **启用 `callback_secret`**，接收方验签用原始 body。
- [ ] **插件来源治理**：放 `keys/official.pub` 打开签名强制；第三方公钥进 `keys/trusted/`；私钥绝不入库。
- [ ] **`/metrics` 只内网暴露**（它走 Bearer，但别当公网接口）。
- [ ] **渠道列表接口不对外**：`GET /v1/admin/channels` 会原样返回凭证。
- [ ] **密钥轮换**：API Key / 主密钥 / 渠道 token / `callback_secret` 纳入周期；泄露即吊销。
- [ ] **多实例**：共享库让会话与 key 一致，但登录限流与去重窗口按实例独立——要严格效果请在网关补限速。

## 残余风险

| 风险 | 级别 | 说明 | 方向 |
|---|---|---|---|
| 渠道配置明文返回 | 中 | `channels` 表明文 + 渠道接口原样回显 | 服务端字段级脱敏或加密；接口访问收紧 |
| 内网可信假设 | 中 | 同网段被视为可信；DB/Redis 默认明文连接（TLS 需自己在 DSN 与部署侧配），Redis 只有可选密码；`/metrics` 靠网络隔离 | 网络分段、mTLS、Redis 密码 + ACL |
| 回调 DNS 重绑定 / 重定向不复验 | 中 | 校验期与投递期的解析结果可能不同 | 投递侧加建连期 IP 检查（仿市场的 `guardedDialContext`） |
| 插件出站无内网段拦截 | 中 | `hosts` 只限域名，`declarative` 连白名单都没有 | egress 策略；补齐执行器校验 |
| 插件是进程内代码 | 中 | 能力白名单级隔离，恶意脚本可耗 CPU/内存 | 只装可信来源；不可信插件走 L3 进程外 |
| 改密不作废其它会话 | 中 | 最长 7 天窗口 | 会话版本号或按用户批量删除 |
| `must_change_password` 无服务端强制 | 低 | 只驱动前端流程 | 鉴权层对未改密用户 403 |
| 审计覆盖不全 | 低 | 设置变更与插件启停不留痕 | 补齐 `s.audit` 调用 |
| 口令策略偏弱 | 低 | 最小长度 6 位、无复杂度/泄露库校验 | 提升到 ≥ 12 |
| 进程内限流多实例缺口 | 低 | 每实例独立计数 | 网关限速或共享限流 |
| README 的 markdown 链接 scheme 未白名单 | 低 | `javascript:` 链接可点 | 前端渲染器限定 http/https/mailto |
| 试发报告响应体未脱敏 | 低 | 上游回显 token 会入库 | 响应摘要过 `MaskSecretsInText` |

## 下一步

- 插件权限与签名的落地细节：[插件体系与边界](/architecture/plugins)
- 回调事件与尝试轨迹字段：[可靠投递模型](/architecture/delivery)
- 部署形态与保留策略：[存储与部署形态](/architecture/storage)
- MCP 工具清单与调用方式：[MCP Server](/ai/mcp)
