---
title: 写出第一个工作流
description: 把「紧急走短信、否则走钉钉」的简单路由升级成工作流，并用校验、干跑与运行记录逐节点核对。
---

# 写出第一个工作流

> 目标：把一条只能「全发」的路由改成工作流——`priority=urgent` 走短信、其余走钉钉，失败还有兜底边——并亲手用 validate、dry-run、runs 三段证据确认它真的按你想的分流。
> 前置条件：Herald 已在本地跑起来，你手上有 `$BASE` 与 `$TOKEN`（拿法见 [5 分钟快速开始](/guide/quickstart)）。

## 0. 工作流挂在哪：路由的 `workflow` 字段

| 你要给的 | 字段 | 说明 |
|---|---|---|
| 工作流定义 | `workflow` | 完整文档（`{apiVersion,kind,metadata,spec}`）或**裸 spec**（只写 `trigger`/`nodes`/`edges`）都能解析 |
| 绑定渠道 | `channel_ids` | 可以留空：保存时 `send` 节点引用的渠道会**自动并入** `channel_ids` |
| 走不走工作流 | — | `workflow` 非空就走工作流执行；为空则退回普通策略路由 |

保存链路是固定的：**先 JSON 解析，再 `flow.Validate` 结构校验，通过才落库**；校验不过返回 `400 工作流校验失败: …`，原文透出来。所以「保存成功」本身已经是一次校验，但你仍然值得先单独调一次校验接口——它更快、更安全。

工作流的最小结构是节点表 + 边表：`{"nodes":[…],"edges":[…]}`。同一运行内，节点**按定义顺序推进**；遇到 `delay` / `wait-until` / `send(await)` 会挂起该节点、继续推进其它就绪分支，全部推进完才把运行置为 `waiting`，到期唤醒续跑。边标签是严格约束，写错直接 400：

| 源节点 | 允许的 `when` |
|---|---|
| `condition` | `true` / `false` / `error` |
| `switch` | case 键 / `default` / `error` |
| `loop` | `body` / `done` / `error` |
| 其它节点 | 空标签 / `error` |

`error` 边的目标**必须是** `error-handler`，这是唯一的失败兜底入口。

## 1. 准备两个渠道

```bash
# 短信通道（示例网关；换成你自己的 endpoint 与凭证）
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"ch-sms","provider_id":"sms-generic","name":"短信（值班）","config":{"endpoint":"https://sms.example.com/send","app_key":"demo-key","app_secret":"demo-secret"}}'

# 钉钉群机器人
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"ch-dingtalk","provider_id":"dingtalk-robot","name":"运维群","config":{"webhook":"https://oapi.dingtalk.com/robot/send?access_token=demo"}}'
```

你应该看到两个 `201` 与渠道对象（含 `id`、`provider_id`、`enabled`、`version`）。渠道不存在时，`send` 节点会在干跑预览与真实运行里变成 `failed` 并给出 `渠道 "ch-sms" 不存在`，所以先把渠道建好。

## 2. 写 DSL 并单独校验

把工作流存成 `wf.json`（这里用完整文档；裸 spec 同样有效）：

```json
{
  "apiVersion": "herald/v1alpha1",
  "kind": "Pipeline",
  "metadata": { "id": "r-alert", "name": "告警分流" },
  "spec": {
    "trigger": { "type": "api" },
    "nodes": [
      { "id": "urgent", "type": "condition", "with": { "expr": "priority == 'urgent' || payload.severity == 'P1'" } },
      { "id": "sms", "type": "send", "with": { "channel": "ch-sms", "target": "13800000000" } },
      { "id": "im", "type": "send", "with": { "channel": "ch-dingtalk" } },
      { "id": "fallback", "type": "error-handler" }
    ],
    "edges": [
      { "from": "urgent", "to": "sms", "when": "true" },
      { "from": "urgent", "to": "im", "when": "false" },
      { "from": "sms", "to": "fallback", "when": "error" },
      { "from": "im", "to": "fallback", "when": "error" }
    ]
  }
}
```

