package plugin

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/core"
)

// newTestSpec 返回与 webhook 官方插件同形状的声明式规格。
func newTestSpec() *DeclarativeSpec {
	return &DeclarativeSpec{
		Request: RequestSpec{
			Method: `{{ default .config.method "POST" }}`,
			URL:    "{{ .config.endpoint }}",
			Headers: map[string]string{
				"Content-Type":  "application/json",
				"Authorization": `{{ default .config.auth "" }}`,
			},
			BodyTemplate: `{"id": {{ json .msg.id }}, "target": {{ json .msg.target }}, "payload": {{ json .msg.payload }}, "variables": {{ json .msg.variables }}}`,
		},
		Response: ResponseSpec{
			SuccessWhen:   "status >= 200 && status < 300",
			RetryableWhen: "status >= 500 || status == 429",
			ExternalID:    "{{ .response.json.id }}",
		},
	}
}

// newTestProvider 构建一个测试用声明式执行器。
func newTestProvider(t *testing.T) *DeclarativeProvider {
	t.Helper()
	m := &manifest{ID: "test", Version: "1.0.0", Mode: "outbound", Limits: manifestLimits{TimeoutMs: 5000}}
	p, err := newDeclarativeProvider(m, newTestSpec(), &configSchema{})
	if err != nil {
		t.Fatalf("构建执行器失败: %v", err)
	}
	return p
}

// sampleMsg 构造一条样例消息（payload 含引号/反斜杠/emoji，检验 json 函数安全嵌入）。
func sampleMsg() *core.Message {
	return &core.Message{
		ID:        "msg_01",
		Targets:   []core.Target{{Kind: "user", ID: "u_1"}, {Kind: "user", ID: "u_2"}},
		Payload:   map[string]any{"title": `支付超时率 > 5% "告警"`, "emoji": "😀", "n": float64(3)},
		Variables: map[string]string{"tenant": "acme"},
		Priority:  core.PriorityHigh,
	}
}

// captured 是 httptest 服务器捕获的一次请求。
type captured struct {
	method string
	url    string
	header http.Header
	body   []byte
}

// startCapture 启动一个回固定状态码/响应体的测试服务器，并捕获收到的请求。
func startCapture(t *testing.T, status int, respBody string) (*httptest.Server, *captured) {
	t.Helper()
	var got captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.url = r.URL.String()
		got.header = r.Header.Clone()
		got.body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(respBody))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

