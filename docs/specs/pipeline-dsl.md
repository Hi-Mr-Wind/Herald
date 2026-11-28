# Pipeline DSL 草案（路由与工作流统一模型）

> **本文读者**：工作流引擎/编辑器/MCP 工具的实现者与 DSL 使用者；
> 读完能写出可校验、可执行的 DSL 文档，并理解 loop/break 护栏与断点续跑语义。

| | |
|---|---|
| 版本 | v0.2（草案） |
| 状态 | Draft |
| 关联 | [ADR-0001](../adr/0001-plugin-boundary-provider-only.md)、[ADR-0005](../adr/0005-ai-capability-via-mcp.md) |
| 代码 | `internal/core/pipeline.go` |

## 0. 目标与原则

**目标**：用一份 JSON DSL 同时表达"简单路由"和"复杂工作流"（if 分支、loop、
AI 节点、延迟、升级链），支撑可视化拖拽编排、MCP 编辑、NL 生成三种入口。

**原则**：

1. **DSL 是唯一事实源**。可视化编辑器、MCP 工具、自然语言生成，产出/消费的都是
   同一份 DSL；引擎只认 DSL，不认 UI。
2. **简单路由是退化的 Pipeline**：只有 `api` 触发器 + 一个 `send` 节点。
   `POST /v1/notify {route_id}` 不变，route_id 可指向简单路由或复杂工作流。
3. **静态可校验**：任何 DSL 在执行前必须通过 schema + 静态检查（§9），
   这也是 NL 生成结果的验证器。
4. **执行可恢复**：每节点输出持久化，wait/delay 跨重启，失败从断点续跑（§7）。

## 1. 顶层结构

```json
{
  "apiVersion": "herald/v1alpha1",
  "kind": "Pipeline",
  "metadata": { "id": "ops-alert", "name": "运维告警", "version": 3 },
  "spec": {
    "trigger": { "type": "api" },
    "params": [
      { "name": "severity", "type": "string", "required": true },
      { "name": "title", "type": "string", "required": true }
    ],
    "nodes": [],
    "edges": [],
    "limits": { "maxLoopIterations": 100, "maxParallel": 16, "deadline": "10m" }
  }
}
```

## 2. 触发器

| type | 说明 | config |
|---|---|---|
| `api` | `POST /v1/notify` 携带 route_id | — |
| `schedule` | cron 定时（**真调度**，见「schedule 触发器」） | `{ "cron": "0 9 * * *", "timezone": "Asia/Shanghai", "input": {} }` |
| `webhook` | 平台暴露的入站 webhook | `{ "path": "/hooks/alerts", "auth": "..." }` |
| `event` | 内部事件（如 DLQ 触发、投递失败事件） | `{ "event": "delivery.failed" }` |
| `mqtt` | 订阅 MQTT 主题，收到消息触发运行 | `{ "host", "port", "topic", "qos", "client_id", "username", "password", "tls" }`（见「MQTT 触发器」） |

### MQTT 触发器

"收到 MQTT 消息后执行后续流程"是 DSL 一等能力：**每收到一条订阅消息 → 启动一次
工作流运行**。

```json
"trigger": { "type": "mqtt", "config": {
  "host": "broker.internal", "port": 1883, "topic": "alerts/#", "qos": 1,
  "client_id": "Herald-alerts", "username": "u", "password": "${ENV:MQTT_PASSWORD}",
  "tls": false } }
```

**config 字段**：

| 字段 | 必填 | 缺省 | 说明 |
|---|---|---|---|
| `host` | 必填 | — | broker 地址 |
| `port` | | `1883` | broker 端口 |
| `topic` | 必填 | — | 订阅主题（支持 `+`/`#` 通配符），支持 `${ENV:NAME}` 插值 |
| `qos` | | `0` | QoS 等级 0/1（QoS1=至少一次） |
| `client_id` | | — | MQTT 客户端 ID |
| `username` | | — | 支持 `${ENV:NAME}` 插值 |
| `password` | | — | 支持 `${ENV:NAME}` 插值 |
| `tls` | | `false` | `true`=MQTT over TLS |

**`${ENV:NAME}` 插值**：`password` / `username` / `topic` 中出现该形式时从
`os.Getenv` 解析；解析不到（变量未设置或为空）→ 该路由**订阅失败并记日志**
（不影响其他路由，下个 Reconcile 周期重试）。

**触发语义（每条消息 = 一次运行）**：

1. **消息锚点**：为每次触发创建一条消息记录（`Enqueue(msg, nil)` 同款：
   `id=core.NewID("msg")`、`route_id`、`payload`=映射值、`status=queued`），
   运行锚定 `message_id`——与 notify 工作流路径一致，回调/历史可查；
