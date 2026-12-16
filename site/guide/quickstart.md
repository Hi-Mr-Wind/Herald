---
title: 5 分钟快速开始
description: 不用装 Go、不用写代码：下载构建好的 Herald 二进制，启动后在 Web 控制台里建渠道、建路由、发通知并查看投递结果——全程截图指引。
---

# 5 分钟快速开始

> **不用装 Go，不用编译，也不用写代码。** 下载一个构建好的二进制，在浏览器里点几下，5 分钟发出第一条通知。
> 这一页全程用真实控制台截图带路；用 Java / JS / Go 等语言调用见[调用 API 发送消息](/guide/sending)。

## 开始之前

| 需要 | 说明 |
|---|---|
| **一个数据库** | PostgreSQL 9.5+ 或 MySQL ≥ 8.0，建好一个空库 `herald` |
| 一个能收 HTTP 请求的地址（可选） | 用来验证 webhook 渠道；下面截图用本地一个 HTTP 接收端演示，你可以换成企业微信机器人、内部接口或任意 HTTP 服务 |

不需要 Go、Node，也不需要自己编译前端：控制台已内嵌在二进制里。

## 第 1 步：下载并解压（1 分钟）

到发布页下载对应平台的压缩包：

- **GitHub Releases**：<https://github.com/Hi-Mr-Wind/Herald/releases>
- **Gitee Releases**（国内更快）：<https://gitee.com/MR-wind/herald/releases>

| 平台 | 文件名（以 v0.1.1 为例） |
|---|---|
| Windows amd64 | `herald_v0.1.1_windows_amd64.zip` |
| Linux amd64 / arm64 / armv7 | `herald_v0.1.1_linux_amd64.tar.gz` 等 |
| macOS amd64 / arm64 | `herald_v0.1.1_darwin_amd64.tar.gz` 等 |

**Linux / macOS：**

```bash
tar -xzf herald_v0.1.1_linux_amd64.tar.gz
cd herald_v0.1.1_linux_amd64
./herald -version
```

**Windows：** 解压 zip，在解压后的目录打开 PowerShell：

```powershell
cd herald_v0.1.1_windows_amd64
.\herald.exe -version
```

压缩包里有 `herald`（主程序）、`herald-mcp`、`plugesign`、`config.example.toml` 和 `plugins/` 目录——**整个目录一起解压，不要只拿走 exe**，插件从 `./plugins` 加载。

## 第 2 步：连上数据库并启动（1 分钟）

先建一个空库（只建一次）：

```bash
createdb herald
```

复制配置样例，改 `[db]` 这两行：

```bash
cp config.example.toml config.toml        # Windows: copy config.example.toml config.toml
```

```toml
[db]
driver = "postgres"
dsn = "postgres://postgres:@127.0.0.1:5432/herald?sslmode=disable"
```

启动（在解压目录里）：

```bash
./herald            # Windows: .\herald.exe
```

看到 `Herald 已启动` 就成功了：表结构自动迁移，官方插件自动加载，不需要额外步骤。

接下来都在浏览器里操作：打开 <http://127.0.0.1:8080> 。

::: tip 不想写配置文件？
环境变量同样能跑：`HERALD_DB_DRIVER=postgres HERALD_DB_DSN='postgres://…' ./herald`（配置文件优先级更高）。
:::

## 第 3 步：登录控制台（30 秒）

用初始账号 `admin / 123456` 登录。**首次登录会要求修改密码**，改完用新密码重新登录即可。

![Herald 控制台登录页](/shots/quickstart/login.jpg)

登录后左侧是主菜单：概览、**渠道**、**路由**、工作流编排、**发通知**、工作流运行、消息历史……接下来只用到「渠道」「路由」「发通知」三项。

## 第 4 步：创建渠道（1 分钟）

左侧进入 **渠道**，点右上角 **「＋ 新建渠道」**，按下图填写：

![新建渠道：填 ID、选 webhook 插件、填显示名称与推送地址](/shots/quickstart/channel-dialog.jpg)

| 字段 | 填什么 |
|---|---|
| **ID** | `ch-demo`（小写字母开头，可含数字与连字符） |
| **插件（provider）** | 选 `webhook`——官方 HTTP Webhook 插件，把消息以 JSON POST 到任意地址 |
| **显示名称** | `演示渠道` |
| **推送地址** | 你的接收地址；截图里是本地演示接收端 `http://127.0.0.1:18082/hook`，请换成你自己的 HTTP 地址 |
| HTTP 方法 | 保持默认 `POST` |

