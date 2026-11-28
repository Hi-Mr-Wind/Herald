# email 插件

SMTP 邮件推送（官方，`runtime: script-js`）：通过 SMTP 服务器向接收方邮箱发送通知邮件，
富消息生成 HTML 正文 + text/plain 回退（消息格式见 `docs/message-format.md`）。

- 模式：`outbound`；能力：`text`、`markdown`、`attachment`
- 权限：`smtp`、`render`（不引入 http/crypto）
- 超时上限：15000 ms

## 配置字段

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `host` | string | 是 | SMTP 服务器地址 |
| `port` | number | 是 | SMTP 端口：465 隐式 TLS，587/25 明文 + STARTTLS |
| `username` | string | 否 | SMTP 认证用户名（PLAIN），留空不认证 |
| `password` | string（x-secret） | 否 | SMTP 认证密码 |
| `from` | string | 是 | 发件人地址 |
| `tls` | string | 否 | auto / none / starttls / tls，默认 auto（按端口推断） |

## payload 约定（回退链）

| 字段 | 说明 |
|---|---|
| `payload.subject` | 邮件主题（优先） |
| `payload.title` | `subject` 缺失或为空时回退为主题 |
| 二者皆缺 | 主题取 `通知` |
| `payload.text` | text/plain 正文（优先） |
| `payload.content` | `text` 缺失或为空时回退为正文，再回退 `title` |
| 二者皆缺 | 正文为空字符串 |
| 收件人 | `msg.targets`（多收件人，取各 `t.id`）→ `msg.target` |

注意：收件人取 `msg.targets`（多收件人场景）或 `msg.target`（单收件人）。消息没带
targets 时**引擎用渠道配置的 `default_target` 兜底**（平台级可选键，插件不感知，
见 `docs/api.md`「渠道 config」），试发同样适用——所以「渠道 = 一个固定收件人」
时在渠道配置里填 `default_target` 即可。两者都为空时不发信，直接返回可操作的失败原因。

## 消息格式支持

| 字段 | HTML 正文 | text/plain 回退 |
|---|---|---|
| `title` | `<h2>title</h2>` 标题 | 进正文回退链 |
| `content` | `<p>` 段落（换行转 `<br>`） | 正文（兜底字段，永远存在） |
| `markdown` | 极简转换：`#`→`<h3>`、`**`→`<b>`、`*`→`<i>`、`[text](url)`→`<a>`、换行→`<br>` | 忽略（用 content） |
| `card.image` | `<p><img src="..."></p>` 内嵌图片 | 链接罗列 `图片: url` |
| `card.link` | 按钮行 `<p><a href="...">文案</a></p>` | 链接罗列 `文案: url` |
| `attachments` | `<ul><li><a href="url">文件名</a></li></ul>` 列表 | 链接罗列 `文件名: url` |

- 附件取 `msg.attachments`（信封字段）优先，回退 `payload.attachments`（引用数组）；
  只传引用（URL），不做二进制上传。
- 降级：纯文本邮件 = content/title + 链接罗列；HTML 与 text/plain 以
  multipart/alternative 同时送出，不支持 HTML 的客户端自动取纯文本。

## 使用注意

- **TLS**：`tls` 缺省为 `auto`——465/994 走隐式 TLS，其余端口明文连接后强制
  STARTTLS（服务端不支持就报错，不会降级明文；明文必须显式写 `none`）。
  也可显式写 `tls` / `starttls` / `none`。`none` 仅建议内网/测试。
  端口与模式不匹配时的表现：**465 配 starttls 会在问候（220）前断开，报
  `smtp: 建立会话 …: EOF`**；587/25 配 `tls` 报 TLS 握手不是 TLS 记录。
- **认证**：走 PLAIN 认证；`username` 为空时不做认证。注意多数 SMTP 服务要求
  starttls/tls 后才允许认证。
- **失败与重试**：SMTP 配置/认证/收件人错误基本不可重试，脚本 catch 后统一返回
  `{ok:false, retryable:false}`；网络类瞬时错误当前也按不可重试处理（保守），
  如需重试语义可在 send.js 的 catch 分支按错误信息自行判别。重试次数与间隔
  永远由引擎决定。