2. **payload 映射**（进入 `Input.Payload`）：

   | 消息 payload | `Input.Payload` |
   |---|---|
   | JSON object（如 `{"k":1}`） | 解析值直接作 payload |
   | JSON array / 标量（如 `[1,2]`、`42`） | `{"value": 解析值}` |
   | 非法 JSON（含纯文本） | `{"text": 原文}` |

   JSON 解析失败**不算错误**，按 `{"text": 原文}` 入运行；
3. **variables 注入** `mqtt_topic` / `mqtt_qos` / `mqtt_retain`（消息的 topic、
   QoS 等级、retain 标志）；
4. 运行为入队时刻的 DSL 快照（§7），改工作流不影响在途运行。

**投递语义与去重**：QoS1=至少一次（broker 重连/重发可能重复投递）；
**重复消息不自动去重**——每条投递都是一次独立运行，与 notify 的幂等键同理，
需要精确一次语义时由业务在 payload 里带业务键自行去重。

**多实例注意**：同一 topic 被多个实例订阅 = **负载竞争消费**（一条消息只被一个
实例消费、触发一次运行，QoS1 至少一次语义）；同实例内多路由订阅同一 topic =
各自独立订阅、各自触发运行，互不影响。

### schedule 触发器

> **实现注记**：schedule 触发器是**真调度**（robfig/cron 标准解析 + TriggerManager
> cron 计时，Reconcile 与路由变更对齐），不是占位配置——保存即按 cron 运行。

```json
"trigger": { "type": "schedule", "config": {
  "cron": "0 9 * * *", "timezone": "Asia/Shanghai",
  "input": { "seed": "daily-report" } } }
```

**config 字段**：

| 字段 | 必填 | 缺省 | 说明 |
|---|---|---|---|
| `cron` | 必填 | — | **5 段** cron（分 时 日 月 周），robfig/cron 标准解析（含 `@every 1s`、`@hourly` 等描述符）；解析失败 → Validate 400 |
| `timezone` | | 系统时区 | cron 求值时区（IANA 名，如 `Asia/Shanghai`）；非法 → 400 |
| `input` | | `{}` | 每次触发运行的 payload（JSON object；`null`/缺省 = `{}`）；非 object → 400 |

**调度语义（每到点 = 一次运行）**：

1. **消息锚点**：每次到点创建一条消息记录（同 MQTT 触发器：`Enqueue(msg, nil)`
   建消息 + `StartRun` 锚定 `message_id`），`payload`=`config.input`、
   `variables` 注入 `schedule_fired_at`（cron 计划触发时刻，RFC3339）——
   回调/历史可查；
2. **错过不补**：计时每次只排「当前时刻之后的下一个触发点」——**进程重启 /
   停机期间错过的触发点不补跑**，只按 cron 计算下一次；
3. **Reconcile 对齐**：启动时 + 每 60s 扫描路由，计时增删与路由变更对齐
   （删除/禁用/改走其他触发 → 撤销计时）；运行中改 `cron`/`timezone`/`input` →
   **先撤旧计时再建新**；
4. **多路由**：同一 cron 多路由 = 各自独立计时、运行各跑各的；
5. **多实例**：各实例各自持有计时、**每到点各触发一次**（不做跨实例去重）；
   需要全局单次触发时请单实例部署（或由外部调度器触发 `api` 路由）。

## 3. 节点类型

| type | 作用 | with 关键字段 |
|---|---|---|
| `condition` | if 判断 | `expr`（表达式，见 §4） |
| `switch` | 多路分支 | `expr`, `cases` |
| `loop` | 循环 | `over`（列表表达式）, `body`（子图）, `maxIterations` |
| `transform` | 数据映射/计算 | `expr`, `output` |
| `template` | 文案渲染 | `template`, `format` |
| `script` | 脚本计算（goja 沙箱，见「script 节点」；`apply` 可应用到消息） | `source`, `timeout_ms`, `apply` |
| `ai.summarize` | 摘要聚合 | `input`, `prompt`, `model`, `fallback` |
| `ai.translate` | 翻译 | `input`, `targetLang`, `fallback` |
| `ai.classify` | 分类/定级（输出驱动 if 线） | `input`, `labels`, `output` |
| `ai.generate` | 结构化 payload → 渠道文案 | `input`, `style`, `fallback` |
| `delay` | 延迟 | `duration` |
| `wait-until` | 等到指定时刻（定时节点，见「wait-until 节点」） | `at` \| `daily` \| `expr`, `timezone` |
| `wait-ack` | 等待确认（升级链用） | `timeout`, `onTimeout` |
| `send` | 发送（引用 Channel） | `channel`, `template`, `target` |
| `fanout` | 并发分支 | `branches` |
| `merge` | 汇合（含 k 定数/quorum，见「merge 节点」） | `k`（0=等全部；>0=定数提前放行） |
| `subflow` | 调用另一个 Pipeline | `pipeline`, `params` |
| `error-handler` | 错误处理分支入口 | — |

