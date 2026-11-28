# Herald 文档站写作规范（维护者与协作者必读）

> 这份文件不发布到站点，是内容质量的唯一口径。写任何一页之前先读完对应章节。

## 1. 站点结构

```
site/
├── index.md                  # 首页（layout: home）
├── guide/                    # 指南：定位、快速开始、概念、安装、配置、FAQ
├── tutorials/                # 动手教程：一步一命令，能照着跑通
├── workflow/                 # 工作流模型 + 节点手册 + 模式库 + 调试
├── architecture/             # 架构与设计取舍
├── plugins/                  # 插件体系、官方渠道、插件开发
├── ai/                       # MCP、自然语言生成
├── api/                      # 接入概览、完整 API 参考、错误与重试
└── reference/                # 消息格式、投递策略、路线图、开发指南
```

新增页面必须同时：

1. 在 `.vitepress/config.mts` 的 `sidebar` 里登记（否则页面存在但导航不可达）；
2. 从至少一个已有页面链接过来（孤儿页等于没写）；
3. 运行 `npm run build` 不掉链接检查。

## 2. 读者与语气

- 读者是**要落地这套系统的工程师**：后端、SRE、平台工程、插件作者。不是投资人和市场。
- 用第二人称"你"；产品自称"Herald"或"平台"，不要用"我们"堆砌。
- 先给结论，再给理由。每段只讲一件事，超过 5 行就拆。
- 宁可短而准，不要长而空。**禁止**"赋能/闭环/抓手/一站式/业界领先"这类词。
- 不写没有出处的性能数字（QPS、延迟、吞吐）。要讲代价就讲机制，不讲拍脑袋的指标。
- 中英文之间加空格（`发送一条 Webhook 消息`），专有名词保留原文（`outbox`、`failover`）。
- 术语第一次出现给一句解释，例如：`outbox（与业务写入同事务的待投递表）`。

## 3. 页面骨架

普通概念页：

```md
---
title: 页面标题            # 会覆盖侧边栏显示名，保持与 sidebar 一致
description: 一句话摘要，会被搜索引擎与社交卡片使用
---

# 页面标题

> 一句话说清这页解决什么问题、读完你能做什么。

## 为什么需要它        ← 问题背景，2~4 段
## 它怎么工作          ← 机制，配一个 mermaid 或表格
## 怎么用              ← 最小可用示例（可复制）
## 常见配置与取舍      ← 表格
## 边界与坑            ← 明确"做不到什么"
## 下一步              ← 2~4 个链接
```

节点页有固定模板，见 §6。

## 4. 可用的 Markdown 能力