// TestSendSuccess2xx 成功 2xx：断言 method/URL/headers/JSON body 渲染正确并返回 external_id。
func TestSendSuccess2xx(t *testing.T) {
	srv, got := startCapture(t, http.StatusOK, `{"id":"req_42"}`)
	p := newTestProvider(t)

	cfg := json.RawMessage(`{"endpoint":"` + srv.URL + `","auth":"Bearer tok","headers":{"X-Extra":"1"}}`)
	res, err := p.Send(context.Background(), sampleMsg(), cfg)
	if err != nil {
		t.Fatalf("Send 报错: %v", err)
	}
	if !res.OK {
		t.Fatalf("期望成功，实际 %+v", res)
	}
	if res.ExternalID != "req_42" {
		t.Fatalf("external_id 期望 req_42，实际 %q", res.ExternalID)
	}

	// method 缺省 → POST
	if got.method != "POST" {
		t.Errorf("method 期望 POST，实际 %q", got.method)
	}
	if got.url != "/" {
		t.Errorf("URL 期望 /，实际 %q", got.url)
	}
	if v := got.header.Get("Content-Type"); v != "application/json" {
		t.Errorf("Content-Type 期望 application/json，实际 %q", v)
	}
	if v := got.header.Get("Authorization"); v != "Bearer tok" {
		t.Errorf("Authorization 期望 Bearer tok，实际 %q", v)
	}
	if v := got.header.Get("X-Extra"); v != "1" {
		t.Errorf("config.headers 合并失败：X-Extra 期望 1，实际 %q", v)
	}

	// body：JSON 信封渲染正确，payload/variables 经 json 函数安全嵌入
	var body struct {
		ID        string            `json:"id"`
		Target    string            `json:"target"`
		Payload   map[string]any    `json:"payload"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal(got.body, &body); err != nil {
		t.Fatalf("收到的 body 不是合法 JSON: %v\n%s", err, got.body)
	}
	if body.ID != "msg_01" {
		t.Errorf("body.id 期望 msg_01，实际 %q", body.ID)
	}
	if body.Target != "u_1" {
		t.Errorf("body.target 期望首个 target u_1，实际 %q", body.Target)
	}
	if body.Payload["title"] != `支付超时率 > 5% "告警"` {
		t.Errorf("payload.title 渲染错误: %#v", body.Payload["title"])
	}
	if body.Payload["emoji"] != "😀" {
		t.Errorf("payload.emoji 渲染错误: %#v", body.Payload["emoji"])
	}
	if body.Variables["tenant"] != "acme" {
		t.Errorf("variables 渲染错误: %#v", body.Variables)
	}
}

// TestSend503Retryable 503 → OK=false 且 Retryable=true。
func TestSend503Retryable(t *testing.T) {
	srv, _ := startCapture(t, http.StatusServiceUnavailable, "boom")
	p := newTestProvider(t)

	res, err := p.Send(context.Background(), sampleMsg(), json.RawMessage(`{"endpoint":"`+srv.URL+`"}`))
	if err != nil {
		t.Fatalf("Send 报错: %v", err)
	}
	if res.OK {
		t.Fatalf("期望失败，实际 %+v", res)
	}
	if !res.Retryable {
		t.Fatalf("503 期望可重试，实际 %+v", res)
	}
	if !strings.Contains(res.Error, "503") {
		t.Errorf("错误信息应含状态码: %q", res.Error)
	}
}

// TestSend400NotRetryable 400 → OK=false 且 Retryable=false。
func TestSend400NotRetryable(t *testing.T) {
	srv, _ := startCapture(t, http.StatusBadRequest, "bad request")
	p := newTestProvider(t)

	res, err := p.Send(context.Background(), sampleMsg(), json.RawMessage(`{"endpoint":"`+srv.URL+`"}`))
	if err != nil {
		t.Fatalf("Send 报错: %v", err)
	}
	if res.OK {
		t.Fatalf("期望失败，实际 %+v", res)
	}
	if res.Retryable {
		t.Fatalf("400 期望不可重试，实际 %+v", res)
	}
}

// TestSendNetworkError 网络错误（连已关闭端口）→ OK=false 且 Retryable=true。
func TestSendNetworkError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	_ = l.Close() // 端口已关闭，连接必然被拒

	p := newTestProvider(t)
	res, err := p.Send(context.Background(), sampleMsg(), json.RawMessage(`{"endpoint":"http://`+addr+`"}`))
	if err != nil {
		t.Fatalf("网络错误应转为 SendResult 而非 error: %v", err)
	}
	if res.OK {
		t.Fatalf("期望失败，实际 %+v", res)
	}
	if !res.Retryable {
		t.Fatalf("网络错误期望可重试，实际 %+v", res)
	}
	if res.Error == "" {
		t.Error("网络错误应带错误信息")
	}
}

// TestSendTemplateFuncs 覆盖 json/default 模板函数与请求头空值跳过。
func TestSendTemplateFuncs(t *testing.T) {
	// default：config.method 缺失 → POST；显式 PUT → PUT；显式空串 → 回退 POST
	for _, tc := range []struct {
		name   string
		method string
		expect string
	}{
		{"缺省回退 POST", ``, "POST"},
		{"显式 PUT", `,"method":"PUT"`, "PUT"},
		{"空串回退 POST", `,"method":""`, "POST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, got := startCapture(t, http.StatusOK, `{}`)
			p := newTestProvider(t)
			cfg := json.RawMessage(`{"endpoint":"` + srv.URL + `"` + tc.method + `}`)
			res, err := p.Send(context.Background(), sampleMsg(), cfg)
			if err != nil || !res.OK {
				t.Fatalf("Send 失败: err=%v res=%+v", err, res)
			}
			if got.method != tc.expect {
				t.Errorf("method 期望 %s，实际 %q", tc.expect, got.method)
			}
		})
	}

	// default：auth 缺失 → Authorization 头不发送
	t.Run("空 auth 不发头", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{}`)
		p := newTestProvider(t)
		_, err := p.Send(context.Background(), sampleMsg(), json.RawMessage(`{"endpoint":"`+srv.URL+`","auth":""}`))
		if err != nil {
			t.Fatalf("Send 报错: %v", err)
		}
		if got.header.Get("Authorization") != "" {
			t.Errorf("空 auth 不应发送 Authorization 头，实际 %q", got.header.Get("Authorization"))
		}
	})

	// json：payload 含引号/反斜杠仍产出合法 JSON
	t.Run("json 函数", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"ok":true}`)
		p := newTestProvider(t)
		msg := &core.Message{
			ID:      "m2",
			Payload: map[string]any{"title": `a"b\c`, "n": float64(1)},
		}
		res, err := p.Send(context.Background(), msg, json.RawMessage(`{"endpoint":"`+srv.URL+`"}`))
		if err != nil || !res.OK {
			t.Fatalf("Send 失败: err=%v res=%+v", err, res)
		}
		var body map[string]any
		if err := json.Unmarshal(got.body, &body); err != nil {
			t.Fatalf("json 函数未产出合法 JSON: %v\n%s", err, got.body)
		}
		payload := body["payload"].(map[string]any)
		if payload["title"] != `a"b\c` {
			t.Errorf("payload.title 期望 a\"b\\c，实际 %#v", payload["title"])
		}
	})

	// 非 JSON 响应：表达式环境的 json 为 nil、text 为原始响应体
	t.Run("非 JSON 响应的 response.json 为 nil", func(t *testing.T) {
		srv, _ := startCapture(t, http.StatusOK, `not-json`)
		m := &manifest{ID: "test", Version: "1.0.0", Mode: "outbound"}
		spec := newTestSpec()
		spec.Response.SuccessWhen = `status == 200 && json == nil`
		spec.Response.ExternalID = "{{ .response.text }}"
		p, err := newDeclarativeProvider(m, spec, &configSchema{})
		if err != nil {
			t.Fatalf("构建执行器失败: %v", err)
		}
		res, err := p.Send(context.Background(), sampleMsg(), json.RawMessage(`{"endpoint":"`+srv.URL+`"}`))
		if err != nil || !res.OK {
			t.Fatalf("Send 失败: err=%v res=%+v", err, res)
		}
		if res.ExternalID != "not-json" {
			t.Errorf("external_id 期望 not-json（response.text），实际 %q", res.ExternalID)
		}
	})
}