### script 节点（内联 JS 计算）

> **实现注记（v0.4）**：script 节点是**纯计算沙箱**（goja，每执行一次全新 VM），
> 与 send 节点背后的插件脚本运行时（[ADR-0002](../adr/0002-script-runtime-goja.md)）
> 是两套边界：不注入任何宿主能力（无 http/crypto/template/host），
> 只做数据处理，输出供下游节点引用。

```json
{ "id": "s1", "type": "script", "with": {
  "source": "const total = payload.items.length; return { total, first: payload.items[0] };",
  "timeout_ms": 2000
} }
```

**with 字段**：

| 字段 | 必填 | 缺省 | 说明 |
|---|---|---|---|
| `source` | 必填 | — | JS 函数体（ES2015+，可写 `const/let/return`）；**保存期编译检查**，空或语法错误 → Validate 400 |
| `timeout_ms` | | `2000` | 单次执行超时（毫秒），合法区间 0..30000（0=取缺省 2s；>30s 校验拒绝） |
| `apply` | | `false` | **应用到消息**开关（见下节「apply」）：true 时返回值含 `payload`/`variables` 键则应用为消息上下文；缺省 false = 纯计算。值必须是 JSON 布尔字面量，且**仅 script 节点支持**（其余节点带 `apply` → Validate 400） |

**运行环境（只读绑定）**：每次执行全新 VM 实例——无跨执行状态、VM 不逃逸。
注入与 §4 表达式环境**同形的 plain object**（深冻结，改写抛 TypeError、
改不到宿主数据）：`payload`、`variables`、`params`、`priority`、`target`、
`item`、`index`、`nodes`。loop body 内 `item`/`index` 为当前项与下标；
脚本节点可位于顶层或 loop body。

**输出**：`return` 值必须 **JSON 可序列化**（对象/数组/标量），它就是节点输出，
下游按 `nodes.<id>.<字段>` 或 `nodes.<id>.output.<字段>` 引用（§4 同款）。
`undefined`/`null`（或没有 `return`）→ 输出 `{}`；返回函数、循环引用、NaN 等
不可 JSON 序列化的值 → **节点失败**（走 error 边/失败语义，§6）。

**护栏**（稳定性优先，缺省由引擎配置）：

| 护栏 | 缺省/上限 | 说明 |
|---|---|---|
| 执行超时 | 2s / 30s 硬顶 | 到点 goja Interrupt 强制中断（JS try/catch 不可逃逸），节点失败"脚本执行超时" |
| `limits.maxScriptMs` | 0=不限 | pipeline 级**只收紧**所有 script 节点超时（合法区间 0..30000） |
| 输出大小 | 64KB | 序列化后超过 → 节点失败"输出过大" |
| 调用深度 | 1024 | 无限递归 → 栈溢出转节点失败（不打崩进程） |
| 动态代码 | 禁用 | `eval`/`Function` 已移除；`while(true)` 等失控代码由超时兜底 |
| panic | recover | 引擎侧异常转节点失败，不外泄 |

**性能**：编译结果按 `source` 全局缓存——同 source 只编译一次，执行期复用
已编译 Program（仅重建 VM，毫秒级）；VM 按次创建换取零状态残留与并发安全。

#### apply（应用到消息，v0.6）

> **解决的痛点**：脚本的 payload/variables 绑定是冻结只读的，返回新对象下游
> send 又不认——"给某渠道的消息加个标记"这类**改消息内容**的事做不了。
> `apply: true` 把返回值中的 `payload` / `variables` **应用为消息上下文**，
> 后续一切消费方立即看到新值。

```json
{ "id": "s1", "type": "script", "with": {
  "apply": true,
  "source": "return { payload: { ...payload, title: payload.title + '【标记】' }, variables: { ...variables, marked: 'true' }, my_extra: 1 };"
} }
```

**触发条件**：`with.apply: true` **且**返回值（对象）含 `payload` / `variables`
键——任一键即触发该键的应用：