::: warning send 的 template 只管节点输出
`send.with.template` 的渲染结果只写进节点输出的 `text`（用于运行记录与预览），**不改变实际发出的内容**——出站内容是消息里的 payload。要改写它，用 [script 的 apply](/workflow/nodes/script) 或直接在 `notify` 的 `payload` 里给。
:::

校验请求体是 `{"workflow": <文档>}`。为了不把 DSL 抄两遍，用 shell 拼一下：

```bash
{ printf '{"workflow":'; cat wf.json; printf '}'; } > wf-validate.json

curl -sS -X POST "$BASE/v1/admin/workflow/validate" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d @wf-validate.json
```

你应该看到：

```json
{ "valid": true }
```

校验会查：节点类型是否已实现（`ai.*`、`subflow`、`wait-ack` 会直接报未实现）、边标签是否合法、`error` 边是否指向 `error-handler`、`loop` body 是否引用存在且闭合、有没有孤岛与环、表达式能否编译。

## 3. 保存到路由（PUT）

```bash
{ printf '{"name":"告警分流","enabled":true,"workflow":'; cat wf.json; printf '}'; } > route.json

curl -sS -X PUT "$BASE/v1/admin/routes/r-alert" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d @route.json
```

你应该看到 `200` 与路由对象，重点是这两处：

```json
{ "id": "r-alert",
  "workflow": { "apiVersion": "herald/v1alpha1", "kind": "Pipeline", "spec": { "…": "…" } },
  "channel_ids": ["ch-sms", "ch-dingtalk"], "version": 2 }
```

`channel_ids` 里出现了两个渠道，但你只传了 `workflow`——这就是「`send` 引用的渠道自动并入」。`version` 每次更新 +1，方便对账。若路由不存在，`PUT` 返回 `404`；首次可改用 `POST /v1/admin/routes`（body 同上），或在控制台「路由」页新建。

## 4. 干跑：零写入的逐节点预演

干跑挂在**已保存**的路由上，所以顺序是「保存 → 干跑」：

```bash
curl -sS -X POST "$BASE/v1/admin/routes/r-alert/dry-run" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"payload":{"title":"磁盘使用率 92%","severity":"P1"},"priority":"urgent"}'
```

你应该看到按 DSL 顺序排列的节点预览：

```json
{
  "nodes": [
    { "id": "urgent", "type": "condition", "status": "succeeded", "output_preview": "{\"result\":true}" },
    { "id": "sms", "type": "send", "status": "succeeded", "would_send": ["ch-sms"],
      "output_preview": "{\"channel\":\"ch-sms\",\"dry_run\":true}" },
    { "id": "im", "type": "send", "status": "skipped" }, { "id": "fallback", "type": "error-handler", "status": "skipped" }
  ]
}
```

`would_send` 是「这条消息真跑时会发给谁」的答案；没走中的分支是 `skipped`。干跑用 mock 投递，**不落库、不真发**，但 `send` 节点仍会检查渠道与插件是否存在——所以它也能提前抓出拼错的渠道 ID。想推演失败分支，在 body 里加 `node_overrides` 把某个节点模拟成失败（`{"sms":{"mode":"fail"}}`）；这时 `sms` 是 `failed`、`fallback` 变 `succeeded`，兜底边接对了才看得到这个结果。另外记住：`send.with.template` 只渲染进**节点输出**（运行记录与干跑预览里能看到），真正发出去的内容来自消息的 `payload`；要改出站文案，用 [script 的 apply](/workflow/nodes/script) 改 `payload`。

## 5. 发两条不同 priority 的消息

```bash
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-alert","idempotency_key":"wf-urgent-1","priority":"urgent",
       "payload":{"title":"磁盘使用率 92%","severity":"P1"}}'

curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-alert","idempotency_key":"wf-normal-1","priority":"normal",
       "payload":{"title":"周报已生成"}}'
```

两条都应该返回 `202`（`{"message_id":"msg_…","status":"queued","created":true}`）。

验证走的是不同分支，看消息详情的 `deliveries` 最直接——`send` 节点会在运行时把投递行挂到同一条消息上：