// newTestSchema 返回覆盖必填与基础类型的轻量 schema。
func newTestSchema() *configSchema {
	return &configSchema{
		Required: []string{"endpoint"},
		Properties: map[string]schemaProp{
			"endpoint":   {Type: "string"},
			"auth":       {Type: "string"},
			"headers":    {Type: "object"},
			"timeout_ms": {Type: "number"},
			"enabled":    {Type: "bool"},
		},
	}
}

// TestValidate 覆盖 Validate：缺必填、类型不符、合法配置。
func TestValidate(t *testing.T) {
	m := &manifest{ID: "test", Version: "1.0.0", Mode: "outbound"}
	p, err := newDeclarativeProvider(m, newTestSpec(), newTestSchema())
	if err != nil {
		t.Fatalf("构建执行器失败: %v", err)
	}

	// 缺必填 endpoint
	err = p.Validate(json.RawMessage(`{"auth":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "endpoint") {
		t.Fatalf("缺必填应报 endpoint，实际 %v", err)
	}

	// 类型不符：auth 期望 string 实际 number
	err = p.Validate(json.RawMessage(`{"endpoint":"http://x","auth":5}`))
	if err == nil || !strings.Contains(err.Error(), "auth") || !strings.Contains(err.Error(), "string") {
		t.Fatalf("类型错应报 auth/string，实际 %v", err)
	}

	// 类型不符：headers 期望 object、timeout_ms 期望 number
	err = p.Validate(json.RawMessage(`{"endpoint":"http://x","headers":"no","timeout_ms":"10"}`))
	if err == nil || !strings.Contains(err.Error(), "headers") || !strings.Contains(err.Error(), "timeout_ms") {
		t.Fatalf("类型错应报 headers/timeout_ms，实际 %v", err)
	}

	// 合法配置（含可选字段与扩展字段）
	err = p.Validate(json.RawMessage(`{"endpoint":"http://x","auth":"Bearer t","headers":{"X-A":"1"},"timeout_ms":1000,"enabled":true,"extra":"ok"}`))
	if err != nil {
		t.Fatalf("合法配置不应报错: %v", err)
	}

	// 非对象 / 空配置
	if err := p.Validate(json.RawMessage(`[1]`)); err == nil {
		t.Error("数组配置应报错")
	}
	if err := p.Validate(nil); err == nil {
		t.Error("空配置应报错")
	}
}

// TestExprEnv 表达式环境：status/text/json 三个变量可用。
func TestExprEnv(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"code":0,"id":"req_9"}`))
	}))
	t.Cleanup(srv.Close)

	m := &manifest{ID: "test", Version: "1.0.0", Mode: "outbound"}
	spec := newTestSpec()
	spec.Response.SuccessWhen = `status == 201 && json.code == 0 && text != ""`
	spec.Response.RetryableWhen = `status >= 500`
	spec.Response.ExternalID = "{{ .response.json.id }}"
	p, err := newDeclarativeProvider(m, spec, &configSchema{})
	if err != nil {
		t.Fatalf("构建执行器失败: %v", err)
	}
	res, err := p.Send(context.Background(), sampleMsg(), json.RawMessage(`{"endpoint":"`+srv.URL+`"}`))
	if err != nil || !res.OK {
		t.Fatalf("Send 失败: err=%v res=%+v", err, res)
	}
	if res.ExternalID != "req_9" {
		t.Errorf("external_id 期望 req_9，实际 %q", res.ExternalID)
	}
}