| 返回值 | 行为 |
|---|---|
| 含 `payload` 键 | `payload` **整体替换**消息 payload（保留原字段请自行展开 `...payload`） |
| 含 `variables` 键 | `variables` **整体替换**消息 variables（同上，展开 `...variables` 保留） |
| 两键皆无 | **无操作**（不写库、不动上下文），返回值照旧是节点输出 |
| `apply` 缺省/false | **纯计算**（现状语义零改动）：返回值原样是节点输出，`payload`/`variables` 就是普通业务字段，**不会被误吞** |

- **消费规则**：apply 命中的保留键从**节点输出**中消费掉（`nodes.<id>` 不再携带
  这两个键）；其他键照旧是节点输出（`nodes.<id>.<字段>`）。要引用生效后的
  上下文直接用 `payload` / `variables` 绑定。
- **形状约束**（违反 → 节点失败，走 error 边/失败语义 §6；不写库不动上下文）：
  `payload` 必须是 **JSON 对象**（null/数组/标量拒绝）；`variables` 必须是
  **字符串值 map**（值非字符串（含 null）拒绝）。
- **生效范围**（后续节点立即可见）：
  1. 下游 expression / script 绑定读到新 payload/variables；
  2. send 的 `template` 渲染用新值；
  3. **send 发出去的内容用新 payload/variables** —— worker 投递时从消息记录
     构造 `core.Message`（engine/worker.go），天然取到生效值；
  4. 挂起唤醒 / 断点续跑后仍生效（消息记录是唯一真相源，运行续跑时对齐）。

**历史保真（所见即所发）**：apply 同步更新**库里的消息记录**（消息历史看到的
就是发出去的）。**首次 apply** 把 apply 前的原始值快照进消息 `metadata`：

| 键 | 值 |
|---|---|
| `__original_payload` | 原始 payload 的 JSON 文本 |
| `__original_variables` | 原始 variables 的 JSON 文本 |

快照**只在键缺失时写入**（首次 apply 的原值幂等保留，后续 apply 不覆盖），
可审计恢复：把两键的 JSON 解回 payload/variables 再应用一次即可回到原值。

**作用域是消息级**（不是分支局部）：fanout 分支里的 apply 影响**后续所有发送**
（含其他分支的 send）；loop body 内的 apply **按迭代生效**（每次迭代在上一次
apply 的基础上继续，loop 后节点读到最终值）。

**并发**：同消息多个分支同时 apply → **last-write-wins（后写覆盖，不合并）**。

**原子性**：消息记录更新失败 = **节点失败**（env 不被污染，error 边可兜底）。
apply 的落库与节点记录落账之间存在极小崩溃窗口：重跑按 **at-least-once**
语义可能重复应用（与 send 节点动态展开 outbox 同款窗口）。

**校验（400）**：`with.apply` 非 JSON 布尔字面量 / 非 script 节点带 `apply` →
Validate 报错。

### wait-until 节点（定时等待：等到某时刻）

与 `delay`（等时长）互补：`wait-until` **等到指定时刻**再继续。

```json
{ "id": "w1", "type": "wait-until", "with": { "at": "2026-12-01 09:00:00", "timezone": "Asia/Shanghai" } }
{ "id": "w1", "type": "wait-until", "with": { "at": "2026-12-01T09:00:00+08:00" } }
{ "id": "w1", "type": "wait-until", "with": { "expr": "payload.deadline" } }
```

**with 字段**（`at` / `daily` / `expr` **三选一必填**）：

| 字段 | 必填 | 缺省 | 说明 |
|---|---|---|---|
| `at` | 三选一 | — | 绝对时刻字面量（不做表达式求值）：**主格式 `2026-12-01 09:00:00`**（按 `timezone` 解析，缺省系统时区）；兼容 RFC3339 `2026-12-01T09:00:00+08:00`（**带偏移则偏移优先于 `timezone`**） |
| `daily` | 三选一 | — | `"HH:MM"`（两位时:两位分），取**下一个该时刻**：今天还没到 → 今天；已过今天（或恰好等于）→ 明天 |
| `expr` | 三选一 | — | 表达式求值为**时刻**（env 同 §4 表达式环境：`payload`/`variables`/`params`/…）：结果为字符串 → 按 `at` 的两种格式解析；结果为数字 → 按 **unix 秒**（小数截断）。例：`payload.deadline`、`params.run_at` |
| `timezone` | | 系统时区 | IANA 名（如 `Asia/Shanghai`）：`daily` 与**无偏移** `at`/`expr` 字符串的解析时区 |

**输出契约**：