```bash
curl -sS "$BASE/v1/messages/msg_…" -H "Authorization: Bearer $TOKEN"
```

- 紧急那条只有一条投递：`channel_id = ch-sms`。
- 普通那条只有一条投递：`channel_id = ch-dingtalk`。

`202` 只代表入队，投递状态随后由 worker 推进；`dead` 时看 `last_error`，方法在[排障](/tutorials/observability)。

## 6. 看运行记录，逐节点核对

```bash
curl -sS "$BASE/v1/admin/routes/r-alert/runs" -H "Authorization: Bearer $TOKEN"
```

响应是分页外壳（`limit` 缺省 50，即最近 50 条运行），从 `items[0].id` 取出运行 ID，再看详情：

```bash
curl -sS "$BASE/v1/admin/runs/run_…" -H "Authorization: Bearer $TOKEN"
```

你应该看到 `{"run":{…},"nodes":[…]}`，其中 `nodes` 是每个节点的落账记录：

```json
[
  { "node_id": "urgent", "status": "succeeded", "iteration": -1, "output": { "result": true } },
  { "node_id": "sms", "status": "succeeded", "iteration": -1,
    "output": { "delivery_id": "out_…" } },
  { "node_id": "im", "status": "skipped", "iteration": -1 },
  { "node_id": "fallback", "status": "skipped", "iteration": -1 }
]
```

核对三件事：走中的分支是 `succeeded`、没走中的是 `skipped`、`run.status` 是 `succeeded`。`iteration` 为 `-1` 表示顶层节点；循环体里的节点会有真实的迭代序号。

::: warning send 不带 await 时，投递失败不会触发 error 边
`send` 默认只负责「把投递任务展开进 outbox」就成功返回。投递之后才发生的失败（对端 500、超时、进死信）不会回传到节点的 `error` 边。要让「发送失败」走兜底，写 `"await": true`——节点会等到投递终态，`dead` 时节点失败并给出 `投递 out_… 死信: …`。
:::

## 7. 在画布里做同样的事

控制台的 `/#/workflow` 页是同一个 DSL 的可视化编辑器，等价操作：

1. 打开 `http://127.0.0.1:8080/#/workflow`，在顶部选择路由 `r-alert`；
2. 从左侧面板拖入 `condition`、两个 `send`、一个 `error-handler`，连线时在对话框里选 `true` / `false` / `error` 标签；
3. 右侧面板选渠道、填目标（`send.with.template` 只影响节点输出，别指望它改出站文案）；
4. 依次点 **校验** → **保存** → **干跑**；
5. 发完消息点 **运行叠加**，画布上每个节点直接显示 `运行: succeeded/skipped/failed`。

画布与 DSL 是同一份数据的两个视图：工具条里的「导入 / 导出 JSON」把 DSL 粘进画布（自动分层布局），或把当前画布导出成完整文档（不带坐标）。落库的永远是 DSL，所以手写的、API 改的、AI 生成的工作流在画布里长得一样，也过同一套校验。

## 如果卡住了

- 保存返回 `400 工作流校验失败: 边 … 的标签 … 非法`：对照上文边标签表，`condition` 只认 `true|false|error`。
- 保存返回 `400 工作流校验失败: 边 … 是 error 边，目标必须是 error-handler`：把 `error` 边的终点改成 `error-handler` 节点。
- 干跑返回 `400 该路由没有工作流定义，无法干跑`：`workflow` 还没保存成功，或保存到了另一条路由。
- 干跑里 `send` 节点 `failed`：先看 `error` 字段，多半是渠道不存在、插件未安装或模板渲染失败。
- 消息没进预期分支：看运行详情的 `nodes[].output`，`priority` 实际值以 `run.input` 为准（`notify` 缺省 `normal`）。

更多手段见[排障：干跑、运行记录与死信](/tutorials/observability)；节点细节见 [condition](/workflow/nodes/condition)、[send](/workflow/nodes/send)、[error-handler](/workflow/nodes/error-handler)。
