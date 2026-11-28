package mcp

import (
	"encoding/json"
	"time"
)

// parseRFC3339 校验 RFC3339 时间字符串（仅校验，透传原文）。
func parseRFC3339(s string) (time.Time, error) {
	return time.Parse(time.RFC3339, s)
}

// toolRegistry 返回全部 MCP 工具定义（名称/描述/参数 JSON Schema/执行体）。
// 描述文本按 ADR-0005 要求写明每个工具的危险性与 REST 映射。
func toolRegistry() []toolDef {
	return []toolDef{
		// —— 读 ——
		{
			name:        "route_list",
			description: "列出全部路由（只读）。对应 REST：GET /v1/admin/routes。",
			schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			run:         toolRouteList,
		},
		{
			name:        "route_get",
			description: "按 id 查询路由详情（只读）。对应 REST：GET /v1/admin/routes/{id}。",
			schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"路由 id"}},"required":["id"],"additionalProperties":false}`),
			run:         toolRouteGet,
		},
		{
			name:        "channel_list",
			description: "列出全部渠道（只读；config 中的凭证由管理面脱敏存储，查询结果可能含渠道配置，请勿外传）。对应 REST：GET /v1/admin/channels。",
			schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			run:         toolChannelList,
		},
		{
			name:        "channel_get",
			description: "按 id 查询渠道详情与健康度（只读；返回 {channel, health}）。对应 REST：GET /v1/admin/channels/{id} + GET /v1/admin/channels/{id}/health。",
			schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"渠道 id"}},"required":["id"],"additionalProperties":false}`),
			run:         toolChannelGet,
		},
		{
			name:        "message_list",
			description: "分页查询消息历史（只读）。对应 REST：GET /v1/admin/messages?status=&route_id=&limit=&offset=。",
			schema:      json.RawMessage(`{"type":"object","properties":{"status":{"type":"string","description":"按状态过滤（queued/delivering/succeeded/failed/dead 等）"},"route_id":{"type":"string","description":"按路由过滤"},"limit":{"type":"integer","minimum":1,"description":"返回条数上限"},"offset":{"type":"integer","minimum":0,"description":"分页偏移"}},"additionalProperties":false}`),
			run:         toolMessageList,
		},
		{
			name:        "message_get",
			description: "查询单条消息详情（含逐渠道投递与重试记录，只读）。对应 REST：GET /v1/messages/{id}。",
			schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"消息 id"}},"required":["id"],"additionalProperties":false}`),
			run:         toolMessageGet,
		},
		{
			name:        "run_list",
			description: "列出某路由的工作流运行记录（只读）。对应 REST：GET /v1/admin/routes/{route_id}/runs。",
			schema:      json.RawMessage(`{"type":"object","properties":{"route_id":{"type":"string","description":"路由 id"}},"required":["route_id"],"additionalProperties":false}`),
			run:         toolRunList,
		},
		{
			name:        "run_get",
			description: "查询单次工作流运行详情（含节点级输出，只读）。对应 REST：GET /v1/admin/runs/{id}。",
			schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"运行 id"}},"required":["id"],"additionalProperties":false}`),
			run:         toolRunGet,
		},
		{
			name:        "plugin_list",
			description: "列出已安装插件（只读）。对应 REST：GET /v1/admin/plugins。",
			schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			run:         toolPluginList,
		},
		{
			name:        "plugin_get_config",
			description: "按 id 查询插件的配置模型 config_schema（只读，用于生成/校验渠道 config）。对应 REST：GET /v1/admin/plugins 后按 id 过滤。",
			schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"插件 id"}},"required":["id"],"additionalProperties":false}`),
			run:         toolPluginGetConfig,
		},
		{
			name:        "metrics_summary",
			description: "查询指标汇总（只读）。对应 REST：GET /v1/admin/metrics/summary?window=（window 取值 1h/24h/7d，缺省 24h）。",
			schema:      json.RawMessage(`{"type":"object","properties":{"window":{"type":"string","enum":["1h","24h","7d"],"description":"统计窗口，缺省 24h"}},"additionalProperties":false}`),
			run:         toolMetricsSummary,
		},
		{
			name:        "log_query",
			description: "查询最近系统日志（只读）。对应 REST：GET /v1/admin/logs?limit=。",
			schema:      json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer","minimum":1,"description":"返回行数上限"}},"additionalProperties":false}`),
			run:         toolLogQuery,
		},
		{
			name:        "audit_list",
			description: "查询审计日志（只读）——全部写操作都有审计留痕，可在此核对。对应 REST：GET /v1/admin/audit?limit=。",
			schema:      json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer","minimum":1,"description":"返回条数上限"}},"additionalProperties":false}`),
			run:         toolAuditList,
		},

		// —— 写 ——
		{
			name: "notify_send",
			description: "发送通知（写操作）。⚠️ 安全缺省：dry_run 缺省 true，只返回发送预览、零写入；" +
				"确认预览无误后显式传 dry_run=false 才会真实发送（不可撤销），真实发送前会内嵌 dry_run 预检，预检失败即中止。" +
				"对应 REST：POST /v1/notify。",
			schema: json.RawMessage(`{
"type":"object",
"properties":{
"route_id":{"type":"string","description":"路由 id（必填）"},
"payload":{"type":"object","description":"结构化消息体（必填），按路由工作流/渠道模板渲染"},
"idempotency_key":{"type":"string","description":"幂等键：同键重复提交返回首条消息，不重复投递"},
"format":{"type":"string","enum":["text","markdown","card","custom"],"description":"消息渲染格式"},
"metadata":{"type":"object","additionalProperties":{"type":"string"},"description":"元数据（字符串键值）"},
"attachments":{"type":"array","items":{"type":"object","properties":{"type":{"type":"string","enum":["image","audio","video","file","link"]},"url":{"type":"string"},"name":{"type":"string"},"mime":{"type":"string"},"size":{"type":"integer"}},"required":["type","url"],"additionalProperties":false},"description":"附件引用（只传 URL 不传二进制）"},
"params":{"type":"object","description":"透传给插件/工作流的附加参数"},
"targets":{"type":"array","items":{"type":"object","properties":{"kind":{"type":"string","enum":["user","phone","email","chat_id","group","raw"]},"id":{"type":"string"}},"required":["kind","id"],"additionalProperties":false},"description":"接收方列表（与渠道解耦）"},
"priority":{"type":"string","enum":["low","normal","high","urgent"],"description":"优先级"},
"ttl":{"type":"string","description":"有效期（Go duration，如 1h、30m），超时不再投递"},
"schedule_at":{"type":"string","description":"定时发送时间（RFC3339）"},
"dry_run":{"type":"boolean","default":true,"description":"缺省 true：只预览不发送！显式 false 才真实发送（不可撤销）"}
},
"required":["route_id","payload"],
"additionalProperties":false}`),
			run: toolNotifySend,
		},
		{
			name: "route_apply",
			description: "创建或更新路由（写操作，流程 validate→dry_run→apply）。workflow 非空时先经 POST /v1/admin/workflow/validate 校验（错误原文透传、不写入），" +
				"再读现状产出变更预览，最后 POST/PUT /v1/admin/routes 落库。⚠️ 修改路由会立即影响后续所有走该路由的通知投递；" +
				"dry_run=true 时只校验并返回预览不落库。",
			schema: json.RawMessage(`{
"type":"object",
"properties":{
"id":{"type":"string","description":"路由 id（小写字母开头，可含数字与连字符）"},
"name":{"type":"string","description":"路由名称"},
"channel_ids":{"type":"array","items":{"type":"string"},"description":"绑定渠道 id 列表（工作流路由可为空）"},
"strategy":{"description":"投递策略：\"fanout\"/\"failover\" 等字符串或策略对象（policy-spec）；缺省 fanout"},
"workflow":{"type":"object","description":"可选 PipelineSpec 工作流定义（pipeline-dsl）；非空先做结构校验"},
"enabled":{"type":"boolean","description":"是否启用；缺省保留现状（新建时为 true）"},
"dry_run":{"type":"boolean","default":false,"description":"true：只校验并返回变更预览，不落库"}
},
"required":["id","name","channel_ids"],
"additionalProperties":false}`),
			run: toolRouteApply,
		},
		{
			name: "channel_apply",
			description: "创建或更新渠道（写操作，流程 validate→dry_run→apply）。config 必须符合插件 config_schema（可先用 plugin_get_config 获取）。" +
				"⚠️ 修改渠道立即影响后续投递与试发；config 含凭证，凭证只存管理面、不会回显到工具结果；dry_run=true 时只返回变更预览不落库。" +
				"对应 REST：POST /v1/admin/channels 或 PUT /v1/admin/channels/{id}。",
			schema: json.RawMessage(`{
"type":"object",
"properties":{
"id":{"type":"string","description":"渠道 id（小写字母开头，可含数字与连字符）"},
"provider_id":{"type":"string","description":"插件 id（须已安装，如 webhook、email）"},
"name":{"type":"string","description":"渠道名称"},
"config":{"type":"object","description":"渠道配置（过插件 config_schema 校验；含凭证，请勿在对话中复述）"},
"enabled":{"type":"boolean","description":"是否启用；缺省保留现状（新建时为 true）"},
"dry_run":{"type":"boolean","default":false,"description":"true：只校验并返回变更预览，不落库"}
},
"required":["id","provider_id","name","config"],
"additionalProperties":false}`),
			run: toolChannelApply,
		},
		{
			name: "channel_test",
			description: "渠道试发（写操作）：用样例消息对渠道做一次真实投递并返回脱敏报告。⚠️ 会真实发出一条测试消息（不可撤销）。" +
				"对应 REST：POST /v1/admin/channels/{id}/test。",
			schema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"渠道 id"},"target":{"type":"string","description":"可选接收方（raw 目标）；缺省用渠道配置的 default_target"},"payload":{"type":"object","description":"可选样例消息体，缺省用内置测试文案"}},"required":["id"],"additionalProperties":false}`),
			run:    toolChannelTest,
		},
		{
			name: "plugin_install",
			description: "从 Git 市场源安装插件（写操作，流程 validate→dry_run→apply）：先识别仓库插件清单（POST /v1/admin/market/resolve，不落库），" +
				"再登记市场源（POST /v1/admin/market/sources）并安装（POST /v1/admin/market/sources/{id}/install）。⚠️ 会登记市场源并下载安装插件代码，只使用可信仓库。" +
				"plugin_id 可省略（仓库仅一个插件时自动选择）；.heraldplugin 二进制包请走管理台上传（plugin_upload 未实现）。",
			schema: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string","description":"Git 插件市场源地址（如 https://github.com/org/repo）"},"plugin_id":{"type":"string","description":"插件 id；仓库含多个插件时必填"}},"required":["url"],"additionalProperties":false}`),
			run:    toolPluginInstall,
		},
		{
			name:        "plugin_upload",
			description: "⚠️ 未实现（占位）：.heraldplugin 是二进制 zip 包，不适合文本协议上传。请使用 herald 管理台（/admin → 插件 → 上传安装）；调用本工具会返回指引错误。",
			schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			run:         toolPluginUpload,
		},
		{
			name:        "message_replay",
			description: "重放死信消息（写操作）：重新入队投递。⚠️ 会真实发送（不可撤销），重放数量以返回的 replayed 为准。对应 REST：POST /v1/messages/{id}/replay。",
			schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"消息 id"}},"required":["id"],"additionalProperties":false}`),
			run:         toolMessageReplay,
		},

		// —— 插件开发引导（零 REST 调用：内嵌教程与本地生成）——
		{
			name: "plugin_dev_guide",
			description: "插件开发教程速查（只读，零 REST 调用）：返回内嵌的插件开发教程纯 markdown 文本（AI 可直接引用）。" +
				"topic 可选：overview（插件边界/路径选择/目录结构）、declarative（三件套+判定表达式）、script-js（send 契约+返回值语义）、" +
				"config-schema（字段约定+自动表单）、host-functions（宿主能力函数表）、debug（调试闭环+常见错误）、publish（打包发布+检查清单）；缺省 overview。" +
				"与 plugin_scaffold 配套：先查教程，再生成骨架。",
			schema: json.RawMessage(`{"type":"object","properties":{"topic":{"type":"string","enum":["overview","declarative","script-js","config-schema","host-functions","debug","publish"],"description":"教程主题，缺省 overview"}},"additionalProperties":false}`),
			run:    toolPluginDevGuide,
		},
		{
			name: "plugin_scaffold",
			description: "生成插件骨架（只读，零 REST 调用）：按 id/name/runtime 返回完整插件文件集（plugin.yaml + declarative.yaml 或 send.js + config.schema.json + README.md，" +
				"markdown 代码块包裹），可直接指导用户落盘到 plugins/<id>/。webhook_mode=true 时配置表单为 webhook 类（endpoint/method），否则生成 3 个示例字段（含 x-secret）。" +
				"生成内容开箱即用（照抄即通过校验与加载）；本工具只生成文本、不写文件、不安装——落盘后用 plugin_install 或管理台上传，再用 channel_test 试发验证。",
			schema: json.RawMessage(`{
"type":"object",
"properties":{
"id":{"type":"string","description":"插件 id：小写字母开头、可含数字与连字符（^[a-z][a-z0-9-]{1,63}$）"},
"name":{"type":"string","description":"插件显示名（建议中文）"},
"runtime":{"type":"string","enum":["declarative","script-js"],"description":"实现路径：declarative 零代码 / script-js 脚本"},
"description":{"type":"string","description":"一句话描述，缺省按 name 生成占位描述"},
"webhook_mode":{"type":"boolean","description":"true 时 config.schema.json 生成 webhook 类（endpoint/method）；缺省生成 3 个示例字段（含 x-secret）"}
},
"required":["id","name","runtime"],
"additionalProperties":false}`),
			run: toolPluginScaffold,
		},
	}
}
