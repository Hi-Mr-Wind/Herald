---
title: 调用 API 发送消息
description: 发送一条通知的完整指南：全部字段的带注释示例、返回值示例，以及 Java / JavaScript / Go / Python / curl 五种复制即用的客户端代码。
---

# 调用 API 发送消息

> 业务系统对接 Herald 只需要记住两件事：`POST /v1/notify` 发消息，`GET /v1/messages/{id}` 查结果。
> 这一页给出**全部字段的带注释示例**、**每种返回值的含义**，以及 Java（优先）、JavaScript、Go、Python、curl 五种**复制即用**的完整客户端代码。

## 端点与鉴权

```text
POST {BASE}/v1/notify
Authorization: Bearer <token>        # 会话 token 或 API Key
Content-Type: application/json
Idempotency-Key: <业务唯一键>          # 可选，与 body 里的 idempotency_key 等价
```

先拿 token（控制台账号或 API Key，见[接入概览](/api/#鉴权)）。下面的 `123456` 是初始密码；如果你已在控制台里改过密码，换成新密码：

```bash
BASE=http://127.0.0.1:8080
TOKEN=$(curl -sS -X POST "$BASE/v1/auth/login" \
  -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
```

## 最小可用请求

```bash
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"route_id":"r-demo","payload":{"title":"hello","content":"world"}}'
```

```json
{ "message_id": "msg_01J…", "status": "queued", "created": true }
```

三行就够了。下面从"每个字段能干什么"讲到"每种返回值意味着什么"。

## 全部字段（带注释）

把这段保存为 `notify.json`，删掉用不上的行就是你的请求体。

```jsonc
{
  // ── 必填 ──────────────────────────────────────────────
  "route_id": "ops-alert",              // 路由 ID：决定发给谁、走什么策略/工作流

  // ── 幂等（强烈建议）────────────────────────────────────
  "app_id": "billing",                  // 幂等作用域，缺省 "_"；多业务方各自传，互不干扰
  "idempotency_key": "order-1001",      // 同一 (app_id, key) 重复提交：返回原消息，不重复发

  // ── 消息内容 ──────────────────────────────────────────
  "format": "markdown",                 // text(默认) | markdown | card | custom
  "payload": {
    "title": "支付超时率异常",           // 短标题，短信/QQ 只剩它和 content
    "content": "支付超时率 5.2%，请关注", // 纯文本正文，所有降级的最终兜底
    "markdown": "**5.2%** 超时，持续 3 分钟。", // 富文本正文（format=markdown 时生效）
    "card": {                           // 图文装饰：图片 + 按钮
      "image": "https://example.com/chart.png",
      "link": "https://grafana.example.com/d/abc",
      "link_text": "打开看板"
    },
    "extras": {                         // 渠道私有富数据，按插件 id 分桶，换渠道不影响主结构
      "dingtalk-robot": { "buttons": [{ "title": "认领", "url": "https://ops.example.com/t/1" }] }
    }
  },

  // ── 接收方 ────────────────────────────────────────────
  "targets": [                          // 不传则用渠道配置的 default_target
    { "kind": "phone", "id": "13800000000" },
    { "kind": "email", "id": "ops@example.com" }
  ],

  // ── 附件（只传引用，不传二进制）──────────────────────────
  "attachments": [
    { "type": "image", "url": "https://push.example.com/v1/assets/ast_3fa2", "name": "lag.png" }
  ],

  // ── 投递控制 ──────────────────────────────────────────
  "priority": "urgent",                 // low | normal(默认) | high | urgent
  "ttl": "2h",                          // 过期未投递的任务按失败落账（Go 时长）
  "schedule_at": "2026-12-01T09:00:00+08:00", // 定时发送；与策略 delay/quiet_hours 取较晚者

  // ── 模板/策略变量（字符串键值对）──────────────────────────
  "variables": { "env": "prod", "team": "payments" }, // 供 conditional 表达式、dedup_key_expr、模板使用
  "params": { "region": "cn-north" },   // 工作流入参：覆盖同名 payload 派生值，再补 spec.params 默认值
  "metadata": { "ticket": "OPS-42" },   // 追踪/计费标签，不参与渲染，原样存档

  // ── 结果回调 ──────────────────────────────────────────
  "callback_url": "https://billing.example.com/hooks/herald", // 每条投递到终态时 POST
  "callback_events": ["delivery.succeeded", "delivery.dead"], // 缺省订阅全部；也可传 ["all"]

  // ── 聚合降噪（可选，仅策略路由）───────────────────────────
  "digest": {
    "window": "5m",                     // 窗口：>0 且 ≤1h，缺省 5m
    "key": "payload.alert_name",        // 分组表达式；空 = 按路由分组
    "template": "「{{.key}}」5 分钟 {{.count}} 条：{{.summary}}" // 摘要文案（Go 模板）
  },

  // ── 预演 ──────────────────────────────────────────────
  "dry_run": false                      // true = 只预演、零写入，返回将投递的渠道与备注
}
```

::: warning 字段冲突规则
- `dry_run: true` 时不写库、不发送、不占用去重键；
- `digest` 与工作流路由互斥（工作流路由传 `digest` 返回 400）；
- `schedule_at` / 策略 `delay` / `quiet_hours` 三者取**最晚**的时刻生效；
- `ttl` 从消息创建时刻算起，过期后投递按**不可重试失败**落账。
:::

## 返回值：五种情况

### 1. 新消息入队（202）

```jsonc
{
  "message_id": "msg_01J9Z…", // 后续查回执、重放都用它
  "status": "queued",         // 初始状态；终态由投递推进
  "created": true             // true = 本次真的创建了新消息
}
```

### 2. 幂等键命中（200）

```jsonc
{
  "message_id": "msg_01J9Z…", // 与首次相同
  "created": false            // 没有创建新消息，也没有新投递
}
```

### 3. 策略去重窗口命中（200）

```jsonc
{
  "message_id": "msg_01J9Y…", // 窗口内首条消息的 ID
  "created": false,
  "deduped": true             // 被路由的 dedup_window 判定为重复
}
```

### 4. 干跑预演（200，零写入）

```jsonc
{
  "dry_run": true,
  "preview": {
    "route_id": "r-demo",
    "strategy_type": "failover",         // 策略类型；工作流路由为 workflow: true
    "workflow": false,
    "channels": [                        // 将要投递的渠道与接收方
      { "id": "ch-sms", "provider_id": "sms-generic", "target": "13800000000" },
      { "id": "ch-mail", "provider_id": "email", "target": "ops@example.com" }
    ],
    "scheduled_at": "2026-12-01T09:00:00+08:00",
    "notes": [
      "去重窗口 5m0s（同键窗口内只放行首条，dry-run 不占用去重键）",
      "TTL 2h0m0s：到期未投递的任务按失败落账"
    ]
  }
}
```

### 5. 校验失败（400）

```jsonc
{ "error": "route_id 必填" } // 也可能：路由不存在 / 已禁用 / 未绑渠道 / 插件未安装 / 字段非法
```

4xx **不要重试**（改请求）；5xx 与连接错误按指数退避重试，且**沿用同一个幂等键**。详见[错误与重试](/api/errors)。

## 多语言客户端（复制即用）

下面五段都是**自包含可运行**的完整示例，用的是快速开始里建好的 `r-demo` 路由：

- 默认 `BASE=http://127.0.0.1:8080`，默认 `ROUTE_ID=r-demo`，都可用环境变量覆盖；
- 只需要设置环境变量 `TOKEN`（登录拿到的会话 token，或控制台签发的 API Key）；
- 点代码块右上角的复制按钮，粘贴保存对应文件名即可运行；
- 返回 `202` 表示已入队，响应体里的 `message_id` 用来查回执。生产接入请自行加上超时、重试（**沿用同一个幂等键**）与凭据管理，见[错误与重试](/api/errors)。

| 语言 | 保存为 | 运行命令 | 依赖 |
|---|---|---|---|
| Java 11+ | `Notify.java` | `java Notify.java` | 无（官方 `java.net.http`） |
| JavaScript | `notify.mjs` | `node notify.mjs` | Node 18+（内置 `fetch`） |
| Go | `notify.go` | `go run notify.go` | Go 1.18+ |
| Python | `notify.py` | `python notify.py` | Python 3.7+ 标准库 |
| curl | — | 直接粘贴 | curl |

### Java（Java 11+，单文件，零依赖）

保存为 `Notify.java`（UTF-8），设置 `TOKEN` 后运行：

```bash
export TOKEN="你的 token"     # Windows PowerShell: $env:TOKEN = "你的 token"
java Notify.java
```

```java
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;

public class Notify {
    public static void main(String[] args) throws Exception {
        String base = env("BASE", "http://127.0.0.1:8080");
        String token = env("TOKEN", "");
        if (token.isEmpty()) {
            throw new IllegalStateException("请先设置环境变量 TOKEN");
        }

        // 请求体：字段说明见本页「全部字段」，按业务替换即可
        String body = "{"
            + "\"route_id\":\"" + env("ROUTE_ID", "r-demo") + "\","
            + "\"idempotency_key\":\"java-demo-1\","   // 同一次业务重试请保持不变
            + "\"priority\":\"high\","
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

        System.out.println("HTTP " + resp.statusCode()); // 202=已入队；200=幂等命中/预演
        System.out.println(resp.body());                 // {"message_id":"msg_…",...}
    }

    static String env(String key, String def) {
        String v = System.getenv(key);
        return (v == null || v.isBlank()) ? def : v;
    }
}
```

### JavaScript（Node 18+，无需安装依赖）

保存为 `notify.mjs`，设置 `TOKEN` 后运行 `node notify.mjs`：

```javascript
// notify.mjs —— 运行：TOKEN=你的token node notify.mjs
const base = process.env.BASE || 'http://127.0.0.1:8080';
const token = process.env.TOKEN;
if (!token) throw new Error('请先设置环境变量 TOKEN');

const res = await fetch(`${base}/v1/notify`, {
  method: 'POST',
  headers: {
    Authorization: `Bearer ${token}`,
    'Content-Type': 'application/json',
  },
  body: JSON.stringify({
    route_id: process.env.ROUTE_ID || 'r-demo',
    idempotency_key: 'js-demo-1', // 同一次业务重试请保持不变
    priority: 'high',
    payload: { title: 'hello from JavaScript', content: 'first notification' },
  }),
});

console.log('HTTP', res.status, await res.text()); // 202=已入队；200=幂等命中/预演
```

::: tip 浏览器里调用
同一段 `fetch` 代码在浏览器也能用，但你的页面与 Herald 不同源时需要处理 CORS；生产环境建议由自己的服务端调用，别把 token 放进前端。
:::

### Go（标准库，无需第三方包）

保存为 `notify.go`，设置 `TOKEN` 后运行 `go run notify.go`：

```go
// notify.go —— 运行：TOKEN=你的token go run notify.go
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	token := os.Getenv("TOKEN")
	if token == "" {
		fmt.Fprintln(os.Stderr, "请先设置环境变量 TOKEN")
		os.Exit(1)
	}

	body, _ := json.Marshal(map[string]any{
		"route_id":        env("ROUTE_ID", "r-demo"),
		"idempotency_key": "go-demo-1", // 同一次业务重试请保持不变
		"priority":        "high",
		"payload":         map[string]any{"title": "hello from Go", "content": "first notification"},
	})

	req, _ := http.NewRequest(http.MethodPost, env("BASE", "http://127.0.0.1:8080")+"/v1/notify", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "请求失败:", err)
		os.Exit(1)
	}
	defer resp.Body.Close()

	out, _ := io.ReadAll(resp.Body)
	fmt.Println("HTTP", resp.StatusCode) // 202=已入队；200=幂等命中/预演
	fmt.Println(string(out))             // {"message_id":"msg_…",...}
}
```

### Python（只用标准库）

保存为 `notify.py`，设置 `TOKEN` 后运行 `python notify.py`：

```python
# notify.py —— 运行：TOKEN=你的token python notify.py
import json
import os
import urllib.error
import urllib.request

base = os.environ.get("BASE", "http://127.0.0.1:8080")
token = os.environ.get("TOKEN", "")
if not token:
    raise SystemExit("请先设置环境变量 TOKEN")

payload = {
    "route_id": os.environ.get("ROUTE_ID", "r-demo"),
    "idempotency_key": "py-demo-1",  # 同一次业务重试请保持不变
    "priority": "high",
    "payload": {"title": "hello from Python", "content": "first notification"},
}

req = urllib.request.Request(
    f"{base}/v1/notify",
    data=json.dumps(payload).encode("utf-8"),
    method="POST",
    headers={
        "Authorization": f"Bearer {token}",
        "Content-Type": "application/json",
        "Idempotency-Key": payload["idempotency_key"],
    },
)
try:
    with urllib.request.urlopen(req, timeout=10) as resp:
        print("HTTP", resp.status, resp.read().decode("utf-8"))
except urllib.error.HTTPError as e:
    print("HTTP", e.code, e.read().decode("utf-8"))
```

### curl

```bash
export TOKEN="你的 token"          # PowerShell: $env:TOKEN = "你的 token"
export BASE="http://127.0.0.1:8080"
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -H "Idempotency-Key: curl-demo-1" \
  -d '{"route_id":"r-demo","priority":"high",
       "payload":{"title":"hello from curl","content":"first notification"}}'
```

## 发完之后：确认送达

`202` 只是"已入队"。确认送达有三条路：

```bash
# 1) 主动查（排障首选，能看到每次尝试）
curl -sS "$BASE/v1/messages/msg_01J…" -H "Authorization: Bearer $TOKEN"
```

```jsonc
{
  "id": "msg_01J…",
  "status": "partially_sent",   // queued | sending | sent | partially_sent | failed
  "deliveries": [
    { "id": "out_…", "channel_id": "ch-sms", "provider_id": "sms-generic",
      "status": "succeeded", "attempts": 1, "external_id": "sms-8891", "last_error": "" },
    { "id": "out_…", "channel_id": "ch-mail", "provider_id": "email",
      "status": "dead", "attempts": 5, "last_error": "535 authentication failed" }
  ]
}
```

2. **配 `callback_url`**：每条投递到终态时 POST 一次，带 `delivery.succeeded` / `delivery.dead` 事件与完整重试轨迹；
3. **控制台** `/#/runs` 或 `/#/history` 直接看。

## 批量发送

```bash
curl -sS -X POST "$BASE/v1/notify/batch" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"messages":[
    {"route_id":"r-demo","payload":{"title":"A"}},
    {"route_id":"r-demo","idempotency_key":"job-42","payload":{"title":"B"}}
  ]}'
```

```jsonc
{
  "results": [
    { "index": 0, "message_id": "msg_…", "created": true,  "deduped": false, "error": null },
    { "index": 1, "message_id": "msg_…", "created": true,  "deduped": false, "error": null }
  ]
}
```

批量接口逐条独立：某一条失败（比如 `route_id` 缺失）只影响该条的 `error`，不会整批回滚。

## 常见错误与处理

| 现象 | 原因 | 处理 |
|---|---|---|
| `400 route_id 必填` | 请求体缺路由 | 补 `route_id` |
| `400 路由 xxx 不存在` / 已禁用 | 路由 ID 错，或 `enabled=false` | `GET /v1/admin/routes` 核对 |
| `400 策略未选中渠道` | conditional 全假且没配 `default_channels` | 补兜底渠道 |
| `400 插件 xxx 未安装` | 渠道引用的插件被卸载 | 装回插件或换渠道 |
| 返回 `created:false` 且没有 `deduped` | 幂等键命中 | 正常行为，复用返回的 `message_id` |
| 投递 `dead` | 对端持续失败或不可重试错误 | 修渠道后 `POST /v1/messages/{id}/replay` |
| 消息一直 `waiting` | 命中了 `quiet_hours` 或 `digest` 窗口 | 看策略配置，或等窗口结束 |

## 下一步

- 字段如何被渠道渲染：[消息格式规范](/reference/message-format)
- 多渠道、备选链、灰度：[路由与投递策略](/tutorials/routing)
- 异步运行的完整生命周期：[可靠投递模型](/architecture/delivery)
- 错误码全表与重试策略：[错误与重试](/api/errors)
