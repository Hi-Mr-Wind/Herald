---
title: 开发自己的插件
description: 从空目录做出一个可安装的 Herald 插件：declarative 三步走、script-js 契约、hosted 信封、本地调试闭环、打包与签名。
---

# 开发自己的插件

> 读完你能从 `plugins/<id>/` 一个空目录开始，写出、调试、打包并签名一个可安装的插件。

## 第 0 步：选路径

| 你的情况 | 选 | 要产出的文件 |
|---|---|---|
| 一个 HTTP 请求就能发出去 | declarative | `plugin.yaml` + `declarative.yaml` + `config.schema.json` |
| 要签名、换 token、多步请求、复杂响应 | script-js | `plugin.yaml` + `send.js` + `config.schema.json` |
| 平台是服务端，客户端来订阅 | hosted | `plugin.yaml` + `hosted.yaml` + `config.schema.json` |

先试 declarative。它与 script-js 共用 `plugin.yaml` 和 `config.schema.json`，升级只改 `runtime` / `entry` 两行、换一个入口文件，渠道与路由引用完全不动。

## 第 1 步：declarative 完整演练

目标：把通知 POST 到你自己网关的 `/hook`，`2xx` 算成功。目录：`plugins/my-gateway/`。

### 1.1 plugin.yaml

```yaml
id: my-gateway              # 必须与目录名一致；^[a-z][a-z0-9-]{1,63}$
name: 自建网关
version: 0.1.0              # 升级必须严格更高
author: you
description: 把通知 POST 到自建网关的 /hook。
runtime: declarative
entry: declarative.yaml
config_schema: config.schema.json
mode: outbound
capabilities: [text]
permissions:
  http: true                        # 需要出站 HTTP
  hosts: ["gateway.example.com"]    # 收窄出站域名；留空 = 不限
limits:
  timeout_ms: 5000                  # 单次发送超时上限
```

### 1.2 declarative.yaml

```yaml
request:
  method: '{{ default .config.method "POST" }}'      # 值也可模板化
  url: "{{ .config.endpoint }}"
  headers:
    Content-Type: application/json
    Authorization: '{{ .config.auth }}'              # 渲染为空串 → 该头不发送
  body_template: |
    {"id": {{ json .msg.id }}, "format": {{ json .msg.format }}, "payload": {{ json .msg.payload }}}
response:
  success_when: "status >= 200 && status < 300"
  retryable_when: "status >= 500 || status == 429"
  external_id: "{{ .response.json.id }}"
```

| 键 | 语义 | 坑 |
|---|---|---|
| `request.method` | 模板；渲染后为空会报错 | 用 `default` 给兜底 |
| `request.url` | 模板，**必填** | 渲染为空 → `渲染 request.url: 结果为空` |
| `request.headers` | 值也是模板；渲染为空串时该头**不发** | 空 `Authorization` 不会变成空头 |
| `request.body_template` | Go `text/template`，上下文 `.msg` / `.config` | 函数只有 `json` `default` `lower` `upper` `trim` |
| `response.success_when` | expr-lang 布尔表达式，**必填** | 空值字面量是 `nil`，不是 `null` |
| `response.retryable_when` | 同上；省略 = 失败一律不可重试 | 这里只回答"值不值得重试"，别写重试循环 |
| `response.external_id` | 模板，上下文 `.msg` / `.config` / `.response` | `.response` 有 `status` / `text` / `json` |

模板数据里的 `.msg` 与脚本边界同键：`id`、`target`（首个接收方）、`targets`、`format`、`payload`、`variables`、`metadata`、`attachments`、`priority`、`created_at`。表达式环境只有三个变量：`status`（响应码）、`text`（响应体）、`json`（解析后的 JSON，非 JSON 为 `nil`）。

请求头合并规则：渠道配置里的 `config.headers`（字符串键值）为底，`declarative.yaml` 渲染出的同名头覆盖它，渲染为空串的键被删除。超时取 `config.timeout_ms` 与 `limits.timeout_ms` 中较小者——配置只能缩短，不能超过插件声明的上限。

::: warning declarative 不能做密码学
模板函数里没有哈希与 HMAC，所以上面的 `Authorization` 只能做"静态令牌占位"（把渠道里配好的密钥原样放进请求头），做不出 HMAC 签名。需要签名、多步换 token、复杂响应解析时，升级成 `script-js`；渠道配置与路由引用不用动。
:::

