---
title: 插件体系与边界
description: "内核与插件各管什么：ADR-0001 的职责切分、三种 runtime 的内部实现、生命周期、权限与沙箱、签名信任链与市场流程。"
---

# 插件体系与边界

> 一句话：内核负责"一定发出去"，插件负责"这一次怎么发"。这条线画错，平台的可靠性承诺就会被社区代码改坏；这条线画对了，加一种通知方式不需要改内核、不需要重启。

## 内核管什么，插件管什么

| 关注点 | 归属 | 具体内容 |
|---|---|---|
| 谁该收到、什么时候收到 | 内核 | 路由、策略选择（fanout/failover/加权/灰度/定数/条件）、去重窗口、免打扰、定时 |
| 发几次、隔多久 | 内核 | 认领、租约、`max_attempts`、指数退避、死信、重放 |
| 并发与降级 | 内核 | worker 池、per-channel 令牌桶限流、熔断状态机 |
| 落账与可观测 | 内核 | `outbox` / `delivery_attempts`、指标、审计、回调 |
| 构造请求、签名、解析响应 | 插件 | 协议适配：URL、头、体、加签、把对端结果翻译成 `ok` / `retryable` |
| 声明能力边界 | 插件 | `capabilities`（能渲染到什么程度）、`permissions`（能碰什么）、`limits`（自身资源上限） |

插件**唯一**的决策权是返回值的 `retryable`——"这次失败值不值得再试一次"。试几次、隔多久由引擎定（[ADR-0001](/architecture/overview)）。这是刻意的：社区贡献者写几十行协议适配碰不到可靠性语义，平台不会因为某个插件写了 `while(true) retry` 就雪崩。

**内核零内置渠道**（ADR-0004）：钉钉、飞书、企业微信、邮件、短信、QQ、Webhook、MQTT 发布、SSE、WS 这十个"官方渠道"全是插件，与社区插件同包格式、同安装流程、同权限模型。内核里没有任何真实渠道实现——只有一个 dry_run 用的假 Provider（恒成功、不产生真实投递）。判据是 dogfooding：**若某个官方插件需要内核特权，那是接口设计有缺陷，先修接口。**

## 三种 runtime 的内部实现

`plugin.yaml` 的 `runtime` 字段决定谁来执行。三种实现共用一个 `core.Provider` 接口，worker 只认 `provider_id`，不知道背后是什么。

| `Provider` 方法 | 谁调用 | 作用 |
|---|---|---|
| `ID()` / `Version()` | 认领时、审计时 | 写进 `outbox.plugin_version`，并作为日志与审计的主体 |
| `Mode()` | 展开投递时 | `outbound` 走完整可靠语义；`hosted` 只投在线会话 |
| `Capabilities()` | 插件列表展示、渲染层 | 声明 `text` / `markdown` / `card` / `attachment`（另有预留项） |
| `Validate(config)` | 渠道创建/更新时 | 用 `config.schema.json` 校验，不合法就不许保存 |
| `Send(ctx, msg, config)` | worker 每次尝试 | 唯一的外呼入口；`ctx` 到期必须尽快返回 |

```mermaid
flowchart TD
    W["worker 认领 outbox 行"] --> G["Registry.Get(provider_id)"]
    G --> D["declarative<br/>HTTP 执行器"]
    G --> J["script-js<br/>goja VM + 宿主函数"]
    G --> H["hosted<br/>内核会话广播"]
    D --> NET["出站 HTTP"]
    J --> NET
    J --> AUX["SMTP / MQTT"]
    H --> SESS["在线会话 SSE / WS"]
```

### declarative：一份 YAML，零代码

内核有一个通用 HTTP 执行器，按 `declarative.yaml` 走固定五步：

1. **渲染请求**：`url` / `headers` / `body_template` 用 Go 模板渲染，数据是 `msg` 与 `config`；
2. **发一次请求**：单一 HTTP 调用（`http.DefaultClient`），跟随默认重定向策略——**每跳不复验域名**；
3. **判定成功**：`response.success_when`（expr 布尔表达式），环境是 `status` / `text` / `json`（非 JSON 响应时 `json` 为 `nil`，字面量写 `nil` 而不是 `null`）；
4. **判定可重试**：`response.retryable_when`，缺省视为不可重试；
5. **取对端 ID**：`response.external_id` 模板渲染，写进 `outbox.external_id` 供对账与回调。

超时取三者更早者：引擎给的 `attempt_timeout`、插件 `limits.timeout_ms`、渠道配置的 `timeout_ms`（后者只能缩短，不能延长）。

### script-js：goja 沙箱 + 宿主函数注入

脚本只暴露一个同步函数 `send(msg, cfg, host)`。运行时要点：