| 场景 | 节点输出 |
|---|---|
| 目标时刻已过（含恰好等于当前时刻）→ 立即通过 | `{"waited": false}` |
| 正常等到 | `{"waited": true, "until": "<RFC3339>"}`（`until` = **解析后**的目标时刻） |

**执行语义**：

1. **挂起/续跑**：未到点 → 节点 `waiting`（记录 `until` / `wake_at_ms` 断点锚点），
   run 置 `waiting` + `WakeAt`，到期由 ClaimRuns 唤醒续跑——与 `delay` 同一套
   挂起机制，**断点续跑天然兼容**（跨重启按节点记录续跑，`until` 输出稳定）；
2. **loop / break 兼容**：loop body 内按迭代挂起续跑（同 `delay`）；break 在
   等待续跑后照常生效。注意 `at` 是绝对时刻字面量：循环里第二个迭代再执行
   同一节点时若已过点 → 按契约立即通过（`{"waited": false}`）；
3. **失败语义**：`expr` 求值失败、结果无法解析为时刻（含类型错误）→ **节点失败**
   （走 error 边/失败语义，§6）——**不挂起**；
4. **deadline 护栏**：等待计入运行 `limits.deadline`（缺省 10m，单次执行总时长）。
   等到远期时刻（如 `daily` 到明天）请把 `limits.deadline` 放大到覆盖等待时长
   （例：`"limits": {"deadline": "24h"}`），否则节点/运行按 deadline 护栏失败；
5. **校验（400）**：`at`/`daily`/`expr` 并存或三者皆缺 / `at` 无法解析 /
   `daily` 非 `HH:MM` / `expr` 编译失败 / `timezone` 非法 → Validate 报错。

### merge 节点（汇合：全部终态或 k 定数提前放行）

与 `fanout`（并发分支）配对的汇合节点。带 **k 定数（quorum）**语义：
"4 个渠道 3 个成功就算赢"——k 条入边分支成功即**提前成功**，不等其余分支。

```json
{ "id": "m1", "type": "merge", "with": { "k": 3 } }
```

**with 字段**：

| 字段 | 必填 | 缺省 | 说明 |
|---|---|---|---|
| `k` | | `0` | **成功定数（quorum）**：`0`（或缺省 `with`）= 等**全部前驱终态**（现状行为，零改动语义）；`k>0` = k 条入边分支成功即提前成功。校验（400）：`k` 不能为负；`k>0` 时不得超过入边分支数（否则定数永不可能达成） |

**分支与计数**：分支 = merge 的一条入边（按来源节点去重）。分支状态：

| 分支状态 | 判定 | 计数 |
|---|---|---|
| 成功 | 来源节点 `succeeded` **且** 入边被激活（condition/switch 未走中的标签边不算汇入） | 计入定数、列入 `succeeded` |
| 失败 | 来源节点 `failed` | 不计入定数、列入 `failed` |
| 跳过 / 未启动 / 在途 | `skipped`、无记录、`waiting`/`running` | 两者皆不列；在途（waiting）不算终态 |

**触发判定**（顶层执行与 loop body 内迭代两处同语义）：

| 条件 | 行为 |
|---|---|
| **成功分支 ≥ k** | 节点**提前成功**：不等其余分支——waiting 的分支（await/delay/wait-until 在途）也不等 |
| 全部前驱终态 | 成功分支 ≥ k → 成功；仍 < k → 节点**失败**（可接 `error` 边，错误文本含成功数/要求数） |
| k=0 / 缺省 | 等全部前驱终态（现状行为不变） |

**输出契约**：

| 形态 | 节点输出 |
|---|---|
| `k=0`（缺省） | 原形态不变：按前驱 ID 归并的 map（`{"<前驱id>": <前驱 output>, ...}`） |
| `k>0` | `{"succeeded": [节点id…], "failed": [节点id…], "k": N, "total": M}`——`succeeded`/`failed` 按节点 id **升序**（输出顺序稳定）；`total` = 入边分支数；未启动/在途/skipped 分支两个列表都不出现 |

**提前放行的跳过（省掉多余发送）**：k 达成提前成功时，对**尚未开始**（无节点记录）且**下游闭包只汇入本 merge** 的分支节点写 `skipped` 记录；分支链剩余部分按 skipped 传播照旧。**保守边界**（避免误伤共享节点）：

- 节点有任何**其他下游**（共享数据节点、共享汇点；error 兜底出边同样计入"其他下游"）即**不跳**——只跳"无其他下游"的纯分支节点；
- **已在途的分支不撤回**：`waiting`/`running` 记录继续跑完（delay/send-await 到期正常结束、投递照常收尾）；
- loop body 内与顶层同语义（记录按迭代落，每迭代独立判定）。