- 代码块必须标语言：```` ```json ```` / ```` ```bash ```` / ```` ```go ```` / ```` ```js ````。
  没有语言时用 ```` ```text ````。
- Mermaid 直接写：

  ````md
  ```mermaid
  flowchart LR
      A[API] --> B[outbox]
  ```
  ````

  渲染在客户端，构建期不报错。节点不多于 12 个，标签用中文短句。
- VitePress 容器语法（推荐用，别用 emoji 当标题）：

  ```md
  ::: tip 什么时候用
  内容
  :::

  ::: warning 注意
  内容
  :::

  ::: danger 会丢消息
  内容
  :::

  ::: details 展开看完整 JSON
  内容
  :::
  ```

- 表格用于**字段、选项、对照**，不要用表格排版长段落。
- 站内链接一律用**绝对路径**：`[节点手册](/workflow/nodes/send)`。
  锚点用 `[表达式](/workflow/expressions#变量)`。
- 外链直接写完整 URL。仓库内规范文档可用 GitHub 链接。

## 5. 事实基线（写错就是 bug）

以下是当前实现的真实状态，**不要扩写、不要想象**：

| 事实 | 值 |
|---|---|
| 产品名 | Herald（仓库与二进制仍是 `herald`；命令写 `go run ./cmd/herald`） |
| 语言/版本 | Go 1.27+ |
| 存储 | PostgreSQL（一等）；MySQL ≥ 8.0（兼容，CI 双库） |
| 可选组件 | Redis（多实例共享限流/熔断状态与 hosted 广播；留空则不启用） |
| 默认端口 | `:8080`，控制台在 `/`，API 前缀 `/v1`，MCP 在 `/mcp` |
| 种子账号 | `admin / 123456`，首次登录强制改密 |
| 已实现触发器 | `api`（POST /v1/notify）、`schedule`（5 段 cron）、`mqtt`（订阅 → 每次消息一次运行） |
| 未接线触发器 | `webhook`、`event` 能通过校验但尚无订阅入口，文档中必须标"规划中" |
| 已实现节点（13） | `send` `condition` `switch` `transform` `template` `script` `loop` `break` `fanout` `merge` `delay` `wait-until` `error-handler` |
| 未实现节点 | `ai.summarize` `ai.translate` `ai.classify` `ai.generate` `subflow` `wait-ack` —— 只能在路线图/规划段落出现，且明确标注 |
| 投递策略 | `fanout` `failover` `weighted` `canary` `quorum` `conditional`，外加 `delay` `dedup_window` `dedup_key_expr` `quiet_hours` |
| 官方渠道（10） | 钉钉、飞书、企业微信、邮件、短信、QQ、Webhook、MQTT 发布、SSE 流、WebSocket 流 |
| 插件实现档次 | `declarative`（YAML 驱动 HTTP）、`script-js`（goja 沙箱）、`hosted`（内核管传输） |
| 表达式引擎 | expr-lang（类 C 表达式，如 `payload.severity == 'P1' && priority == 'urgent'`） |
| 模板引擎 | Go `text/template`，函数 `json` `default` `lower` `upper` `trim` |
| AI 现状 | ① MCP Server（读写管理面）；② 自然语言生成工作流（LLM → DSL → 校验 → 干跑）；`ai.*` 节点尚在规划 |

**执行模型要点（写节点页必须体现）**：

- 一次运行 = 入队时固化的 DSL 快照，改路由不影响在途运行。
- 同一运行内节点**按定义顺序串行推进**；遇到 `delay` / `wait-until` / `send(await)` 会挂起该节点、继续推进其它就绪分支，全部就绪分支跑完才把运行置为 `waiting`，到期唤醒续跑。**不要写"多分支同时并发执行"**，要写"分支互不阻塞，但单运行内顺序推进"。
- 每个节点输出持久化在 `node_run.output`，断点续跑以记录为准；`loop` 的记录按（节点, 迭代）落。
- 节点失败但**没有 error 边**、也不被带 `k` 的 `merge` 吸收 → 运行失败。
- 边标签有严格约束：`condition` → `true`/`false`/`error`；`switch` → case 键/`default`/`error`；`loop` → `body`/`done`/`error`；其余节点 → 空标签/`error`；`error` 边的目标**必须是** `error-handler`。

## 6. 节点页模板（13 页统一）

每页结构固定，读者可以横向对比：

```md
---
title: send 发送
description: 把消息投递到一个渠道实例，支持文案模板与等待回执
---

# send · 发送

> 一句话定位。

**输出**：`{"delivery_id": "out_…", "external_id": "…", "text": "渲染后的文案"}`

## 什么时候用

3~5 条判断，用 `-` 列表。

## 字段

| 字段 | 类型 | 必填 | 默认 | 说明 |
|---|---|---|---|---|

## 最小示例

一个完整可用的 node 片段（JSON），外加它需要的最小上下文（路由/渠道）。

## 输出与下游引用

说明能引用哪些键，例如 `nodes.s1.output.delivery_id`。

## 完整示例

一个 3~8 节点的完整工作流（含 edges），能直接 POST 到 `/v1/admin/routes`。

## 行为细节与坑

- 失败条件、重试语义、边界（超时、大小限制、幂等）
- 校验会拒绝什么（400 文案可引用）

## 相关

- [表达式与数据流](/workflow/expressions)
- [下一个相关节点](/workflow/nodes/xxx)
```

**必须有截图**：`## 在画布上怎么配` 一节放一张控制台实拍（画布 + 该节点的配置表单），图片存 `site/public/shots/nodes/<type>.jpg`，用 `[![alt](/shots/nodes/x.jpg)](/shots/nodes/x.jpg)` 引入以便点开大图。重新生成见 `site/scripts/shoot-node-shots.mjs`（需要本地跑起服务）。

**禁止**：只有字段表没有示例；示例缺少 `edges`；把"规划中"的行为写进"字段"表。

## 7. 校验规则必须与实现一致

写 `with` 字段表前，对照 `internal/flow/types.go`；写错误提示前，对照 `internal/flow/validate.go` 与各节点的 `exec*` 函数。文档里出现的每条 400 文案，都应该能在代码里找到近似字符串。

## 8. 教程写法

- 每篇教程是一个**可完成的目标**，不是功能清单。
- 步骤编号，每步给出：命令 / JSON / 预期响应。用 `curl` 时给 `$BASE`、`$TOKEN` 变量。
- 关键步骤后加"你应该看到"，给出可核对的结果。
- 最后给"如果卡住了"：3~5 条真实排查路径，链接到 [排障](/tutorials/observability)。

## 9. 提交前自检

- [ ] 侧边栏登记、至少一处入链
- [ ] 所有站内链接指向真实文件（构建会报 dead link）
- [ ] 代码块有语言标注，JSON 可解析
- [ ] 没有把未实现能力写成已实现
- [ ] 没有捏造指标
- [ ] 中英文空格、标点统一（中文用全角，代码内用半角）