- **每次 `send()` 新建一个 goja VM**，不跨投递共享状态，也不用"复用 VM + 重置全局"这种易错做法；
- 入口脚本编译一次后**按内容哈希缓存**编译产物，同一份源码不会重复编译；
- **宿主函数按 `permissions` 注入**：未声明的能力在脚本里是 `undefined`（拿到就崩，不是"调用时被拒"）；
- **超时靠 `vm.Interrupt`**：`time.AfterFunc` 到点强制中断，脚本的 `try/catch` 抓不住；中断统一返回 `ok=false, retryable=true`（超时值不值得再试，通常是值得的）；
- **调用深度**用 `SetMaxCallStackSize`，**输入字节数**在序列化后校验，**`max_steps` 只记录不强制**（goja 没有步数钩子，靠超时兜底）。

### hosted：内核持有连接，插件只管内容

平台自己是服务端：客户端连 `/sse/{channel_id}` 或 `/ws/{channel_id}`。分工与 declarative 之于 HTTP 完全同构：

| 由内核做 | 由插件声明 |
|---|---|
| 会话注册表（`channel_id → 会话集合`，内存态） | `transport: sse \| ws` |
| 连接端点、心跳、慢消费者断开、每会话缓冲上限 | `envelope` 信封模板 |
| 渠道级 token 鉴权（常数时间比较） | `require_online` 语义 |
| 广播与计数（`external_id = online=N`） | —— |

`require_online: true` 时在线会话为 0 → 投递失败且不可重试（进死信可见）；缺省时 0 个在线也算成功（"该做的都做了"）。**hosted 没有离线重试**，重要通知的正确姿势是 `hosted + outbound` 兜底，详见[官方渠道](/plugins/official)。

## 生命周期

```mermaid
flowchart LR
    I["安装 .heraldplugin"] --> V["验签 + 清单校验 + 编译"]
    V --> RG["注册进 Registry"]
    RG --> EN["启用"]
    EN --> DIS["禁用（.disabled 标记）"]
    DIS --> EN
    EN --> UP["升级（版本须严格更高）"]
    UP --> EN
    EN --> UN["卸载（被渠道引用则 409）"]
```

- **安装**：`POST /v1/admin/plugins`，body 就是 zip 字节。解压限额：单文件 ≤ 4MB、条目 ≤ 200、解压总量 ≤ 8MB；zip-slip（`..`、绝对路径、盘符）与符号链接一律拒绝；id 必须匹配 `^[a-z][a-z0-9-]{1,63}$` 且**目录名等于 id**（启动扫描时不一致直接拒绝）；
- **升级**：同 id 重新安装，版本必须**严格更高**（同版本算重复安装，降级拒绝）；加载成功才原子换目录，编译/校验失败不碰现有安装；被禁用的插件升级后仍禁用；
- **启用 / 禁用**：`POST /v1/admin/plugins/{id}/enable|disable`，热生效；禁用态用目录内 `.disabled` 标记持久化，重启保持；
- **卸载**：`DELETE /v1/admin/plugins/{id}`，仍被渠道引用时 409 —— 先删渠道或迁移引用；
- **开发目录是冷加载**：把目录丢进 `plugins/` 只在进程启动时扫描。要热生效请走安装接口。

## 投递任务绑定了什么快照

"在途消息可复现"不是一句口号，它由四份写死在库里的数据保证：

| 落在哪 | 内容 | 什么时候写 |
|---|---|---|
| `outbox.plugin_version` | 插件 `id@version` 的版本号 | 展开投递行时 |
| `outbox.config_snapshot` | 渠道配置的完整 JSON 副本 | 展开投递行时 |
| `messages.policy` | 策略快照（`core.Strategy`） | 入队时 |
| `runs.spec` | 工作流 DSL 快照 | 入队时 |

所以升级插件**不影响在途投递**：老行仍带着老版本号与老配置跑完。注意工作流路由的 `config_snapshot` 是在 `send` 节点执行那一刻取的，不是入队时（见[可靠投递模型](/architecture/delivery)里的 warning）。

## 权限与沙箱

脚本能碰什么由 `plugin.yaml` 的 `permissions` 决定，宿主按白名单注入：

