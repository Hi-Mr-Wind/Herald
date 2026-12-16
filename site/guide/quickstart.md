---
title: 5 分钟快速开始
description: 不用装 Go，不用编译：下载构建好的 Herald 二进制，连上数据库，5 分钟内用 Java 或 curl 发出第一条通知并查到结果。
---

# 5 分钟快速开始

> **不用装 Go，不用编译。** 下载一个构建好的二进制，连上数据库，5 分钟内发出第一条通知。
> 这一页只走最短路径；全部字段、五种语言客户端与回调见[调用 API 发送消息](/guide/sending)。

## 开始之前

你只需要准备两样东西：

| 需要 | 说明 |
|---|---|
| **一个数据库** | PostgreSQL 9.5+ 或 MySQL ≥ 8.0，建好一个空库 `herald` |
| 一个能收 HTTP 请求的地址（可选） | 用来验证 webhook 渠道；没有也行——消息会显示投递失败并重试，同样能看到结果 |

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

- 控制台：<http://127.0.0.1:8080>
- 初始账号：`admin / 123456`（**首次登录强制改密**）

::: tip 不想写配置文件？
环境变量同样能跑：`HERALD_DB_DRIVER=postgres HERALD_DB_DSN='postgres://…' ./herald`（配置文件优先级更高）。
:::

## 第 3 步：拿 token，建渠道和路由（1 分钟）

Linux / macOS / Git Bash：

```bash
BASE=http://127.0.0.1:8080

# 用管理员账号换一个会话 token
TOKEN=$(curl -sS -X POST "$BASE/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
export TOKEN      # 后面的 Java / JS / Go 示例都读这个环境变量
echo "$TOKEN"
```

若返回了 `must_change_password: true`，先改密，再用新密码重新执行上面的登录命令拿 token：

```bash
curl -sS -X POST "$BASE/v1/auth/change-password" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"old_password":"123456","new_password":"your-new-password"}'
```

建一个渠道（官方 `webhook` 插件，把消息 POST 到任意 HTTP 端点）和一条路由：

```bash
# 渠道：endpoint 换成你自己的接收地址
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"ch-demo","provider_id":"webhook","name":"演示渠道",
       "config":{"endpoint":"https://example.com/hook"}}'

# 路由：默认 fanout，把消息发给上面这个渠道
curl -sS -X POST "$BASE/v1/admin/routes" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"r-demo","name":"演示路由","channel_ids":["ch-demo"]}'
```

::: details Windows 纯 PowerShell 版（PowerShell 7）
把上面的 bash 等价替换为下面几行即可（`curl` 写法在 Git Bash / WSL 里同样可用）：

```powershell
$BASE = "http://127.0.0.1:8080"
$login = Invoke-RestMethod -Method Post -Uri "$BASE/v1/auth/login" `
  -ContentType 'application/json' -Body '{"username":"admin","password":"123456"}'
$TOKEN = $login.token
$env:TOKEN = $TOKEN        # 供后面的 Java / JS / Go 示例读取
$H = @{ Authorization = "Bearer $TOKEN" }

Invoke-RestMethod -Method Post -Uri "$BASE/v1/admin/channels" -Headers $H `
  -ContentType 'application/json' `
  -Body '{"id":"ch-demo","provider_id":"webhook","name":"demo channel","config":{"endpoint":"https://example.com/hook"}}'

Invoke-RestMethod -Method Post -Uri "$BASE/v1/admin/routes" -Headers $H `
  -ContentType 'application/json' `
  -Body '{"id":"r-demo","name":"demo route","channel_ids":["ch-demo"]}'
```
:::

## 第 4 步：发第一条通知（1 分钟）

下面的示例都默认：`BASE=http://127.0.0.1:8080`、`ROUTE_ID=r-demo`、token 读环境变量 `TOKEN`。
**点代码块右上角的复制按钮，整段粘贴即可运行**——先用 Java，或者用你顺手的语言。

### Java（Java 11+，单文件，零依赖）