**分支失败不直接炸运行**：带 k 的 merge 把分支失败当一等输入（`output.failed` 就是这些分支）——失败分支**没有 error 兜底出边**且**至少汇入一个带 k 的 merge** 时，失败不再直接判运行/迭代失败，由 merge 出终判；分支**有 error 出边时照旧走 error 兜底**（§6 既有语义不变）。merge 自身失败（定数不足）走自己的 `error` 边/失败语义，error-handler 可从失败输出直接读到 `succeeded`/`failed`/`k`/`total`。

**断点续跑**：merge 记录已落（succeeded/failed）则**不重算**——提前放行后的输出跨重启稳定（后续分支成功不并入）；skipped 记录照常持久化、传播照旧。

**loop body**：merge 可位于循环体内，按迭代落记录、逐迭代独立计数。body 为串行 mini-walk：等待中的分支会先挂起迭代，唤醒后 merge 立即按 k 放行、不再执行剩余分支（多余发送照省）。

## 4. 表达式与数据流

条件/映射用统一表达式引擎（expr-lang 或 cel-go），节点间通过**输出引用**传值：

```
${nodes.classify1.output.label}     某节点的输出
${params.severity}                  入参
${payload.title}                    消息负载
${targets}                          接收方列表
```

表达式环境完整清单：`payload`、`variables`、`params`、`priority`、`target`、
`item`（loop 当前项）、`index`（loop 序号）、`nodes.<节点id>.<字段>`
（等价写法 `nodes.<节点id>.output.<字段>`；transform 节点的输出是裸值，
直接引用 `nodes.<节点id>`）。

`condition` 的 `expr` 求值为 bool，出边标签为 `true` / `false`：

```json
{ "id": "c1", "type": "condition", "with": { "expr": "params.severity == 'P1'" } }
```
```json
{ "from": "c1", "to": "send_sms", "when": "true" },
{ "from": "c1", "to": "send_im",  "when": "false" }
```

## 5. loop 语义与护栏（关键）

> **实现注记**：loop 为**串行迭代**（每迭代输出按 (node, iteration) 持久化，
> 崩溃后从当前迭代续跑）；"收件人列表展开为并行 fanout"的优化与**嵌套 loop**
> （body 内含 loop）留待后续——嵌套迭代与平面迭代键 (run,node,iteration) 冲突，
> 校验期明确报"未实现"。DSL 文档兼容两种解码形态：完整文档
> （`{apiVersion,kind,metadata,spec}`）与裸 `spec` 对象。

### 执行序（画布所见即所得，v0.5）

**循环体内画什么顺序就跑什么顺序**——body 的执行序由**画的边**决定，不再由
`with.body` 数组决定：

| 规则 | 语义 |
|---|---|
| 执行图 | body 成员边子图（成员→成员的边，不含 loop 出入口边） |
| 迭代起点 | loop 的 `body` 出边目标（多个入口 = 按边序先后）；无成员入边的连通成员同样在迭代起点执行 |
| 推进 | 沿成员间边推进；`when` 标签在体内照常路由：condition `true`/`false`、switch case、**send 成功走空边**、`error`→catch 子图（tryCatch 内联执行） |
| 就绪判定 | 全部成员前驱在本迭代落定 + 任一入边激活且 when 匹配（与顶层 walk 同构）；就绪但无入边激活 → `skipped`（跳过传播） |
| 同层并行分支 | **迭代内顺序执行**：同层多就绪按节点定义序串行（确定性优先；并行分支在迭代内顺序执行） |
| 循环出口 | 成员回连 loop 的 `body` 边 / `done` 语义照旧；break 语义照旧（边驱动下 break 目标可达即生效） |

**兼容开关**（两种形态自动判定，旧图零回归）：

| 形态 | 判定 | 执行序 |
|---|---|---|
| 边驱动（新图） | body 成员间存在任何成员→成员的边 | 按画的边（上表） |
| 数组序兼容（旧图） | 成员之间**零边**（只有 loop→member body 边 + 数组序） | `with.body` 数组序（现状语义，原数组序路径保留） |
| 混用 | 部分成员有边、部分零边 | 连通部分按边；**孤立成员按 `with.body` 数组序追加执行**（去重，已有记录不重跑） |

- `with.body` 保留为**成员归属**（校验闭包 / 兼容模式 / 孤立成员数组序用）；
  边驱动模式下**运行序不看数组**；
- catch 子图（error 边激活的兜底链）语义不变：tryCatch 内联执行，失败即吸收、
  循环继续；断点续跑不变（(node, iteration) 记录仍是唯一依据）。

