# qq-bot 插件

QQ 机器人官方 API v2 推送（官方，`runtime: script-js`）：向 QQ 群（group_openid）
发送文本主动消息。

- 模式：`outbound`；能力：`text`
- 权限：`http`、`render`；出站白名单 `hosts: ["api.bot.qq.com"]`
  （测试可用 `api_base` 指向本地，但出厂白名单只放行官方域名）
- 超时上限：5000 ms

## 配置字段

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `app_id` | string | 是 | 机器人应用 app_id |
| `client_secret` | string（x-secret） | 是 | 机器人应用 client_secret，换取 access_token 用 |
| `access_token` | string（x-secret） | 否 | 直接给 token 则跳过换取 |
| `api_base` | string | 否 | API 基地址，默认 `https://api.bot.qq.com` |

## payload 约定（回退链）

| 字段 | 说明 |
|---|---|
| `payload.content` | 消息正文（优先） |
| `payload.title` | `content` 缺失或为空时回退为正文 |
| 二者皆缺 | 正文取 `通知` |
| 目标 | `msg.target` = 群的 group_openid |

## 消息格式支持

| 字段 | 渲染结果 |
|---|---|
| `title` | 进正文回退链 |
| `content` | 消息正文（兜底字段，永远存在） |
| `markdown` / `card` / `attachments` | 提纯忽略 |

降级：仅纯文本（markdown/card/attachments 提纯忽略，只发 content/title）。

## 请求流程（官方 API v2）

1. **换取 token**（配置了 `access_token` 则跳过）：
   `POST {api_base}/app/getAppAccessToken`，
   body `{"appId": <app_id>, "clientSecret": <client_secret>}`；
   成功体 `{"access_token": "...", "expires_in": 7200}`。
   注意：**业务失败 HTTP 仍 200，错误在 body 的 `code` 字段**
   （如 100016 = appid/secret 错）；有效期内重复换取返回相同 token，无需缓存。
2. **发送群消息**：`POST {api_base}/v2/groups/{group_openid}/messages`，
   header `Authorization: QQBot {token}`，
   body `{"msg_type": 0, "content": "<内容>"}`。
3. 成功体 `{"id": "...", "timestamp": "..."}` → `external_id` 取 `id`；
   失败体 `{"err_code": ..., "message": "..."}`（如 40034100=主动消息超频、
   40054003=机器人不在群）。

判定：`status == 429 || status >= 500 || err_code == 40034100` → 可重试失败；
其余业务错误（含换取 token 的 code 非 0）→ 不可重试，error 带 err_code/code 与 message。

## 使用注意

- **主动消息频控**：官方对主动消息有 **60 次/分钟（60/qpm）** 频控，
  超频返回 `err_code=40034100`（本插件按可重试处理，重试次数与间隔由引擎决定）。
- **被动回复暂未支持**：基于 `msg_id` 的被动回复（回复接口）尚未支持，
  仅支持主动消息；被动回复窗口与频控规则与主动消息不同。
- **机器人不在群**：`err_code=40054003` 表示机器人不在目标群，不可重试，
  需先把机器人加进群。
- **出站白名单**：`hosts: ["api.bot.qq.com"]`，只放行官方 API 域名；
  自建测试环境可配置 `api_base` 指向本地假服务，但宿主白名单同样生效
  （需在部署侧放宽或用测试副本）。
- **token**：`access_token` 直配时跳过换取；未配置时每次发送都换取
  （有效期内返回相同 token，无需缓存）。