### 1.3 config.schema.json

```json
{
  "type": "object",
  "required": ["endpoint"],
  "properties": {
    "endpoint": { "type": "string", "title": "推送地址", "description": "如 https://gateway.example.com/hook" },
    "method":   { "type": "string", "title": "HTTP 方法", "enum": ["POST", "PUT"], "default": "POST" },
    "auth":     { "type": "string", "title": "鉴权头值", "x-secret": true, "description": "留空则不发送 Authorization 头" },
    "headers":  { "type": "object", "title": "附加请求头", "description": "键值均为字符串" },
    "timeout_ms": { "type": "number", "title": "超时（毫秒）", "description": "只能小于插件上限 5000" }
  }
}
```

字段约定：`title` = 表单标签、`description` = 灰色说明、`default` = 预填、`enum` = 下拉、`x-secret: true` = 密码框（管理台掩码、日志与试发报告打码；渠道详情 API 仍会返回 config 原文）、`x-ui: textarea|code` = 大输入框。object/array 字段渲染成"高级 JSON"框。

平台对 schema 只做**轻量**校验：`required` 必填键存在、声明过的键做基础类型匹配（`string`/`number`/`bool`/`object`/`array`）；未声明的键放行。校验失败不允许保存渠道，错误形如 `缺少必填字段 endpoint`、`字段 port 类型不符：期望 number，实际 string`。

**平台级可选键**（不进 schema、插件不感知）：`default_target`（消息没带 `targets` 时的接收方）、`rate_per_sec`/`rate_burst`（限流）、`breaker_failures`/`breaker_cooldown_s`（熔断），见[完整 API 参考的渠道章节](/api/reference)。按 `msg.target` 定位接收方的插件（邮件/短信/QQ/MQTT…）应让用户在渠道里填 `default_target`——「渠道 = 固定接收方」与渠道试发都靠它兜底。

## 第 2 步：script-js 契约

`plugin.yaml` 改 `runtime: script-js`、`entry: send.js`，并在 `permissions` 声明要用的能力。

::: tip 完整参考
执行模型、全部宿主函数、返回值语义与资源限制（超时/白名单/输入大小）见 **[script-js 运行时参考](/plugins/script-runtime)**。本节只给最短上手路径。
:::

### 2.1 函数与入参

```js
// 全局函数 send，同步语义；宿主负责并发、超时与重试。
function send(msg, cfg, host) {
    var resp = host.http.post(cfg.endpoint, {
        headers: { Authorization: cfg.auth },
        json: { to: msg.target, title: msg.payload.title, body: msg.payload.content },
    });
    if (resp.status === 200) {
        return { ok: true, external_id: resp.json && resp.json.request_id };
    }
    return { ok: false, retryable: resp.status >= 500, error: "HTTP " + resp.status };
}
```

三个形参同时也会注入为全局变量（`msg` / `config` / `host`），两种写法都可以。`msg` 形状：

| 键 | 说明 |
|---|---|
| `target` | 首个接收方 ID（手机号 / 邮箱 / `group_openid` / topic） |
| `targets` | 全部接收方 `[{kind, id}]`（多收件人场景） |
| `format` | `text` / `markdown` / `card` / `custom` |
| `payload` | 结构化内容：`title` `content` `markdown` `card` `attachments`，其余键透传 |
| `variables` / `metadata` | 字符串键值；`metadata` 常带 `trace_id` |
| `attachments` | 附件引用数组（`type` / `url` / `name` / `mime` / `size`） |
| `priority` / `created_at` | 优先级与消息创建时间（RFC3339） |

### 2.2 返回值

```js
return { ok: true,  external_id: "req_123" };               // 成功；external_id 用于对账
return { ok: false, retryable: true,  error: "HTTP 502" };  // 失败但值得重试
return { ok: false, retryable: false, error: "鉴权失败" };   // 失败且不该重试
```

`ok` 必填。返回非对象、缺 `ok`、字段类型不符都会被当作**适配器错误**（不可重试）。JS 抛异常同理：那是脚本 bug，不是对端故障。

### 2.3 host 函数按 permissions 注入

