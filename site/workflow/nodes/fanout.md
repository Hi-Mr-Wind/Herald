---
title: fanout 扇出
description: fanout 是数据分流标记：把多条入边并成一份数据，再由出边交给多个下游分支。它本身不并发执行。
---

# fanout · 扇出

> `fanout` 是**数据分流标记**，不是调度器。它把多条入边的输出并成一份数据，再让多条出边把这份数据交给不同下游。

**输出**：无前驱 → `payload`；单前驱 → 该前驱的 output 原样；多前驱 → `{"<前驱id>": <前驱 output>, …}`

名字容易误导。Herald 在**同一次运行内按节点定义顺序逐个推进**：没有 goroutine 池，也没有 worker 队列。分支之所以"互不阻塞"，是因为 `delay`、`wait-until`、`send`（`await: true`）会把当前节点挂起成 `waiting`，让同一轮里的其它就绪节点继续走，而不是 `fanout` 把分支并行启动了。

所以分工是：**`fanout` 决定数据怎么分；谁先跑、什么时候挂起，由执行器决定。**

## 在画布上怎么配

[![fanout 节点：控制台工作流编排中的画布与节点配置](/shots/nodes/fanout.jpg)](/shots/nodes/fanout.jpg)

> 截图来自控制台「工作流编排」：选择本页示例对应的路由，点击画布上的节点，右侧就是它的配置表单。点击图片可看大图。

- **没有配置项**：它的行为完全由出边决定——三条出边就是三个分支。
- 不要把它当并发池：分支互不阻塞，但单次运行内仍是顺序推进。

## 什么时候用

- 同一份内容要发到多个渠道，并且之后想在一个点汇合结果（`fanout` → 多个 `send` → [`merge`](/workflow/nodes/merge)）。
- 多条上游路径的输出要合成一份数据，再统一交给下游。
- 你想在画布上明确标出"分叉从这里开始"，而不是让某个节点悄悄连出三条边。
- 你不需要它也能分叉：任意节点连出多条出边就是多个分支。`fanout` 的价值在"多入边 → 一份数据 → 多出边"。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|
| 无 | — | — | — | `fanout` 没有 `with` 字段 |

`fanout` 不读 `with`：写了不会被读取（`execFanout` 只看前后关系），引擎不会据此改变行为。别指望它控制分支数量或并发度——**分支数量完全由出边条数决定**，三条出边就是三个下游分支。

## 最小示例

```json
{
  "trigger": { "type": "api" },
  "nodes": [
    { "id": "f", "type": "fanout" },
    { "id": "s_ding", "type": "send", "with": { "channel": "ch-dingding" } },
    { "id": "s_feishu", "type": "send", "with": { "channel": "ch-feishu" } },
    { "id": "s_mail", "type": "send", "with": { "channel": "ch-mail" } },
    { "id": "m", "type": "merge" }
  ],
  "edges": [
    { "from": "f", "to": "s_ding" },
    { "from": "f", "to": "s_feishu" },
    { "from": "f", "to": "s_mail" },
    { "from": "s_ding", "to": "m" },
    { "from": "s_feishu", "to": "m" },
    { "from": "s_mail", "to": "m" }
  ]
}
```

`f` 没有入边，输出就是本次运行的 `payload`；三个 `send` 拿到同一份数据；`m`（`k` 缺省 = 0）等三个分支都终态后，把它们的输出按节点 id 归并成一份 map。三个渠道 id 换成你库里真实存在的渠道。

## 输出与下游引用

| 前驱情况 | `fanout` 的输出 | 下游怎么引用 |
|---|---|---|
| 0 条入边 | 本次运行的 `payload` 原样 | `nodes.f.<payload 字段>` |
| 1 条入边 | 该前驱的 output **原样透传**（不额外包一层） | 取决于前驱输出：`nodes.f.text` 或直接 `nodes.f.output` |
| ≥2 条入边 | `{"<前驱id>": <前驱 output>, …}`，键按前驱 id 升序 | `nodes.f.s_ding.delivery_id` |