复制整段保存为 `Notify.java`（UTF-8），然后运行 `java Notify.java`：

```java
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;

public class Notify {
    public static void main(String[] args) throws Exception {
        String base = System.getenv().getOrDefault("BASE", "http://127.0.0.1:8080");
        String token = System.getenv("TOKEN");
        if (token == null || token.isBlank()) {
            throw new IllegalStateException("请先设置环境变量 TOKEN");
        }

        String body = "{"
            + "\"route_id\":\"" + System.getenv().getOrDefault("ROUTE_ID", "r-demo") + "\","
            + "\"idempotency_key\":\"java-demo-1\","
            + "\"payload\":{\"title\":\"hello from Java\",\"content\":\"first notification\"}"
            + "}";

        HttpRequest req = HttpRequest.newBuilder()
            .uri(URI.create(base + "/v1/notify"))
            .timeout(Duration.ofSeconds(10))
            .header("Authorization", "Bearer " + token)
            .header("Content-Type", "application/json")
            .POST(HttpRequest.BodyPublishers.ofString(body))
            .build();

        HttpResponse<String> resp = HttpClient.newHttpClient()
            .send(req, HttpResponse.BodyHandlers.ofString());
        System.out.println("HTTP " + resp.statusCode());
        System.out.println(resp.body());
    }
}
```

```bash
java Notify.java
```

```text
HTTP 202
{"message_id":"msg_01J…","status":"queued","created":true}
```

::: tip Windows 上设置 TOKEN
PowerShell：`$env:TOKEN = "刚才拿到的 token"`；cmd：`set TOKEN=刚才拿到的 token`。
:::

### 或者用 curl

```bash
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-demo","idempotency_key":"demo-1",
       "payload":{"title":"hello Herald","content":"第一条通知"}}'
```

**`202` 只代表已经可靠入队，不代表对方已收到。** 下一节查它到底发出去了没有。

## 第 5 步：查它到底发出去了没有（30 秒）

```bash
curl -sS "$BASE/v1/messages/msg_01J…" -H "Authorization: Bearer $TOKEN"
```

把 `msg_01J…` 换成上一步返回的 `message_id`。重点看 `deliveries`：每个渠道一条，带 `status`、`attempts`、`last_error`、`external_id`。投递成功是 `succeeded`；失败会显示原因并按退避重试。

也可以在控制台 `/#/runs` 页面点开这条消息看同样的内容。

## 就这些

你已经跑通了最小闭环。接下来按需要深入：

| 想做的事 | 去哪 |
|---|---|
| Java / JavaScript / Go / Python / curl 完整客户端、全部字段、返回值、幂等、回调 | [调用 API 发送消息](/guide/sending) |
| 配真实渠道（钉钉/飞书/邮件/短信） | [接入一个渠道](/tutorials/channels) |
| 失败自动改发其他渠道、夜间免打扰 | [路由与投递策略](/tutorials/routing) |
| 按优先级分流、循环、定时 | [写出第一个工作流](/tutorials/workflow-basics) |

## 卡住了

| 现象 | 原因与处理 |
|---|---|
| 启动报 `db.dsn` 缺失 | 没找到配置文件：确认在解压目录里启动了 `herald`，或 `--config` 指绝对路径 |
| 启动报连接数据库失败 | 库没建、密码/端口不对，或 DSN 里的库名写错 |
| `herald -version` 不是内部或外部命令 | 不在解压目录里，或用了 `herald` 而不是 `.\herald.exe` |
| 登录返回 `must_change_password` 错误 | 初始密码未改，先调 `change-password` 再用新密码登录 |
| `notify` 返回 `路由不存在` | 路由 ID 拼错或路由被禁用（`GET /v1/admin/routes` 核对） |
| 投递一直 `pending` / `dead` | 对端不可达：`deliveries[].last_error` 有原因，失败会按退避重试 |
| 渠道列表是空的 | 插件目录不对：需要从解压目录启动，保证 `./plugins` 在那里 |