| 函数 | 权限 | 说明 |
|---|---|---|
| `host.http.get/post/put/del/request(url, opts)` | `http` | 碰网络的唯一出口；`opts` 支持 `headers`/`json`/`body`/`timeoutMs`，返回 `{status, text, json, headers}` |
| `host.crypto.hmac_sha256` · `hmac_sha256_base64` · `hmac_sha1` · `hmac_sha1_base64` · `sha256` · `sha256_base64` · `sha1` · `base64_encode/decode` · `hmac(alg, key, msg, opts)` | `crypto` | 签名/摘要在宿主算，脚本不自带密码学；通用 `hmac` 支持 hex/base64 原始密钥链与 base64url 输出 |
| `host.render(tpl, data)` | `render` | 内核模板引擎（函数同 declarative） |
| `host.smtp.send({server:{host,port,username,password,tls}, from, to, subject, text, html})` | `smtp` | 发邮件，`tls: auto/none/starttls/tls`（`auto` 按端口推断） |
| `host.mqtt.publish({host, port, client_id, username, password, tls, topic, payload, qos, retain})` | `mqtt` | 发布（QoS 0/1），成功以 PUBACK 到达为准 |
| `host.url_encode(s)` | 始终注入 | URL 百分号编码，签名串拼接常用 |
| `host.json.encode/decode` · `host.log(level, msg)` · `host.time.now()` | 始终注入 | `log` 由宿主脱敏；`time.now()` 返回 RFC3339 串 |

**未声明的权限不会注入函数**——脚本里拿到的是 `undefined`，调用即 TypeError（不可重试）。这是最常见的第一个坑。

### 2.4 失败语义映射

| 情形 | 建议 `retryable` |
|---|---|
| 5xx / 429 / 连接失败 / 超时 / 断线 | `true` |
| 4xx 参数错 / 鉴权错 / 目标不存在 | `false` |
| 业务响应码非 0（如钉钉 `errcode != 0`） | 看含义：频控类 `true`，配置类 `false` |
| 脚本抛异常 / 被宿主中断（超时） | 异常 = 不可重试；超时 = 宿主按可重试处理 |

契约三原则：**同步语义**（不建 goroutine/定时器，一次 `send()` = 一次渠道适配）、**无隐式重试**（不写重试循环）、**超时必达**（到期宿主中断脚本）。

## 第 3 步：hosted 插件怎么写

hosted 插件不写发送逻辑——内核管传输（会话表、心跳、慢消费者、端点），插件只声明**传输类型**与**信封长什么样**。

```yaml
# hosted.yaml：transport 决定客户端订阅端点，envelope 决定推送内容
hosted:
  transport: sse          # sse → GET /sse/{channel_id}；ws → GET /ws/{channel_id}
envelope:
  template: |
    {"id":"{{ .msg.id }}","title":{{ json (default .msg.payload.title "通知") }},"content":{{ json (default .msg.payload.content "") }},"format":"{{ .msg.format }}"}
```

`plugin.yaml` 必须是 `runtime: hosted` + `mode: hosted`（不一致会加载失败）。信封模板优先级：渠道配置 `envelope_template` > `hosted.yaml` 的 `envelope.template` > 内核默认（消息 JSON 信封）。

发送结果由内核判定，你不用写：

| 情形 | 结果 |
|---|---|
| 在线 ≥ 1 | `ok: true`，`external_id: "online=N"` |
| 在线 0 且 `require_online: false` | `ok: true`，`external_id: "online=0"` |
| 在线 0 且 `require_online: true` | `ok: false`、不可重试（进死信） |

::: warning hosted 的代价
只投在线会话、无离线重试；在线表是内存态（多实例需 sticky）。重要通知请 `hosted + outbound` 兜底。
:::

## 第 4 步：本地调试闭环

1. **放进开发目录**：`plugins/<id>/`（目录名必须等于 `plugin.yaml` 的 `id`），**重启服务**加载——目录加载只在启动时扫描（默认 `./plugins`，可用 `HERALD_PLUGINS_DIR` 改）；
2. **建渠道**：管理台「渠道 → 新建（选你的插件）→ 保存」，或 `POST /v1/admin/channels`；
3. **试发**：`POST /v1/admin/channels/{id}/test`，返回脱敏报告（方法 / URL / 凭证头打码 `***` / body 与响应各 ≤2KB），配错字段一眼可见；接收方与真实投递同语义：请求体 `target` → 渠道 `default_target`，两者都没有时按 target 定位收件人的插件会在 `error` 里说明；再发真消息时用 `POST /v1/notify`（`route_id` + `payload`），然后 `GET /v1/messages/{id}` 看 `deliveries` 里每次尝试的错误；
4. **改完再来**：开发目录改文件需重启；走安装接口的包改了版本重装即热生效。