// TestSendRenderError 模板渲染失败（url 模板引用缺失字段并报错）时返回 error。
func TestSendRenderError(t *testing.T) {
	m := &manifest{ID: "test", Version: "1.0.0", Mode: "outbound"}
	spec := newTestSpec()
	spec.Request.URL = "{{ .missing.field }}" // 缺失值上取字段 → 渲染报错
	p, err := newDeclarativeProvider(m, spec, &configSchema{})
	if err != nil {
		t.Fatalf("构建执行器失败: %v", err)
	}
	res, err := p.Send(context.Background(), sampleMsg(), json.RawMessage(`{"endpoint":"http://x"}`))
	if err == nil {
		t.Fatalf("渲染失败应返回 error，实际 res=%+v", res)
	}
	if res != nil {
		t.Errorf("渲染失败不应返回结果: %+v", res)
	}
}

// TestSendConfigError 配置解析失败返回 error。
func TestSendConfigError(t *testing.T) {
	p := newTestProvider(t)
	if _, err := p.Send(context.Background(), sampleMsg(), json.RawMessage(`not-json`)); err == nil {
		t.Error("非法配置应返回 error")
	}
	if _, err := p.Send(context.Background(), sampleMsg(), nil); err == nil {
		t.Error("空配置应返回 error")
	}
	if _, err := p.Send(context.Background(), sampleMsg(), json.RawMessage(`"str"`)); err == nil {
		t.Error("非对象配置应返回 error")
	}
}
