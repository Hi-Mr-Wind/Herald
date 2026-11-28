---
title: 错误与重试
description: 统一错误体、状态码语义、常见 400 文案、幂等与安全重试姿势，以及投递侧失败与发送侧失败的区别。
---

# 错误与重试

> 接 Herald 只有两件事容易做错：**什么错误该重试**，以及**重试时怎么不重复发消息**。这一页把两件事说清楚。

## 统一错误体

所有非 2xx 响应都是这个形状：

```json
{ "error": "人类可读的错误原因" }
```

没有嵌套的错误码字段。需要机器判断时，用 HTTP 状态码 + `error` 文案前缀。

## 状态码语义

| 码 | 含义 | 典型触发 | 该重试吗 |
|---|---|---|---|
| `200` | 成功（查询 / 更新 / 幂等命中 / dry_run） | — | — |
| `201` | 创建成功 | 渠道 / 路由 / API Key / 插件 / 市场源 | — |
| `202` | 已入队 | `POST /v1/notify` 新消息 | — |
| `204` | 删除成功 | — | — |
| `400` | 请求错误 | JSON 非法、字段校验失败、路由不存在/禁用/缺渠道/缺插件、工作流校验失败、干跑失败 | **不要**（改请求） |
| `401` | 鉴权失败 | Bearer 缺失 / 无效 / 过期 / 吊销 | 刷新凭据后一次 |
| `404` | 记录不存在 | 消息 / 渠道 / 路由 / 运行 / 市场源 / API Key | **不要** |
| `409` | 冲突 | ID 重复、渠道仍被路由引用、插件被渠道引用、插件版本冲突 | **不要** |
| `429` | 登录尝试过于频繁 | 仅 `/v1/auth/login`（限流先于校验） | 等 `Retry-After` 秒 |
| `500` | 内部错误 | 存储或系统错误 | 指数退避重试 |
| `503` | 服务不可用 | `/mcp` 在设置里被禁用 | **不要**（功能被关） |

::: tip 429 只出现在登录
业务接口不做请求级限流；投递侧的限流是**渠道级**的，它不会返回给你的 HTTP 调用，而是让消息稍后重试（见下文）。
:::

## 常见 400 文案

这些文案来自实现，**可能随版本演进**，只作为排障参考：

| 文案 | 场景 |
|---|---|
| `route_id 必填` | 发送时没传路由 |
| `format 只能是 text/markdown/card/custom` | `format` 写错 |
| `priority 只能是 low/normal/high/urgent` | 优先级写错 |
| `ttl 不是合法的 duration（如 1h、30m）` | TTL 格式错 |
| `callback_events 含非法事件 ...` | 回调事件名错 |
| `路由 xxx 不存在` / 已禁用 / 未绑渠道 | 路由状态不对 |
| `策略引用了未绑定的渠道 xxx` | 策略里的渠道不在 `channel_ids` |
| `工作流校验失败: ...` | DSL 结构/边标签/表达式问题，见[运维与调试](/workflow/debugging) |
| `该路由没有工作流定义，无法干跑` | 对普通路由调 dry-run |
| `新密码至少 6 位` / `旧密码错误` | 改密 |
| `资产 id 格式非法` | 附件 id 写错 |

## 幂等：重试的前提

`POST /v1/notify` 的幂等键有两种传法，**等价，body 优先**：

```bash
# 请求头
curl -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Idempotency-Key: order-1001" \
  -H "Content-Type: application/json" \
  -d '{"route_id":"r-order","app_id":"billing","payload":{"order_id":"1001"}}'
```

作用域是 `(app_id, idempotency_key)`：

- 命中已有消息 → **不产生新消息、不产生新投递**，返回 `200` + 同一 `message_id`、`created: false`；
- 未传 `app_id` 时作用域是 `"_"`；多业务方共用平台时各自传 `app_id`，同键互不干扰；
- 幂等键应该是**业务侧可重放的稳定值**（订单号、事件 ID），不要用随机数。

::: warning 幂等 ≠ 去重窗口
路由策略的 `dedup_window` 是内容级去重（窗口内同键只放行首条，返回 `deduped: true`）；幂等键是请求级去重。两者可以叠加。
:::

## 安全的客户端重试

```go
func notify(ctx context.Context, c *http.Client, url, token string, body []byte) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", idemKey) // 每次重试用同一个键

		resp, err := c.Do(req)
		if err != nil {
			lastErr = err
		} else {
			switch resp.StatusCode {
			case http.StatusAccepted, http.StatusOK, http.StatusCreated:
				return resp, nil
			case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				resp.Body.Close()
				lastErr = fmt.Errorf("transient status %d", resp.StatusCode)
			default:
				return resp, nil // 4xx：交给调用方处理，不重试
			}
		}
		time.Sleep(time.Duration(1<<attempt) * 200 * time.Millisecond)
	}
	return nil, lastErr
}
```

要点：

1. **同一个幂等键贯穿所有重试**——否则重试会变成重复发送；
2. 只对连接错误、5xx、429 重试；4xx 改了再发；
3. 尊重 `Retry-After`（登录 429 会带这个头）；
4. 设置总超时，避免请求堆积。

## 两种"失败"不要混

| | 发送侧失败 | 投递侧失败 |
|---|---|---|
| 谁发现 | 你的 HTTP 客户端 | worker |
| 表现 | 4xx/5xx 响应、连接错误 | 消息 `partially_sent`/`failed`、`deliveries[].status=dead` |
| 处理 | 修请求或重试 | 修渠道 → `POST /v1/messages/{id}/replay` |
| 看哪里 | 响应体 | `GET /v1/messages/{id}`、`GET /v1/admin/dead-letters` |

投递侧失败又分两类，由插件声明 `retryable`：

- **可重试**（网络超时、对端 5xx）：自动进重试队列，指数退避；
- **不可重试**（参数错误、被拉黑、token 失效）：直接进死信，重试没有意义。

## 死信与重放

```bash
# 看死信
curl -H "Authorization: Bearer $TOKEN" "$BASE/v1/admin/dead-letters"

# 重放整条消息（不是单条投递）
curl -X POST -H "Authorization: Bearer $TOKEN" "$BASE/v1/messages/msg_01J.../replay"
```

重放会把该消息下所有死信投递重新入队，并同样留痕。修好渠道（换 token、改 endpoint）之后再重放，否则只是再死一次。

## 回调也会失败

`callback_url` 回调失败**不影响投递语义**：它自身最多尝试 3 次（2s 起、30s 封顶），失败只记日志。所以：

- 回调是"通知你结果"的旁路，不是可靠投递通道；
- 关键对账请主动查 `GET /v1/messages/{id}`，或对回调做幂等去重（同一 `delivery_id` 可能重复到达）。

## 下一步

- 状态机与重试参数：[可靠投递模型](/architecture/delivery)
- 干跑与运行记录：[运维与调试](/workflow/debugging)
- 端点细节：[完整 API 参考](/api/reference)