透传意味着单前驱时下游引用的形状和"前驱直连"完全一样——这也是把 `fanout` 插进既有链路时不破坏表达式的原因。多前驱时如果某一路被跳过，对应键的值是 `null`。

## 完整示例

一个 6 节点的路由：先渲染统一文案，再分发给三个渠道，最后汇合。`workflow` 里的 `send` 引用的渠道会自动并入 `channel_ids`，但渠道本身必须已存在。

```json
{
  "id": "rt-alert-broadcast",
  "name": "告警三渠道广播",
  "strategy": "fanout",
  "channel_ids": ["ch-dingding", "ch-feishu", "ch-webhook"],
  "enabled": true,
  "workflow": {
    "trigger": { "type": "api" },
    "nodes": [
      { "id": "render", "type": "template", "with": {
        "template": "[{{ .payload.severity }}] {{ .payload.title }}" } },
      { "id": "f", "type": "fanout" },
      { "id": "s_ding", "type": "send", "with": {
        "channel": "ch-dingding", "template": "{{ .nodes.render.text }}" } },
      { "id": "s_feishu", "type": "send", "with": {
        "channel": "ch-feishu", "template": "{{ .nodes.render.text }}" } },
      { "id": "s_hook", "type": "send", "with": {
        "channel": "ch-webhook", "template": "{{ .nodes.render.text }}" } },
      { "id": "m", "type": "merge" }
    ],
    "edges": [
      { "from": "render", "to": "f" },
      { "from": "f", "to": "s_ding" },
      { "from": "f", "to": "s_feishu" },
      { "from": "f", "to": "s_hook" },
      { "from": "s_ding", "to": "m" },
      { "from": "s_feishu", "to": "m" },
      { "from": "s_hook", "to": "m" }
    ]
  }
}
```

`m` 的输出是三路投递记录的归并 map：`nodes.m.s_ding.delivery_id`、`nodes.m.s_feishu.delivery_id`、`nodes.m.s_hook.delivery_id`。

## 行为细节与坑

- **不要把它当 goroutine 池。** `fanout` 只做数据搬运，不创建任何并发执行单元。"4 个渠道同时发"在 Herald 里是"4 个 `send` 依次展开投递、互不等待回执"，不是 4 个线程。
- **顺序推进的后果**：一轮里所有就绪节点按 `nodes` 数组的定义序跑，直到每个都"完成或挂起"。分支里出现 `delay` / `wait-until` / `send(await)` 时，该分支挂起、执行器继续往下走，所以后面的分支看起来"先跑了"。全部就绪分支跑完才把运行置为 `waiting`。
- **慢的同步分支会占住轮次**：大 payload 的 `template`、耗时的 `script` 都是同步执行，排在后面的分支要等它返回。这叫"分支互不阻塞"的边界——只有挂起型节点才会让出执行权。
- **`maxParallel` 不是并发度开关**：`limits.maxParallel` 缺省 16，是运行级护栏，校验只要求非负（负数报 `limits.maxParallel 必须 > 0（0 表示不限）`）。当前执行器按定义序推进，不会按它并发展开分支，所以它不改变分支的推进顺序，也别指望它提升吞吐。
- **出边标签只有两种**：空标签或 `error`。写 `true` 之类的标签会被校验拒绝：`边 f→x 的标签 "true" 非法（fanout 出边仅空|error）`。
- **`error` 边接得上，但不会被触发**：`error` 边目标必须是 `error-handler`，而 `fanout` 只做透传、恒成功。真需要兜底，把 `error` 边接在下游可能失败的节点上。
- **按值分流别用它**：要"P1 走短信、其余走邮件"请用 [`condition`](/workflow/nodes/condition) 或 [`switch`](/workflow/nodes/switch)，`fanout` 不看数据内容。

## 相关

- [merge 汇合](/workflow/nodes/merge) —— 与 `fanout` 配对的汇合点，支持 `k` 定数提前放行
- [send 发送](/workflow/nodes/send) —— 分支末端真正投递的节点
- [表达式与数据流](/workflow/expressions) —— `nodes.<id>.<字段>` 的引用规则
- [常见模式配方](/workflow/patterns) —— 广播、定数成功等组合写法