| 权限声明 | 注入的宿主能力 | 备注 |
|---|---|---|
| `http: true` | `host.http.get/post/put/del/request` | 脚本碰网络的**唯一**出口；超时、脱敏、审计都在宿主侧；重定向链逐跳复验 `hosts` 白名单 |
| `crypto: [...]` | `host.crypto.hmac_sha256` / `hmac_sha256_base64` / `sha256` / `base64_encode` / `base64_decode` | 只取"列表非空"语义，注入整组；脚本不自带密码学 |
| `render: true` | `host.render(tpl, data)` | 复用内核模板引擎（`json` / `default` / `lower` / `upper` / `trim`） |
| `smtp: true` | `host.smtp.send(...)` | 标准库 SMTP + PLAIN / STARTTLS / TLS；口令不落日志 |
| `mqtt: true` | `host.mqtt.publish(...)` | 长连接由宿主池化复用（keepalive / 重连都在宿主） |
| `hosts: [...]` | 出站域名白名单 | 精确域名或 `*.example.com`；**空 = 不限域名** |

无论权限如何，`host.url_encode`、`host.json.encode/decode`、`host.log`、`host.time.now()` 始终注入；`host.log` 会按字段名打码（含 `password` / `token` / `secret` / `key` / `authorization`）。

::: warning 别把 `x-secret` 当加密
`config.schema.json` 里的 `"x-secret": true` 只是**表单标记**：控制台据此按密码框渲染，试发报告与插件日志会按字段名打码。渠道配置本身在库里是明文，管理面渠道接口也会原样返回 `config`。所以插件作者能做的是**别把这些值写进日志、别回显到 `external_id` 或错误文本**；加密与访问控制属于部署侧责任（见[安全模型](/architecture/security)）。
:::

资源上限（`limits`）的**真实生效情况**：

| 键 | 状态 |
|---|---|
| `timeout_ms` | 生效（`time.AfterFunc` + `vm.Interrupt`）；实际值是它、渠道配置 `timeout_ms`、引擎 `attempt_timeout` 三者中**更早**的那个 |
| `max_depth` | 生效（`SetMaxCallStackSize`） |
| `max_input_bytes` | 生效（`msg` + `config` 序列化后校验，超限属适配错误、不可重试） |
| `max_steps` | **只记录，不强制**（goja 无步数钩子，靠超时兜底） |

::: warning `hosts` 白名单只对脚本插件生效
`declarative` 执行器目前直接使用 `http.DefaultClient`，**不读** `permissions.hosts`；`script-js` 的 `host.http` 才校验白名单并在重定向链上复验。内网段防护在当前实现里只有回调地址（`callback_url`）做了，插件出站属于**部署级策略**（网络隔离/出口代理）。见[安全模型](/architecture/security)。
:::

## 签名与信任链

生产部署放一个 `keys/official.pub`，安装闸门就变成"验签通过才落盘"：

1. 包内 `SIGNATURE`（JSON）：`algorithm: ed25519`，`files` 是除 `SIGNATURE` 外**每个文件**的内容 sha256，`signature` 覆盖 `files` 清单的规范 JSON（键按字节序、无空格、无结尾换行）；
2. 逐项核对包内文件的流式 sha256 —— 改一个字节、加一个文件、删一个文件都会被拒；
3. `public_key` 虽自声明，但必须命中信任表：`keys/official.pub`（官方）+ `keys/trusted/*.pub`（运维逐把放）；信任锚在磁盘，不在包里。

签名只覆盖文件内容、不覆盖 zip 元数据，所以市场重打包（换压缩方式、改条目顺序）不破坏签名。

| 开关 | 行为 |
|---|---|
| `keys/official.pub` 不存在 | 不启用校验（开发/测试形态） |
| 存在 | 上传安装：未签名包**默认拒绝**；市场来源（源码重打包无 SIGNATURE）：缺签名默认放行并标记 `signed=false`，可用 `market.require_signature=true` 收紧 |
| `HERALD_ALLOW_UNSIGNED_PLUGINS=true` | 逃生阀：放行未签名包，已签名的仍照常校验 |
| `WithSignPolicy(nil)` | 整体关闭（生产不要用） |

失败原因可用哨兵错误区分：`ErrUnsigned` / `ErrBadSignatureFile` / `ErrBadSignature` / `ErrHashMismatch` / `ErrUntrustedKey`。签名私钥绝不入库（仓库 `.gitignore` 已排除 `keys/*.key`）。打包工具是 `cmd/plugesign`。

## 插件市场流程

市场不是另一个安装通道，它是"从 Git 仓库取目录 → 重打包成根布局 `.heraldplugin` → 交给同一个 `Manager.Install`"。所以签名、解压限额、版本规则全部复用。