其余字段（鉴权头值、附加请求头、超时、默认接收方）都可以留空。

填完点对话框底部的 **「保存并试发」**：Herald 会立刻向这个地址发一条样例消息，并把脱敏后的请求/响应展示在对话框里；看到 **试发成功**，说明渠道可用。然后点「取消」关闭对话框，渠道会出现在列表里。

::: tip 换成真实渠道
想接钉钉群机器人、飞书、企业微信、邮件或短信，在「插件」里选对应插件即可——下面的配置表单会按插件自动生成（Webhook 地址、SMTP 服务器、密钥等各填各的）。详见[官方渠道清单](/plugins/official)。
:::

## 第 5 步：创建路由（1 分钟）

左侧进入 **路由**，点 **「新建路由」**，按下图填写：

![新建路由：ID r-demo、勾选演示渠道、投递模式默认广播](/shots/quickstart/route-dialog.jpg)

| 字段 | 填什么 |
|---|---|
| **ID** | `r-demo` |
| **名称** | `演示路由` |
| **绑定渠道** | 勾选上一步建好的 **演示渠道（ch-demo）** |
| **投递模式** | 保持默认 **广播（fanout）**：绑定几个渠道就都发一份 |

点 **「保存」**。路由保存后会自动生成等价的投递流程图（列表里显示"工作流 · 1 节点"），以后想加条件、循环、延迟，点「编排工作流」就能继续编辑。

## 第 6 步：发一条通知（30 秒）

左侧进入 **发通知**：

![发通知：选 r-demo 路由、幂等键 demo-1、payload 填 JSON](/shots/quickstart/notify-form.jpg)

| 字段 | 填什么 |
|---|---|
| **路由** | 选 `r-demo（演示路由）` |
| **消息格式** | 保持 `text` |
| **idempotency_key** | `demo-1`（可选；同一个键重复提交不会重复发） |
| **payload** | 改成 `{"title":"hello Herald","content":"第一条通知"}`（保持合法 JSON 对象） |

点 **「真实发送」**。

## 第 7 步：看投递结果（30 秒）

发送后，页面下方会自动加载这条消息的明细：

![消息明细：状态 sent，投递（1）里 ch-demo succeeded](/shots/quickstart/notify-result.jpg)

- 顶部胶囊给出 `message_id` 与状态：`sent` 表示所有投递成功；
- **投递（1）** 表格每个渠道一行，能看到状态 `succeeded`、尝试次数、`external_id`、错误与每次尝试的日志；
- 如果对端不可达，这里会显示失败原因，后台自动按退避重试，超过次数后进死信可重放。

> 「真实发送」返回成功只代表消息已入队；投递是异步的，结果以这里的明细为准。也可以随时到左侧 **消息历史** 查看之前的消息。

## 接下来：用代码发送

界面跑通之后，业务系统就可以调用了。快速开始里建好的路由 `r-demo` 直接可用——到[调用 API 发送消息](/guide/sending)复制 **Java（`java Notify.java` 单文件直接运行）**、JavaScript、Go、Python 或 curl 示例，只需设置一个 `TOKEN` 环境变量即可运行。

| 想做的事 | 去哪 |
|---|---|
| Java / JS / Go / Python / curl 复制即用示例、全部字段与返回值 | [调用 API 发送消息](/guide/sending) |
| 配真实渠道（钉钉/飞书/邮件/短信） | [接入一个渠道](/tutorials/channels) |
| 失败自动改发其他渠道、夜间免打扰 | [路由与投递策略](/tutorials/routing) |
| 按优先级分流、循环、定时 | [写出第一个工作流](/tutorials/workflow-basics) |

## 卡住了

| 现象 | 原因与处理 |
|---|---|
| 启动报 `db.dsn` 缺失 | 没找到配置文件：确认在解压目录里启动了 `herald`，或 `--config` 指绝对路径 |
| 启动报连接数据库失败 | 库没建、密码/端口不对，或 DSN 里的库名写错 |
| `herald -version` 不是内部或外部命令 | 不在解压目录里，或用了 `herald` 而不是 `.\herald.exe` |
| 登录提示改密 | 首次登录必须改密，按页面提示操作后用新密码重新登录 |
| 新建渠道时插件下拉是空的 | 插件目录不对：需要从解压目录启动，保证 `./plugins` 在那里 |
| 试发失败 / 投递 `dead` | 看对话框或消息明细里的错误原因（对端地址不对、不可达、鉴权失败等） |
| 发通知时没有路由可选 | 先回「路由」页建一条路由（第 5 步），或刷新页面 |