```json
{
  "id": "l1",
  "type": "loop",
  "with": {
    "over": "payload.recipients",
    "maxIterations": 50,
    "body": ["render_one", "send_one"],
    "as": "item"
  }
}
```

**迭代来源二选一**（2026-11-26 增补）：

| 来源 | 语义 | item / index 绑定 |
|---|---|---|
| `over` | 求值列表，逐项迭代（如 `payload.recipients`） | 当前元素 / 下标 |
| `count` | **按次数迭代**（"重复某阶段 N 次"） | `0..N-1` / 同值 |

`count` 可为数字字面量（`"count": 5`）或求值为整数的表达式（`"count": "payload.retry_times"`）。
两者并存校验报错。固定次数也可以写 `over: "[0,1,2]"`，但动态次数请用 `count`。

出边：`body`（循环体内末节点回连/继续）、`done`（循环结束）。

**护栏**（缺省值由引擎配置，DSL 可收紧不可放宽）：

| 护栏 | 缺省 | 说明 |
|---|---|---|
| `maxIterations` | 100 | 超出即 run 失败并告警 |

**body 失败与 catch 语义**（2026-11-26 修订，对齐 try/catch 直觉）：

| body 节点失败时 | 行为 |
|---|---|
| **接了 error 兜底**（`when:"error"` 边指向 error-handler） | 跑兜底分支（error-handler 及其下游），本迭代算"已处理"，**循环继续** |
| 没接兜底 | 循环失败（run failed；loop 自己的 error 边仍可在外层接住） |
| 兜底分支自身也失败 | 双重故障 → 循环失败（不吞） |

- 兜底分支（catch 子图）**不必、也不应**放进 `with.body`：它由 error 边激活，
  每次迭代恰好执行一遍（失败才走，成功路径不会经过）；放进 body 也兼容
  （失败被吸收后脊柱遇到已成功的兜底节点会跳过，不双跑）；
- 兜底分支内支持 delay（循环挂起到期续跑，断点续跑锚点照常）；

**break 节点**（2026-11-26 增补，`type: "break"`）：循环体/兜底分支内"达成目的即跳出"。

```json
{ "id": "br", "type": "break", "with": { "expr": "nodes.send.output != nil" } }
```

| 语义 | 说明 |
|---|---|
| `with.expr` 缺省 | 执行到即跳出（无条件） |
| `with.expr` 求值为真 | 跳出；为假则本节点 succeeded（`{break:false}`）继续循环体 |
| 跳出效果 | 循环**提前成功收工**：输出 `{iteration: 已跑轮数, broken: true}`，走 done 线继续下游 |
| 位置限制 | 必须在某个 loop 的循环体或兜底分支内（校验拒绝 loop 外的 break） |
| 出边 | 无真实出边（仅允许 body 回边指向所属 loop 作视觉收尾） |

"重试直到成功，最多 N 次"的标准写法 = `loop(count:N) { send(await) → break(条件=send 成功) }`，
失败走 error 兜底（delay 后进下一轮）——见预设库「重试直到成功」。
| 每迭代超时 | 30s | 单迭代超时 → 该迭代失败，按错误分支处理 |
| run 总 `deadline` | 10m | 覆盖所有迭代与等待 |
| `maxParallel` | 16 | fanout/loop 并发上限 |

**展开语义**：对"收件人列表"的循环在运行时**展开为并行 fanout**（子任务各自独立、
失败互不影响、不占串行执行槽）；用户画的 loop 主要用于"逐个尝试渠道"这类真串行逻辑。
状态爆炸防线：循环 + 重试的组合由 `maxIterations × maxRetries` 全局乘积上限兜底。

## 6. 错误处理与重试

- **send 节点**的重试遵循引用的重试策略对象（次数、指数退避+抖动、DLQ），
  Provider 只返回 `retryable`（[plugin-spec §4](plugin-spec.md)）；
- 节点失败且无 `error-handler` 边 → 沿默认错误路径 → run 标记 `failed`；
- `error-handler` 节点接收失败上下文（`error`, `failedNode`），可走降级分支
  （如"短信失败 → 改发钉钉"）或 `subflow` 告警；
- `ai.*` 节点必须声明 `fallback`（AI 慢/贵/不稳定，绝不允许出现在隐式关键路径上）。

## 7. 运行状态机

`run` 状态：`queued → running → waiting → succeeded | failed | cancelled`
`node_run` 状态：`pending → running → waiting → succeeded | failed | skipped`