| 步骤 | 端点 | 实际行为 |
|---|---|---|
| 登记源 | `POST /v1/admin/market/sources` | 解析 `https://github.com/{owner}/{repo}[/tree/{branch}]`（也支持 gitee），只收这两个域名；`owner/repo/branch` 走字符集白名单；host/owner/repo 落 `plugin_sources` 表 |
| 列源 | `GET /v1/admin/market/sources` | 只回源信息，不带插件清单（避免列表页触发网络） |
| 识别 | `POST /v1/admin/market/resolve` | 下载仓库归档（30s 超时、50MB 上限），扫出**所有含 `plugin.yaml` 的目录**当一个插件；归档不可用时退化为探测根目录 `plugin.yaml`。失败不报错而是回 `last_error`（前端内联展示） |
| 刷新 | `POST /v1/admin/market/sources/{id}/refresh` | 重新识别并把 `last_checked_at` / `last_error` 写回 |
| 安装 / 升级 | `POST /v1/admin/market/sources/{id}/install` | 只下载选中插件目录 → 重打包 → 走 `Manager.Install`（签名校验、版本比较、热生效） |
| 删源 | `DELETE /v1/admin/market/sources/{id}` | 只删登记，不动已装插件 |

市场下载的默认客户端带建连期 IP 校验：域名解析到内网/环回即拒绝（`guardedDialContext`），这是与回调 SSRF 同一套判定的第二处落地。

## capability 与 format 怎么匹配

`capabilities` 声明"这渠道能渲染到什么程度"，消息的 `format` 声明"这条消息最强形态"。两者不匹配**不是错误**：渠道按降级矩阵尽力渲染，最差也发 `content` 纯文本。

| capability | 含义 | 降级去向 |
|---|---|---|
| `text` | 纯文本，所有渠道必备 | 终极兜底 |
| `markdown` | markdown 源文 | 降级成 `text` |
| `card` | 图文卡片（图片/按钮） | 降级成 `markdown` → `text` |
| `attachment` | 附件链接列表 | 无能力时丢弃并记日志 |
| `scheduled` / `read-receipt` | 规范预留，当前无官方渠道声明 | —— |

字段级矩阵见[消息格式规范](/reference/message-format)。

::: warning capability 目前只是声明
`capabilities` 会出现在插件列表里供人看，但**保存期没有任何"format 与 capability 匹配"的静态检查**——给只声明 `text` 的渠道排卡片不会报错，只会在发送时由渠道自己降级。别把它当成编译期保护：渠道尽力渲染、模板层按矩阵降级，这是运行期的责任。
:::

## 与工作流 `script` 节点的区别

两个都叫"脚本"、都用 goja，但边界完全不同，别混：

| | 插件脚本（`script-js`） | 工作流 `script` 节点 |
|---|---|---|
| 目的 | 协议适配：怎么把消息发出去 | 纯计算：算个数、拼个字符串、改上下文 |
| 宿主能力 | 按 `permissions` 注入 http/crypto/render/smtp/mqtt | **一个都不注入**，只有只读绑定（`payload` / `variables` / `nodes` / `item` / `index` …） |
| 能否碰网络 | 能（`host.http` 是唯一出口） | **不能** |
| 输出 | `{ok, external_id, retryable, error}` | `return` 的值（JSON 可序列化），缺省 `{}` |
| 超时 | `limits.timeout_ms`，并受 `attempt_timeout` 约束 | `with.timeout_ms`，缺省 2000ms、上限 30000ms |
| 副作用 | 真实的对外投递 | 只读绑定 + 深冻结全局，改不到宿主数据；`apply: true` 才写回消息上下文 |
| 失败后果 | 影响这次投递（重试或死信） | 影响这次运行（走 `error` 边或运行失败） |

详见[script 节点](/workflow/nodes/script)。要发通知就用 `send` 节点或插件，不要在 `script` 节点里想办法绕网络——沙箱里没有那个口子。

## 边界与坑

- **插件不是可信代码**：进程内 goja 沙箱是"能力白名单"级隔离，不是硬隔离。装第三方脚本等于让它跑在你的进程里，权限表只约束能力入口，不约束 CPU 与内存。不可信来源建议走进程外隔离方案。
- **`hosts` 空 = 不限域名**：默认配置对外网全开，谁都能发。生产务必填。
- **不要用 `permissions` 表达业务规则**：它管"能不能碰"，不管"该不该发"。
- **升级不重放在途任务**：老 `plugin_version` 的插件已被换掉时，老任务的 `Send` 会走新代码。需要"旧版可回溯"，请在升级前把积压清完。
- **README 只作展示**：市场来的 README 经 HTML 转义后渲染，不进编译路径；但 markdown 链接的 URI scheme 尚未白名单，前端渲染器侧是已知待加固项。

## 下一步

- 动手写一个包：[开发自己的插件](/plugins/development)
- 十个官方渠道的配置字段：[官方渠道](/plugins/official)
- 沙箱的威胁模型与硬化清单：[安全模型](/architecture/security)
- 插件包与渠道配置的持久化：[存储与部署形态](/architecture/storage)
