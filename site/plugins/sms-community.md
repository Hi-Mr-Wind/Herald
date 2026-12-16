---
title: 社区短信厂商插件
description: Herald 首批社区短信插件：阿里云、腾讯云、华为云、七牛云、云片、网易云信，各厂商独立插件，按模板变量发送短信。
---

# 社区短信厂商插件

首批短信厂商插件位于仓库 `community/`，参照 [sms4j](https://gitee.com/dromara/sms4j) 3.3.6
的协议实现移植。每个厂商一个独立插件（独立 `plugin-id`、独立配置表单、独立权限与 hosts 白名单），
与官方插件同包格式、同安装流程，发布时索引里的 `source` 为 `community`。

## 插件清单

| 插件 id | 名称 | 接口 / 鉴权 | 必填配置 |
|---|---|---|---|
| `aliyun-sms` | 阿里云短信 | `SendSms` RPC，HMAC-SHA1 + Base64 | `access_key_id`、`access_key_secret`、`sign_name`、`template_id` |
| `tencent-sms` | 腾讯云短信 | `SendSms`（2021-01-11），TC3-HMAC-SHA256 | `secret_id`、`secret_key`、`sdk_app_id`、`sign_name`、`template_id` |
| `huawei-sms` | 华为云短信 | `/sms/batchSendSms/v1`，X-WSSE（SHA-256） | `app_key`、`app_secret`、`sender`、`template_id`、`app_url` |
| `qiniu-sms` | 七牛云短信 | `POST /v1/message`，Qiniu HMAC-SHA1 | `access_key_id`、`access_key_secret`、`signature_id`、`template_id` |
| `yunpian-sms` | 云片短信 | `/v2/sms/tpl_single_send.json`，API Key | `api_key`、`template_id` |
| `netease-sms` | 网易云信短信 | `/sms/sendtemplate.action`，SHA-1 CheckSum | `app_key`、`app_secret`、`template_id` |

各插件的完整字段说明、签名规则、响应判定与使用注意见对应目录的 `README.md`。

## 统一消息约定

- 接收方取 `msg.target`；也可以在渠道配置里只填 `default_target`。一次投递一个手机号。
- `payload.template_id` 可覆盖渠道配置的 `template_id`。
- 短信内容必须使用各厂商**已审核通过的模板**，插件不直接发送任意正文：
  1. 优先取 `payload.template_params`（对象，或数组 + `param_keys`）。
  2. 其次取 `msg.variables`。
  3. 都没有时把 `payload.content || payload.title || "通知"` 填入 `template_name`（默认 `code`）变量。
- 命名参数厂商（阿里云、七牛、云片）直接传 `payload.template_params` 对象即可；
  有序数组厂商（腾讯云、华为云、网易云信）多变量时请显式配 `param_keys`（如 `code,expire`），
  不要依赖对象键顺序。

## 安装与使用

管理台「插件 → 市场」填写本仓库地址即可识别 `community/` 下的全部插件并单独安装；也可以在
开发时把某个 `community/<id>/` 目录复制到运行目录的 `plugins/` 下重启加载。

插件只做协议适配：HTTP 429/5xx、网络错误/超时与各厂商明确的频控/系统错误标记为 `retryable`，
鉴权、模板、签名、余额、号码非法等业务错误不重试；重试次数、退避、熔断由 Herald 引擎统一执行。

## 与 sms4j 的差异

- 七牛插件按七牛官方 Go SDK 当前接口对齐为 `POST /v1/message`，并携带 `signature_id`。
  sms4j 3.3.6 旧实现使用的 `/v1/message/single` 与当前 SDK 不一致，且未发送签名 ID。
- sms4j 的账号级/渠道级限流、自动重试、负载均衡与黑名单属于调度策略，由 Herald 的路由引擎承担，
  不放进厂商插件。