- 每个 node_run 的**输出持久化**（`node_run.output`），重启后从断点续跑；
- `delay` / `wait-ack` 使 run 进入 `waiting`，调度器按时间表唤醒；
- `loop` 迭代以子 node_run 记录，便于断点续跑与审计；
- 在途 run 使用**入队时的 DSL 版本快照**，改 Pipeline 不影响进行中的执行。

## 8. 简单路由的映射

管理界面/CLI 的"简单路由"表单，序列化为退化 Pipeline：

```json
{
  "metadata": { "id": "daily-report" },
  "spec": {
    "trigger": { "type": "api" },
    "nodes": [{ "id": "s1", "type": "send", "with": { "channel": "email-ops" } }],
    "edges": []
  }
}
```

策略（fanout / failover / 加权 …）在退化 Pipeline 中表现为
`send` 节点的 `strategy` 字段或一组并联的 `send` 节点 —— 由路由表单生成，
用户无需接触 DSL。

## 9. 校验与干跑

**validate**（保存/NL 生成后必过）：

1. schema 校验（类型、必填字段、apiVersion）；
2. 图校验：无孤岛节点、无非法边标签、`loop.body` 引用的节点存在且闭合；
3. 表达式编译检查（语法错误、引用不存在的变量）；
4. 静态语义：send 引用的 Channel 存在且能力匹配（对 text-only 渠道排布 card → 报错）；
5. 护栏检查：maxIterations/deadline 不超过部署上限。

**dry-run**：mock Provider 执行整个 run，输出**每个节点的输入/输出预览**
与将要发出的请求（脱敏），不产生真实发送。可视化编辑器与 MCP 的
"应用前预览"都走这条通路。

## 10. 版本化

- `metadata.version` 每次保存 +1，历史版本可查、可回滚；
- 引用关系（route_id → pipeline、subflow → pipeline）解析到**发布版本**，
  草稿版本不影响线上；
- DSL 变更通过 `apiVersion` 演进（v1alpha1 → v1beta1 → v1），
  引擎至少兼容一个旧版本的迁移。

## 11. 与 MCP / NL 生成的关系

MCP 工具（ADR-0005）读写的正是本 DSL：`pipeline_apply(dsl)`、
`pipeline_validate(dsl)`、`pipeline_dry_run(dsl)`。
NL 生成工作流 = LLM 产出 DSL JSON → 走 §9 校验 → dry-run 预览 → 用户确认。
**DSL 是 AI 能力与人机界面之间的唯一协议。**

## 12. 版本历史

| 版本 | 日期 | 变更 |
|---|---|---|
| v0.1 | 2026-11-25 | 初稿：节点词汇、loop 护栏、状态机、校验与干跑 |
| v0.2 | 2026-11-26 | §2 增补 MQTT 触发器：config 字段、${ENV:NAME} 插值、payload 映射、QoS/去重/多实例语义 |
| v0.3 | 2026-11-26 | §5 增补 loop `count` 迭代来源与 `break` 节点；修订 body 失败 catch 语义（接 error 兜底则吸收继续） |
| v0.4 | 2026-11-27 | §3 增补「script 节点」：goja 只读沙箱、超时/输出护栏、编译缓存与 `limits.maxScriptMs` |
| v0.5 | 2026-11-27 | §5 增补「执行序（画布所见即所得）」：loop body 改为边驱动执行（body 边子图 = 执行图、入口按边序、同层定义序串行），兼容开关（成员零边回退数组序）与混用规则（连通按边、孤立按数组序追加）；`with.body` 降为成员归属 |
| v0.6 | 2026-11-28 | §3 增补「script 节点 apply（应用到消息）」：`with.apply` 显式开关，返回值 `payload`/`variables` 应用为消息上下文（下游绑定/模板/send 出站即刻生效，消息记录所见即所发 + 首次原值快照 `__original_*` 可审计恢复）；消息级作用域、loop 按迭代生效、并发 last-write-wins、更新失败=节点失败 |

## 13. 相关文档

| 文档 | 与本文的关系 |
|---|---|
| [../api.md](../api.md) | `POST /v1/admin/workflow/validate`、dry-run 端点 |
| [../mcp.md](../mcp.md) | MCP 工具读写本 DSL（`route_apply` 的 `workflow` 参数） |
| [plugin-spec.md](plugin-spec.md) | send 节点引用的渠道/插件契约 |
| [policy-spec.md](policy-spec.md) | 退化 Pipeline 的策略字段 |
| [hosted-and-mqtt.md](hosted-and-mqtt.md) | MQTT 触发器与 hosted 渠道设计 |
