# 官方插件

Herald 内核不内置任何渠道。`plugins/` 下的插件与社区插件使用**同一个包格式、同一套权限模型**
（`.heraldplugin`，zip + ed25519 签名），区别只在于由项目自己维护。

## 清单

| id | 名称 | 版本 | 实现 | 模式 | 说明 |
|---|---|---|---|---|---|
| `webhook` | Webhook | 0.1.0 | declarative | outbound | 任意 HTTP(S) 端点，JSON 信封直投 |
| `dingtalk-robot` | 钉钉群机器人 | 1.2.0 | script-js | outbound | 支持加签、卡片与附件降级 |
| `feishu-robot` | 飞书群机器人 | 1.2.0 | script-js | outbound | 文本/富文本/卡片 |
| `wecom-robot` | 企业微信群机器人 | 1.1.0 | script-js | outbound | markdown 与图文 |
| `email` | 邮件 | 1.1.2 | script-js | outbound | SMTP，支持 HTML 与附件 |
| `sms-generic` | 通用短信网关 | 1.0.0 | script-js | outbound | 自建网关的签名与模板示例 |
| `qq-bot` | QQ 机器人 | 1.0.0 | script-js | outbound | QQ 机器人 OpenAPI v2 |
| `mqtt-generic` | MQTT 通用发布 | 1.0.0 | script-js | outbound | 发布到任意 topic |
| `stream-sse` | SSE 订阅流 | 0.1.0 | hosted | hosted | 推给浏览器/客户端的长连接 |
| `stream-ws` | WebSocket 订阅流 | 0.1.0 | hosted | hosted | 带心跳与慢消费者策略 |

## 目录结构

```
plugins/<id>/
├── plugin.yaml          # 清单：id / version / runtime / entry / capabilities / permissions / limits
├── config.schema.json   # 渠道配置表单与校验
├── README.md            # 配置项、最小示例、失败表现
└── send.js | declarative.yaml | hosted.yaml
```

## 开发期加载

默认从 `./plugins` 加载（`plugins.dir` / `HERALD_PLUGINS_DIR` 可改）。改完重启即生效，
不需要打包；写插件前先看 [docs/plugin-development.md](../docs/plugin-development.md)。

## 打包与签名

```bash
go run ./cmd/plugesign -key keys/official.dev.key -out dist/x.heraldplugin plugins/x
```

发布时由 [`scripts/release`](../scripts/release) 自动完成，并生成 `plugins.json` 索引。
官方签名公钥在 [`keys/official.pub`](../keys/official.pub)，私钥绝不入库。

## 安装给用户

- 管理台「插件 → 上传」选择 `.heraldplugin`；
- 或「插件 → 市场」填仓库地址 `https://github.com/Hi-Mr-Wind/Herald`（或 Gitee 镜像），
  自动识别本仓库全部官方与社区插件，支持版本比对与升级。

社区插件的提交与审核要求见 [`community/README.md`](../community/README.md)。