```bash
# 试发：target 是接收方（缺省用渠道 default_target），payload 不传时默认 title/content 两条样例
curl -sS -X POST "$BASE/v1/admin/channels/ch-mine/test" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"target":"13800000000","payload":{"title":"测试","content":"收到即成功"}}'
```

常见错误速查：

| 现象 | 原因 |
|---|---|
| 安装报「模板渲染失败」 | 模板引用了不存在的配置字段（用 `default` 兜底） |
| 安装报「表达式编译失败」 | `success_when` 用了 `null`（应为 `nil`）或语法错 |
| 试发报「白名单」 | `permissions.hosts` 挡住了出站域名 |
| 试发超时 | `limits.timeout_ms` 太小或对端慢 |
| 成功但平台记失败 | `success_when` 没覆盖对端真实成功响应（对照试发报告里的响应改） |
| 脚本 `host.http` undefined | `permissions` 没声明 `http` |

## 第 5 步：打包与签名

开发目录只用于调试，发布必须打包：

- `.heraldplugin` = zip；文件在包根或**唯一顶层目录**内；单文件 ≤ 4MB、条目 ≤ 200、解压总量 ≤ 8MB；zip-slip（`../`、绝对路径、盘符路径、符号链接）一律拒绝；
- 目录名与 `id` 不一致会在扫描/安装时被拒；同 `id` 升级必须版本严格更高。

```bash
# 生成密钥对（私钥勿入库，仓库 .gitignore 已排除 keys/*.key）
go run ./cmd/plugesign -genkey -key keys/dev.key -pub keys/dev.pub

# 打包 + 签名：目录进，带 SIGNATURE 的 .heraldplugin 出
go run ./cmd/plugesign -key keys/dev.key -out dist-plugins/my-gateway.heraldplugin plugins/my-gateway

# 安装：请求体就是 zip 字节
curl -sS -X POST "$BASE/v1/admin/plugins" -H "Authorization: Bearer $TOKEN" \
  --data-binary @dist-plugins/my-gateway.heraldplugin
```

`SIGNATURE` 是插件根下的 JSON：`algorithm`（`ed25519`）、`public_key`（64 hex）、`signature`（128 hex）、`files`（除 SIGNATURE 外全部文件的 sha256）。签名覆盖 `files` 清单的 canonical JSON（紧凑、键按字节序、不转义 HTML、无结尾换行），且逐文件比对哈希——改一个字节、加一个文件、删一个文件都会被拒。

安装期在**落盘前**校验三件事：验签、核对文件哈希、`public_key` 命中信任表（`keys/official.pub` + `keys/trusted/*.pub`）。第三方发布方需先把公钥交给运维放进 `keys/trusted/`。打开强制校验后未签名包默认被拒；临时排障可设 `HERALD_ALLOW_UNSIGNED_PLUGINS=true`，生产保持关闭。

## 发布前检查清单

- [ ] `plugin.yaml`：`id` 合法且与目录名一致、`version` 严格更高、`description` 一句说清
- [ ] `config.schema.json`：每个字段有中文 `title` / `description`，密钥字段标 `x-secret`，`required` 准确
- [ ] `capabilities` 与真实渲染能力一致（别声明做不到的 `card`）
- [ ] `permissions` 只声明真正需要的；`hosts` 尽量收窄
- [ ] `limits.timeout_ms` 合理（HTTP 一般 3–10s）
- [ ] `success_when` / `retryable_when` 覆盖对端成功与典型失败形状
- [ ] `README.md`：配置字段表 + 一条使用注意（频控 / 签名 / 配额）
- [ ] 用「渠道试发」验证过成功路径**与**失败路径
- [ ] 发布包带 `SIGNATURE`，公钥已交给运维放进 `keys/trusted/`

## 相关

- [script-js 运行时参考](/plugins/script-runtime)：执行模型、全部宿主函数、返回值契约与硬性限制
- [插件体系总览](/plugins/)：runtime 对照、权限模型、生命周期 API
- [官方渠道清单](/plugins/official)：10 份可直接抄的 `plugin.yaml` 与 `config.schema.json`
- [消息格式规范](/reference/message-format)：`payload` 形状、降级矩阵、`extras` 约定
