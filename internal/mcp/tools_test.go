package mcp

import (
	"net/http"
	"testing"
)

// stubOK 是映射表里“假 API 一律 200 {}”的响应器。
func stubOK(apiCall) (int, any) { return http.StatusOK, map[string]any{} }

// TestToolRestMapping ①逐工具断言：工具 → REST 方法/路径/查询/请求体映射。
func TestToolRestMapping(t *testing.T) {
	tests := []struct {
		name     string
		respond  func(apiCall) (int, any)
		call     string // 工具名
		args     string // 工具入参
		want     []wantCall
		wantErr  string // 非空：期望 isError 且明文等于该值
		wantZero bool   // 期望零 REST 调用
	}{
		{
			name:    "route_list",
			respond: stubOK,
			call:    "route_list",
			args:    `{}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/admin/routes"}},
		},
		{
			name:    "route_get",
			respond: stubOK,
			call:    "route_get",
			args:    `{"id":"rt-1"}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/admin/routes/rt-1"}},
		},
		{
			name:    "channel_list",
			respond: stubOK,
			call:    "channel_list",
			args:    `{}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/admin/channels"}},
		},
		{
			name:    "channel_get 含 health",
			respond: stubOK,
			call:    "channel_get",
			args:    `{"id":"ch-1"}`,
			want: []wantCall{
				{Method: "GET", Path: "/v1/admin/channels/ch-1"},
				{Method: "GET", Path: "/v1/admin/channels/ch-1/health"},
			},
		},
		{
			name:    "message_list 过滤与分页",
			respond: stubOK,
			call:    "message_list",
			args:    `{"status":"dead","route_id":"rt-1","limit":10,"offset":5}`,
			want: []wantCall{{Method: "GET", Path: "/v1/admin/messages", Query: map[string]string{
				"status": "dead", "route_id": "rt-1", "limit": "10", "offset": "5",
			}}},
		},
		{
			name:    "message_get",
			respond: stubOK,
			call:    "message_get",
			args:    `{"id":"msg-1"}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/messages/msg-1"}},
		},
		{
			name:    "run_list",
			respond: stubOK,
			call:    "run_list",
			args:    `{"route_id":"rt-1"}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/admin/routes/rt-1/runs"}},
		},
		{
			name:    "run_get",
			respond: stubOK,
			call:    "run_get",
			args:    `{"id":"run-1"}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/admin/runs/run-1"}},
		},
		{
			name:    "plugin_list",
			respond: stubOK,
			call:    "plugin_list",
			args:    `{}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/admin/plugins"}},
		},
		{
			name: "plugin_get_config 按 id 过滤",
			respond: respondMap(map[string]struct {
				status int
				body   any
			}{
				"GET /v1/admin/plugins": {http.StatusOK, []any{
					map[string]any{"id": "email", "name": "email", "version": "1.0.0", "config_schema": map[string]any{"type": "object"}},
					map[string]any{"id": "webhook", "name": "webhook", "version": "2.0.0", "config_schema": map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string"}}}},
				}},
			}),
			call: "plugin_get_config",
			args: `{"id":"webhook"}`,
			want: []wantCall{{Method: "GET", Path: "/v1/admin/plugins"}},
		},
		{
			name:    "metrics_summary",
			respond: stubOK,
			call:    "metrics_summary",
			args:    `{"window":"1h"}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/admin/metrics/summary", Query: map[string]string{"window": "1h"}}},
		},
		{
			name:    "log_query",
			respond: stubOK,
			call:    "log_query",
			args:    `{"limit":20}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/admin/logs", Query: map[string]string{"limit": "20"}}},
		},
		{
			name:    "audit_list",
			respond: stubOK,
			call:    "audit_list",
			args:    `{"limit":30}`,
			want:    []wantCall{{Method: "GET", Path: "/v1/admin/audit", Query: map[string]string{"limit": "30"}}},
		},
		{
			name:    "notify_send 真实发送（内嵌 dry_run 先行）",
			respond: stubOK,
			call:    "notify_send",
			args: `{"route_id":"rt-1","payload":{"title":"t","content":"c"},"idempotency_key":"k1",` +
				`"format":"text","metadata":{"a":"b"},"params":{"x":1},"targets":[{"kind":"user","id":"u1"}],` +
				`"priority":"high","ttl":"1h","dry_run":false}`,
			want: []wantCall{
				{Method: "POST", Path: "/v1/notify", BodyDryRun: true},
				{Method: "POST", Path: "/v1/notify", BodyDryRun: false, BodyExact: `{
					"route_id":"rt-1","payload":{"title":"t","content":"c"},"idempotency_key":"k1",
					"format":"text","metadata":{"a":"b"},"params":{"x":1},
					"targets":[{"kind":"user","id":"u1"}],"priority":"high","ttl":"1h","dry_run":false}`},
			},
		},
		{
			name: "route_apply 新建（validate → GET → POST）",
			respond: respondMap(map[string]struct {
				status int
				body   any
			}{
				"GET /v1/admin/routes/rt-9": {http.StatusNotFound, map[string]any{"error": "记录不存在"}},
			}),
			call: "route_apply",
			args: `{"id":"rt-9","name":"新路由","channel_ids":["ch-1"],"strategy":"failover"}`,
			want: []wantCall{
				{Method: "GET", Path: "/v1/admin/routes/rt-9"},
				{Method: "POST", Path: "/v1/admin/routes", BodyExact: `{"id":"rt-9","name":"新路由","channel_ids":["ch-1"],"strategy":"failover","enabled":true}`},
			},
		},
		{
			name: "route_apply 更新（GET → PUT，enabled 保留现状）",
			respond: respondMap(map[string]struct {
				status int
				body   any
			}{
				"GET /v1/admin/routes/rt-9": {http.StatusOK, map[string]any{"id": "rt-9", "enabled": false, "version": 3}},
			}),
			call: "route_apply",
			args: `{"id":"rt-9","name":"改名","channel_ids":["ch-1","ch-2"]}`,
			want: []wantCall{
				{Method: "GET", Path: "/v1/admin/routes/rt-9"},
				{Method: "PUT", Path: "/v1/admin/routes/rt-9", BodyExact: `{"id":"rt-9","name":"改名","channel_ids":["ch-1","ch-2"],"enabled":false}`},
			},
		},
		{
			name: "channel_apply 新建",
			respond: respondMap(map[string]struct {
				status int
				body   any
			}{
				"GET /v1/admin/channels/ch-9": {http.StatusNotFound, map[string]any{"error": "记录不存在"}},
			}),
			call: "channel_apply",
			args: `{"id":"ch-9","provider_id":"webhook","name":"回调","config":{"url":"http://x/hook"},"enabled":true}`,
			want: []wantCall{
				{Method: "GET", Path: "/v1/admin/channels/ch-9"},
				{Method: "POST", Path: "/v1/admin/channels", BodyExact: `{"id":"ch-9","provider_id":"webhook","name":"回调","config":{"url":"http://x/hook"},"enabled":true}`},
			},
		},
		{
			name: "channel_apply 更新",
			respond: respondMap(map[string]struct {
				status int
				body   any
			}{
				"GET /v1/admin/channels/ch-9": {http.StatusOK, map[string]any{"id": "ch-9", "enabled": true, "version": 1}},
			}),
			call: "channel_apply",
			args: `{"id":"ch-9","provider_id":"webhook","name":"回调2","config":{"url":"http://y/hook"}}`,
			want: []wantCall{
				{Method: "GET", Path: "/v1/admin/channels/ch-9"},
				{Method: "PUT", Path: "/v1/admin/channels/ch-9", BodyExact: `{"id":"ch-9","provider_id":"webhook","name":"回调2","config":{"url":"http://y/hook"},"enabled":true}`},
			},
		},
		{
			name:    "channel_test",
			respond: stubOK,
			call:    "channel_test",
			args:    `{"id":"ch-1","target":"u1","payload":{"title":"试发"}}`,
			want: []wantCall{{Method: "POST", Path: "/v1/admin/channels/ch-1/test",
				BodyExact: `{"target":"u1","payload":{"title":"试发"}}`}},
		},
		{
			name: "plugin_install（resolve → sources → install）",
			respond: respondMap(map[string]struct {
				status int
				body   any
			}{
				"POST /v1/admin/market/resolve": {http.StatusOK, map[string]any{
					"url":     "https://github.com/org/repo",
					"plugins": []any{map[string]any{"id": "dingtalk-robot", "name": "钉钉", "version": "1.0.0"}},
				}},
				"POST /v1/admin/market/sources":               {http.StatusCreated, map[string]any{"id": "src-1", "url": "https://github.com/org/repo"}},
				"POST /v1/admin/market/sources/src-1/install": {http.StatusOK, map[string]any{"id": "dingtalk-robot", "version": "1.0.0", "updated": false}},
			}),
			call: "plugin_install",
			args: `{"url":"https://github.com/org/repo","plugin_id":"dingtalk-robot"}`,
			want: []wantCall{
				{Method: "POST", Path: "/v1/admin/market/resolve", BodyExact: `{"url":"https://github.com/org/repo"}`},
				{Method: "POST", Path: "/v1/admin/market/sources", BodyExact: `{"url":"https://github.com/org/repo"}`},
				{Method: "POST", Path: "/v1/admin/market/sources/src-1/install", BodyExact: `{"plugin_id":"dingtalk-robot"}`},
			},
		},
		{
			name:     "plugin_upload 未实现（零 REST 调用）",
			respond:  stubOK,
			call:     "plugin_upload",
			args:     `{}`,
			wantErr:  "plugin_upload 未实现：.heraldplugin 二进制包不适合文本协议上传，请使用 herald 管理台（/admin → 插件 → 上传安装）",
			wantZero: true,
		},
		{
			name:    "message_replay",
			respond: stubOK,
			call:    "message_replay",
			args:    `{"id":"msg-1"}`,
			want: []wantCall{{Method: "POST", Path: "/v1/messages/msg-1/replay",
				BodyExact: `{}`}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, tt.respond)
			res := h.call(tt.call, tt.args)
			if tt.wantErr != "" {
				mustError(t, res, tt.wantErr)
			} else {
				mustNoError(t, res)
			}
			if tt.wantZero {
				if n := len(h.api.recorded()); n != 0 {
					t.Fatalf("期望零 REST 调用，实际 %d", n)
				}
				return
			}
			assertCalls(t, h.api.recorded(), tt.want)
		})
	}
}

// TestNotifySendDryRunDefault ②notify_send 缺省 dry_run=true：只打 POST /v1/notify {dry_run:true}，零写入。
func TestNotifySendDryRunDefault(t *testing.T) {
	h := newHarness(t, respondMap(map[string]struct {
		status int
		body   any
	}{
		"POST /v1/notify": {http.StatusOK, map[string]any{"dry_run": true, "preview": map[string]any{"route_id": "rt-1"}}},
	}))
	// 不传 dry_run：安全缺省只预览。
	res := h.call("notify_send", `{"route_id":"rt-1","payload":{"title":"t"}}`)
	mustNoError(t, res)

	calls := h.api.recorded()
	if len(calls) != 1 {
		t.Fatalf("缺省 dry_run 应只发一次请求，实际 %d 次", len(calls))
	}
	assertCalls(t, calls, []wantCall{{Method: "POST", Path: "/v1/notify", BodyDryRun: true}})

	var out map[string]any
	decodeResult(t, res, &out)
	if out["changed"] != false {
		t.Fatalf("dry_run 预览不应报 changed=true: %v", out)
	}
	if out["dry_run"] != true {
		t.Fatalf("结果应标明 dry_run=true: %v", out)
	}
	if _, ok := out["preview"]; !ok {
		t.Fatalf("结果应含 preview: %v", out)
	}
}

// TestNotifySendRealSend 显式 dry_run=false：内嵌 dry_run 先行（预检）后才真实发送。
func TestNotifySendRealSend(t *testing.T) {
	h := newHarness(t, respondMap(map[string]struct {
		status int
		body   any
	}{
		"POST /v1/notify": {http.StatusAccepted, map[string]any{"message_id": "msg-1", "status": "queued", "created": true}},
	}))
	res := h.call("notify_send", `{"route_id":"rt-1","payload":{"title":"t"},"dry_run":false}`)
	mustNoError(t, res)

	assertCalls(t, h.api.recorded(), []wantCall{
		{Method: "POST", Path: "/v1/notify", BodyDryRun: true},
		{Method: "POST", Path: "/v1/notify", BodyDryRun: false},
	})
	var out map[string]any
	decodeResult(t, res, &out)
	if out["changed"] != true {
		t.Fatalf("真实发送应报 changed=true: %v", out)
	}
}

// TestRouteApplyWorkflowValidateFirst ③route_apply 带 workflow 时先调 validate；
// 校验 400 原文透传（isError + 明文），且不发出任何写请求。
func TestRouteApplyWorkflowValidateFirst(t *testing.T) {
	const apiErrMsg = "工作流校验失败: 节点 n1 引用了未定义的 send 目标"
	h := newHarness(t, respondMap(map[string]struct {
		status int
		body   any
	}{
		"POST /v1/admin/workflow/validate": {http.StatusBadRequest, map[string]any{"error": apiErrMsg}},
	}))
	res := h.call("route_apply", `{"id":"rt-1","name":"w","channel_ids":[],"workflow":{"nodes":[]}}`)
	mustError(t, res, apiErrMsg) // 400 原文透传

	calls := h.api.recorded()
	if len(calls) != 1 {
		t.Fatalf("validate 失败后不应继续调用，实际 %d 次", len(calls))
	}
	assertCalls(t, calls, []wantCall{{Method: "POST", Path: "/v1/admin/workflow/validate"}})
}

// TestRouteApplyWorkflowHappyPath 带 workflow 的成功路径：validate 先行，然后 GET → POST。
func TestRouteApplyWorkflowHappyPath(t *testing.T) {
	h := newHarness(t, respondMap(map[string]struct {
		status int
		body   any
	}{
		"POST /v1/admin/workflow/validate": {http.StatusOK, map[string]any{"valid": true}},
		"GET /v1/admin/routes/rt-1":        {http.StatusNotFound, map[string]any{"error": "记录不存在"}},
		"POST /v1/admin/routes":            {http.StatusCreated, map[string]any{"id": "rt-1"}},
	}))
	wf := `{"nodes":[{"id":"n1","type":"send","channel":"ch-1"}]}`
	res := h.call("route_apply", `{"id":"rt-1","name":"w","channel_ids":[],"workflow":`+wf+`}`)
	mustNoError(t, res)

	assertCalls(t, h.api.recorded(), []wantCall{
		{Method: "POST", Path: "/v1/admin/workflow/validate", BodyExact: `{"workflow":` + wf + `}`},
		{Method: "GET", Path: "/v1/admin/routes/rt-1"},
		{Method: "POST", Path: "/v1/admin/routes", BodyExact: `{"id":"rt-1","name":"w","channel_ids":[],"workflow":` + wf + `,"enabled":true}`},
	})
	var out map[string]any
	decodeResult(t, res, &out)
	if out["changed"] != true {
		t.Fatalf("apply 后应报 changed=true: %v", out)
	}
}

// TestWriteToolsAPIErrorPassthrough API 错误原文透传为 isError 明文。
func TestWriteToolsAPIErrorPassthrough(t *testing.T) {
	h := newHarness(t, respondMap(map[string]struct {
		status int
		body   any
	}{
		"GET /v1/admin/routes/rt-1": {http.StatusBadRequest, map[string]any{"error": "渠道 ch-x 不存在"}},
	}))
	res := h.call("route_apply", `{"id":"rt-1","name":"w","channel_ids":["ch-x"]}`)
	mustError(t, res, "渠道 ch-x 不存在")
}

// TestRouteApplyDryRun 不落库：只 validate/预览，返回 changed=false。
func TestRouteApplyDryRun(t *testing.T) {
	h := newHarness(t, respondMap(map[string]struct {
		status int
		body   any
	}{
		"POST /v1/admin/workflow/validate": {http.StatusOK, map[string]any{"valid": true}},
		"GET /v1/admin/routes/rt-1":        {http.StatusOK, map[string]any{"id": "rt-1", "enabled": true}},
	}))
	res := h.call("route_apply", `{"id":"rt-1","name":"w","channel_ids":["ch-1"],"workflow":{"nodes":[]},"dry_run":true}`)
	mustNoError(t, res)
	var out map[string]any
	decodeResult(t, res, &out)
	if out["changed"] != false || out["dry_run"] != true {
		t.Fatalf("dry_run 应返回 changed=false/dry_run=true: %v", out)
	}
	assertCalls(t, h.api.recorded(), []wantCall{
		{Method: "POST", Path: "/v1/admin/workflow/validate"},
		{Method: "GET", Path: "/v1/admin/routes/rt-1"},
	})
}

// TestPluginInstallSinglePluginNoID 仓库仅一个插件时自动选择安装。
func TestPluginInstallSinglePluginNoID(t *testing.T) {
	h := newHarness(t, respondMap(map[string]struct {
		status int
		body   any
	}{
		"POST /v1/admin/market/resolve": {http.StatusOK, map[string]any{
			"plugins": []any{map[string]any{"id": "sms-generic", "version": "1.0.0"}},
		}},
		"POST /v1/admin/market/sources":               {http.StatusCreated, map[string]any{"id": "src-1"}},
		"POST /v1/admin/market/sources/src-1/install": {http.StatusOK, map[string]any{"id": "sms-generic", "version": "1.0.0"}},
	}))
	res := h.call("plugin_install", `{"url":"https://github.com/org/repo"}`)
	mustNoError(t, res)
	assertCalls(t, h.api.recorded(), []wantCall{
		{Method: "POST", Path: "/v1/admin/market/resolve"},
		{Method: "POST", Path: "/v1/admin/market/sources"},
		{Method: "POST", Path: "/v1/admin/market/sources/src-1/install", BodyExact: `{"plugin_id":"sms-generic"}`},
	})
}

// TestPluginInstallMultiNeedsPluginID 多插件仓库不猜：返回清单请指定 plugin_id（changed=false，不安装）。
func TestPluginInstallMultiNeedsPluginID(t *testing.T) {
	h := newHarness(t, respondMap(map[string]struct {
		status int
		body   any
	}{
		"POST /v1/admin/market/resolve": {http.StatusOK, map[string]any{
			"plugins": []any{
				map[string]any{"id": "email", "version": "1.0.0"},
				map[string]any{"id": "webhook", "version": "1.0.0"},
			},
		}},
	}))
	res := h.call("plugin_install", `{"url":"https://github.com/org/repo"}`)
	mustNoError(t, res)
	var out map[string]any
	decodeResult(t, res, &out)
	if out["changed"] != false {
		t.Fatalf("多插件未指定 plugin_id 时不应安装: %v", out)
	}
	if n := len(h.api.recorded()); n != 1 {
		t.Fatalf("只应调用 resolve，实际 %d 次", n)
	}
}
