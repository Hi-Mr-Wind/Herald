// official_test.go：官方协议插件（plugins/）的端到端验收测试。
//
// 覆盖：
//   - dingtalk-robot / feishu-robot / wecom-robot（script-js）：
//     httptest 接收端断言 JSON body 形状与 success/retryable 判定；
//   - email：自写极简假 SMTP 服务器断言信封与邮件头（不跨包引用）；
//   - sms-generic：httptest 断言签名字段存在、为 64 位 hex 且可按约定规则复算；
//   - qq-bot：httptest 假 token/消息端点，覆盖"无 token 先换 token"流程，
//     并断言出厂严格 hosts 白名单会拒绝本地 api_base；
//   - 富消息渲染（docs/message-format.md）：markdown/card 分支与降级兜底、
//     附件引用数组透传（webhook payload + 脚本边界 msg.attachments）。
//
// 加载统一走 LoadPluginWith(dir, map[string]plugin.Runtime{"script-js": scriptjs.New()})，
// 目录定位用相对路径 ../../plugins/<id>（go test 工作目录 = 包目录）。
package plugin_test

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/plugin/scriptjs"
)

// ---------------------------------------------------------------------------
// 公共工具
// ---------------------------------------------------------------------------

// pluginDir 返回官方插件目录 ../../plugins/<name>（go test 工作目录 = 包目录）。
func pluginDir(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join("..", "..", "plugins", name)
	if _, err := os.Stat(filepath.Join(dir, "plugin.yaml")); err != nil {
		t.Fatalf("找不到插件目录 %s: %v", dir, err)
	}
	return dir
}

// loadOfficial 用 LoadPluginWith + scriptjs.New() 加载一个官方插件目录。
func loadOfficial(t *testing.T, name string) core.Provider {
	t.Helper()
	return loadPluginFrom(t, pluginDir(t, name))
}

// loadPluginFrom 从任意目录加载插件（qq-bot 测试副本走这里）。
func loadPluginFrom(t *testing.T, dir string) core.Provider {
	t.Helper()
	p, err := plugin.LoadPluginWith(dir, map[string]plugin.Runtime{"script-js": scriptjs.New()})
	if err != nil {
		t.Fatalf("加载插件 %s: %v", dir, err)
	}
	return p
}

// mustSend 执行一次 Send，error 视为测试失败。
func mustSend(t *testing.T, p core.Provider, msg *core.Message, cfg string) *core.SendResult {
	t.Helper()
	res, err := p.Send(context.Background(), msg, json.RawMessage(cfg))
	if err != nil {
		t.Fatalf("Send 报错: %v", err)
	}
	return res
}

// sampleMessage 构造一条最简消息。
func sampleMessage(payload map[string]any) *core.Message {
	return &core.Message{
		Targets: []core.Target{{Kind: "group", ID: "g1"}},
		Payload: payload,
	}
}

// ---------------------------------------------------------------------------
// HTTP 捕获
// ---------------------------------------------------------------------------

// capturedReq 是捕获的一次 HTTP 请求。
type capturedReq struct {
	method string
	path   string
	header http.Header
	body   []byte
}

// capture 线程安全地记录若干请求。
type capture struct {
	mu   sync.Mutex
	reqs []capturedReq
}

func (c *capture) add(r capturedReq) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, r)
}

func (c *capture) all() []capturedReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]capturedReq, len(c.reqs))
	copy(out, c.reqs)
	return out
}

func (c *capture) last() capturedReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reqs) == 0 {
		return capturedReq{}
	}
	return c.reqs[len(c.reqs)-1]
}

// startCapture 启动回固定状态码/响应体的测试服务器并捕获收到的请求。
func startCapture(t *testing.T, status int, respBody string) (*httptest.Server, *capture) {
	t.Helper()
	got := &capture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got.add(capturedReq{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: body})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(respBody))
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

// ---------------------------------------------------------------------------
// 内容回退链（三个机器人插件共用）
// ---------------------------------------------------------------------------

// runContentFallback 校验内容回退链：content 优先 -> title -> "通知"。
// extract 从捕获的 body 中取出实际发送的正文。
func runContentFallback(t *testing.T, p core.Provider, okResp string, extract func(body []byte) string) {
	t.Helper()
	cases := []struct {
		name    string
		payload map[string]any
		want    string
	}{
		{"content 优先", map[string]any{"content": "c", "title": "t"}, "c"},
		{"缺 content 回退 title", map[string]any{"title": "t"}, "t"},
		{"content 为空回退 title", map[string]any{"content": "", "title": "t"}, "t"},
		{"都缺取通知", map[string]any{}, "通知"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, got := startCapture(t, http.StatusOK, okResp)
			cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
			res := mustSend(t, p, sampleMessage(tc.payload), cfg)
			if !res.OK {
				t.Fatalf("期望成功: %+v", res)
			}
			if body := extract(got.last().body); body != tc.want {
				t.Errorf("正文期望 %q，实际 %q\nbody: %s", tc.want, body, got.last().body)
			}
		})
	}
}

// dingtalkContent 取钉钉/企微 body 的正文（text.content）。
func dingtalkContent(body []byte) string {
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	text, _ := m["text"].(map[string]any)
	s, _ := text["content"].(string)
	return s
}

// feishuContent 取飞书 body 的正文（content.text）。
func feishuContent(body []byte) string {
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	content, _ := m["content"].(map[string]any)
	s, _ := content["text"].(string)
	return s
}

// ---------------------------------------------------------------------------
// 1. dingtalk-robot（script-js）
// ---------------------------------------------------------------------------

func TestOfficialDingTalkRobot(t *testing.T) {
	p := loadOfficial(t, "dingtalk-robot")

	t.Run("成功：请求形状与 errcode==0 判定", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"errcode":0,"errmsg":"ok"}`)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := sampleMessage(map[string]any{"content": `告警 "引号" 😀`, "title": "标题"})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}

		req := got.last()
		if req.method != "POST" {
			t.Errorf("method 期望 POST，实际 %q", req.method)
		}
		if v := req.header.Get("Content-Type"); v != "application/json" {
			t.Errorf("Content-Type 期望 application/json，实际 %q", v)
		}
		var body map[string]any
		if err := json.Unmarshal(req.body, &body); err != nil {
			t.Fatalf("body 不是合法 JSON: %v\n%s", err, req.body)
		}
		if body["msgtype"] != "text" {
			t.Errorf("msgtype 期望 text，实际 %v", body["msgtype"])
		}
		text, _ := body["text"].(map[string]any)
		if text == nil || text["content"] != `告警 "引号" 😀` {
			t.Errorf("text.content 不符: %s", req.body)
		}
	})

	t.Run("内容回退链", func(t *testing.T) {
		runContentFallback(t, p, `{"errcode":0,"errmsg":"ok"}`, dingtalkContent)
	})

	t.Run("失败判定", func(t *testing.T) {
		cases := []struct {
			name      string
			status    int
			respBody  string
			wantOK    bool
			wantRetry bool
		}{
			{"errcode 非 0 不可重试", http.StatusOK, `{"errcode":310000,"errmsg":"keywords not in content"}`, false, false},
			{"500 可重试", http.StatusInternalServerError, `{"errcode":1,"errmsg":"sys error"}`, false, true},
			{"429 可重试", http.StatusTooManyRequests, `{"errcode":1,"errmsg":"rate limited"}`, false, true},
			{"200 但非 JSON 不可重试", http.StatusOK, `oops`, false, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, _ := startCapture(t, tc.status, tc.respBody)
				cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
				res := mustSend(t, p, sampleMessage(map[string]any{"content": "x"}), cfg)
				if res.OK != tc.wantOK || res.Retryable != tc.wantRetry {
					t.Errorf("结果不符: %+v", res)
				}
				if !res.OK && res.Error == "" {
					t.Errorf("失败结果应带 error: %+v", res)
				}
			})
		}
	})
}

// ---------------------------------------------------------------------------
// 2. feishu-robot（script-js）
// ---------------------------------------------------------------------------

func TestOfficialFeishuRobot(t *testing.T) {
	p := loadOfficial(t, "feishu-robot")

	t.Run("成功：body 形状与新版 code 判定", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"code":0,"msg":"success"}`)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := sampleMessage(map[string]any{"content": "飞书正文", "title": "标题"})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}

		req := got.last()
		if req.method != "POST" {
			t.Errorf("method 期望 POST，实际 %q", req.method)
		}
		if v := req.header.Get("Content-Type"); v != "application/json" {
			t.Errorf("Content-Type 期望 application/json，实际 %q", v)
		}
		var body map[string]any
		if err := json.Unmarshal(req.body, &body); err != nil {
			t.Fatalf("body 不是合法 JSON: %v\n%s", err, req.body)
		}
		if body["msg_type"] != "text" {
			t.Errorf("msg_type 期望 text，实际 %v", body["msg_type"])
		}
		content, _ := body["content"].(map[string]any)
		if content == nil || content["text"] != "飞书正文" {
			t.Errorf("content.text 不符: %s", req.body)
		}
	})

	t.Run("旧版 StatusCode 兼容", func(t *testing.T) {
		srv, _ := startCapture(t, http.StatusOK, `{"StatusCode":0,"StatusMessage":"success"}`)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		res := mustSend(t, p, sampleMessage(map[string]any{"content": "x"}), cfg)
		if !res.OK {
			t.Fatalf("旧版 StatusCode=0 应判成功: %+v", res)
		}
	})

	t.Run("内容回退链", func(t *testing.T) {
		runContentFallback(t, p, `{"code":0}`, feishuContent)
	})

	t.Run("失败判定", func(t *testing.T) {
		cases := []struct {
			name      string
			status    int
			respBody  string
			wantOK    bool
			wantRetry bool
		}{
			{"code 非 0 不可重试", http.StatusOK, `{"code":19001,"msg":"param invalid"}`, false, false},
			{"500 可重试", http.StatusInternalServerError, `{"code":1,"msg":"sys error"}`, false, true},
			{"429 可重试", http.StatusTooManyRequests, `{"code":1,"msg":"rate limited"}`, false, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, _ := startCapture(t, tc.status, tc.respBody)
				cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
				res := mustSend(t, p, sampleMessage(map[string]any{"content": "x"}), cfg)
				if res.OK != tc.wantOK || res.Retryable != tc.wantRetry {
					t.Errorf("结果不符: %+v", res)
				}
			})
		}
	})
}

// ---------------------------------------------------------------------------
// 3. wecom-robot（script-js，判定与原 declarative 版一致）
// ---------------------------------------------------------------------------

func TestOfficialWecomRobot(t *testing.T) {
	p := loadOfficial(t, "wecom-robot")

	t.Run("成功：请求形状与 errcode==0 判定", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"errcode":0,"errmsg":"ok"}`)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := sampleMessage(map[string]any{"content": "企微正文", "title": "标题"})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}

		req := got.last()
		if req.method != "POST" {
			t.Errorf("method 期望 POST，实际 %q", req.method)
		}
		var body map[string]any
		if err := json.Unmarshal(req.body, &body); err != nil {
			t.Fatalf("body 不是合法 JSON: %v\n%s", err, req.body)
		}
		if body["msgtype"] != "text" {
			t.Errorf("msgtype 期望 text，实际 %v", body["msgtype"])
		}
		text, _ := body["text"].(map[string]any)
		if text == nil || text["content"] != "企微正文" {
			t.Errorf("text.content 不符: %s", req.body)
		}
	})

	t.Run("内容回退链", func(t *testing.T) {
		runContentFallback(t, p, `{"errcode":0,"errmsg":"ok"}`, dingtalkContent)
	})

	t.Run("失败判定", func(t *testing.T) {
		cases := []struct {
			name      string
			status    int
			respBody  string
			wantOK    bool
			wantRetry bool
		}{
			{"errcode 非 0 不可重试", http.StatusOK, `{"errcode":93000,"errmsg":"invalid webhook url"}`, false, false},
			{"500 可重试", http.StatusInternalServerError, `{"errcode":1,"errmsg":"sys error"}`, false, true},
			{"429 可重试", http.StatusTooManyRequests, `{"errcode":1,"errmsg":"rate limited"}`, false, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, _ := startCapture(t, tc.status, tc.respBody)
				cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
				res := mustSend(t, p, sampleMessage(map[string]any{"content": "x"}), cfg)
				if res.OK != tc.wantOK || res.Retryable != tc.wantRetry {
					t.Errorf("结果不符: %+v", res)
				}
			})
		}
	})
}

// ---------------------------------------------------------------------------
// 4. email（script-js，假 SMTP 服务器）
// ---------------------------------------------------------------------------

func TestOfficialEmail(t *testing.T) {
	p := loadOfficial(t, "email")

	t.Run("SMTP 发送：信封与邮件头", func(t *testing.T) {
		fs := startFakeSMTP(t)
		defer fs.close()
		host, port := fs.hostPort(t)
		cfg := fmt.Sprintf(`{"host":%q,"port":%d,"username":"u","password":"p","from":"bot@example.com","tls":"none"}`, host, port)
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := &core.Message{
			Targets: []core.Target{{Kind: "email", ID: "alice@example.com"}},
			Payload: map[string]any{"subject": "推送测试", "text": "hello 世界"},
		}
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		tr := fs.transcript()
		for _, want := range []string{
			"MAIL FROM:<bot@example.com>",
			"RCPT TO:<alice@example.com>",
			"Subject: 推送测试",
			"hello 世界",
		} {
			if !strings.Contains(tr, want) {
				t.Fatalf("SMTP 记录缺少 %q:\n%s", want, tr)
			}
		}
	})

	t.Run("主题/正文回退链", func(t *testing.T) {
		cases := []struct {
			name     string
			payload  map[string]any
			wantSubj string
			wantBody string
		}{
			{"subject/text 优先", map[string]any{"subject": "s", "title": "t", "text": "x", "content": "c"}, "Subject: s", "x"},
			{"缺 subject/text 回退", map[string]any{"title": "t", "content": "c"}, "Subject: t", "c"},
			{"都缺主题取通知", map[string]any{}, "Subject: 通知", ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fs := startFakeSMTP(t)
				defer fs.close()
				host, port := fs.hostPort(t)
				cfg := fmt.Sprintf(`{"host":%q,"port":%d,"from":"bot@example.com","tls":"none"}`, host, port)
				msg := &core.Message{
					Targets: []core.Target{{Kind: "email", ID: "alice@example.com"}},
					Payload: tc.payload,
				}
				res := mustSend(t, p, msg, cfg)
				if !res.OK {
					t.Fatalf("期望成功: %+v", res)
				}
				tr := fs.transcript()
				if !strings.Contains(tr, tc.wantSubj) {
					t.Errorf("主题应含 %q:\n%s", tc.wantSubj, tr)
				}
				if tc.wantBody != "" && !strings.Contains(tr, tc.wantBody) {
					t.Errorf("正文应含 %q:\n%s", tc.wantBody, tr)
				}
			})
		}
	})

	t.Run("异常按不可重试失败返回", func(t *testing.T) {
		// 取一个已关闭的本地端口：连接被拒 → host.smtp.send 抛错 → send.js catch。
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			t.Fatal(err)
		}
		port, err := strconv.Atoi(portStr)
		if err != nil {
			t.Fatal(err)
		}
		cfg := fmt.Sprintf(`{"host":%q,"port":%d,"from":"bot@example.com","tls":"none"}`, host, port)
		msg := &core.Message{
			Targets: []core.Target{{Kind: "email", ID: "alice@example.com"}},
			Payload: map[string]any{"text": "x"},
		}
		res := mustSend(t, p, msg, cfg)
		if res.OK || res.Retryable || res.Error == "" {
			t.Fatalf("期望不可重试失败且带 error，实际 %+v", res)
		}
	})

	t.Run("收件人为空：不发信且给出可操作原因", func(t *testing.T) {
		// 渠道配置齐全但消息没有 targets/target：脚本应直接返回可读失败原因，
		// 而不是让宿主层抛 "smtp.send: opts.to 不能为空"。
		fs := startFakeSMTP(t)
		defer fs.close()
		host, port := fs.hostPort(t)
		cfg := fmt.Sprintf(`{"host":%q,"port":%d,"from":"bot@example.com","tls":"none","default_target":"oncall@example.com"}`, host, port)
		msg := &core.Message{Payload: map[string]any{"text": "x"}}
		res := mustSend(t, p, msg, cfg)
		if res.OK || res.Retryable {
			t.Fatalf("期望不可重试失败，实际 %+v", res)
		}
		for _, want := range []string{"收件人为空", "default_target"} {
			if !strings.Contains(res.Error, want) {
				t.Fatalf("失败原因应含 %q，实际 %q", want, res.Error)
			}
		}
		if tr := fs.transcript(); tr != "" {
			t.Fatalf("收件人为空时不应连接 SMTP，实际记录:\n%s", tr)
		}
	})

	t.Run("tls 缺省 auto：明文端口不降级，报 STARTTLS 并带提示", func(t *testing.T) {
		// 不写 tls → send.js 兜底 auto；假服务器未宣告 STARTTLS，
		// 必须失败而不是退回明文（这条守住"auto 绝不降级"）。
		fs := startFakeSMTP(t)
		defer fs.close()
		host, port := fs.hostPort(t)
		cfg := fmt.Sprintf(`{"host":%q,"port":%d,"from":"bot@example.com"}`, host, port)
		msg := &core.Message{
			Targets: []core.Target{{Kind: "email", ID: "alice@example.com"}},
			Payload: map[string]any{"text": "x"},
		}
		res := mustSend(t, p, msg, cfg)
		if res.OK {
			t.Fatal("服务端不支持 STARTTLS 时不应发送成功（不得降级明文）")
		}
		for _, want := range []string{"STARTTLS", "server.tls=auto"} {
			if !strings.Contains(res.Error, want) {
				t.Fatalf("失败原因应含 %q，实际 %q", want, res.Error)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// 5. sms-generic（script-js）
// ---------------------------------------------------------------------------

func TestOfficialSmsGeneric(t *testing.T) {
	p := loadOfficial(t, "sms-generic")

	t.Run("签名字段：64 位 hex 且可按约定规则复算", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, `{"code":0,"biz_id":"biz-7"}`)
		cfg := fmt.Sprintf(`{"endpoint":%q,"app_key":"ak-1","app_secret":"sk-9","sign_name":"示例签名"}`, srv.URL)
		if err := p.Validate(json.RawMessage(cfg)); err != nil {
			t.Fatalf("配置校验失败: %v", err)
		}
		msg := &core.Message{
			Targets: []core.Target{{Kind: "phone", ID: "13800000000"}},
			Payload: map[string]any{"content": "验证码 1234", "title": "备用"},
		}
		res := mustSend(t, p, msg, cfg)
		if !res.OK || res.ExternalID != "biz-7" {
			t.Fatalf("期望成功且 external_id=biz-7: %+v", res)
		}

		req := got.last()
		var body map[string]any
		if err := json.Unmarshal(req.body, &body); err != nil {
			t.Fatalf("body 不是合法 JSON: %v\n%s", err, req.body)
		}
		sign, _ := body["sign"].(string)
		if raw, err := hex.DecodeString(sign); err != nil || len(raw) != sha256.Size {
			t.Fatalf("sign 期望 64 位 hex，实际 %q", sign)
		}
		if body["app_key"] != "ak-1" || body["phone"] != "13800000000" || body["content"] != "验证码 1234" {
			t.Errorf("参数不符: %s", req.body)
		}
		timestamp, _ := body["timestamp"].(string)
		if timestamp == "" {
			t.Fatalf("timestamp 缺失: %s", req.body)
		}
		// 稳定性：按约定拼接规则 app_key + timestamp + phone + content 复算必须一致。
		mac := hmac.New(sha256.New, []byte("sk-9"))
		mac.Write([]byte("ak-1" + timestamp + "13800000000" + "验证码 1234"))
		if want := hex.EncodeToString(mac.Sum(nil)); sign != want {
			t.Errorf("签名不符\n实际 %s\n期望 %s", sign, want)
		}
	})

	t.Run("内容回退链", func(t *testing.T) {
		cases := []struct {
			name    string
			payload map[string]any
			want    string
		}{
			{"content 优先", map[string]any{"content": "c", "title": "t"}, "c"},
			{"缺 content 回退 title", map[string]any{"title": "t"}, "t"},
			{"都缺取通知", map[string]any{}, "通知"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, got := startCapture(t, http.StatusOK, `{"code":0}`)
				cfg := fmt.Sprintf(`{"endpoint":%q,"app_key":"ak","app_secret":"sk"}`, srv.URL)
				res := mustSend(t, p, sampleMessage(tc.payload), cfg)
				if !res.OK {
					t.Fatalf("期望成功: %+v", res)
				}
				var body map[string]any
				_ = json.Unmarshal(got.last().body, &body)
				if body["content"] != tc.want {
					t.Errorf("content 期望 %q，实际 %v", tc.want, body["content"])
				}
			})
		}
	})

	t.Run("失败判定", func(t *testing.T) {
		cases := []struct {
			name      string
			status    int
			respBody  string
			wantOK    bool
			wantRetry bool
			wantExt   string
		}{
			{"业务 code 非 0 不可重试", http.StatusOK, `{"code":500,"biz_id":"","msg":"rejected"}`, false, false, ""},
			{"503 可重试", http.StatusServiceUnavailable, `{"code":1}`, false, true, ""},
			{"429 可重试", http.StatusTooManyRequests, `{"code":1}`, false, true, ""},
			{"成功缺 biz_id 时 external_id 为空", http.StatusOK, `{"code":0}`, true, false, ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, _ := startCapture(t, tc.status, tc.respBody)
				cfg := fmt.Sprintf(`{"endpoint":%q,"app_key":"ak","app_secret":"sk"}`, srv.URL)
				res := mustSend(t, p, sampleMessage(map[string]any{"content": "x"}), cfg)
				if res.OK != tc.wantOK || res.Retryable != tc.wantRetry || res.ExternalID != tc.wantExt {
					t.Errorf("结果不符: %+v", res)
				}
				if !res.OK && res.Error == "" {
					t.Errorf("失败结果应带 error: %+v", res)
				}
			})
		}
	})
}

// ---------------------------------------------------------------------------
// 6. qq-bot（script-js）
// ---------------------------------------------------------------------------

func TestOfficialQQBot(t *testing.T) {
	// 出厂目录保持严格白名单；测试副本仅放宽 hosts 一行（仅测试副本放宽，出厂配置保持严格）。
	strictDir := pluginDir(t, "qq-bot")
	testDir := widenHostsCopy(t, strictDir, "127.0.0.1")
	p := loadPluginFrom(t, testDir)

	t.Run("无 access_token：先换 token 再发消息", func(t *testing.T) {
		srv, got := startQQFake(t,
			http.StatusOK, `{"access_token":"tok-1","expires_in":7200}`,
			http.StatusOK, `{"id":"m-1","timestamp":"1700000000"}`)
		cfg := fmt.Sprintf(`{"app_id":"app-1","client_secret":"sec-1","api_base":%q}`, srv.URL)
		msg := &core.Message{
			Targets: []core.Target{{Kind: "group", ID: "G_OPENID_1"}},
			Payload: map[string]any{"content": "你好 QQ"},
		}
		res := mustSend(t, p, msg, cfg)
		if !res.OK || res.ExternalID != "m-1" {
			t.Fatalf("期望成功且 external_id=m-1: %+v", res)
		}

		reqs := got.all()
		if len(reqs) != 2 {
			t.Fatalf("期望 2 个请求（换 token + 发消息），实际 %d:\n%+v", len(reqs), reqs)
		}
		tok := reqs[0]
		if tok.method != "POST" || tok.path != "/app/getAppAccessToken" {
			t.Errorf("token 请求应为 POST /app/getAppAccessToken，实际 %s %s", tok.method, tok.path)
		}
		var tokBody map[string]any
		if err := json.Unmarshal(tok.body, &tokBody); err != nil {
			t.Fatalf("token 请求体不是 JSON: %v", err)
		}
		if tokBody["appId"] != "app-1" || tokBody["clientSecret"] != "sec-1" {
			t.Errorf("换 token 请求体不符: %s", tok.body)
		}

		msgReq := reqs[1]
		if msgReq.path != "/v2/groups/G_OPENID_1/messages" {
			t.Errorf("消息路径不符: %s", msgReq.path)
		}
		if v := msgReq.header.Get("Authorization"); v != "QQBot tok-1" {
			t.Errorf("Authorization 期望 QQBot tok-1，实际 %q", v)
		}
		var msgBody map[string]any
		if err := json.Unmarshal(msgReq.body, &msgBody); err != nil {
			t.Fatalf("消息体不是 JSON: %v", err)
		}
		if msgBody["msg_type"] != float64(0) || msgBody["content"] != "你好 QQ" {
			t.Errorf("消息体不符: %s", msgReq.body)
		}
	})

	t.Run("已配置 access_token：跳过换取", func(t *testing.T) {
		srv, got := startQQFake(t,
			http.StatusOK, `{"access_token":"tok-1"}`,
			http.StatusOK, `{"id":"m-2","timestamp":"t"}`)
		cfg := fmt.Sprintf(`{"app_id":"app-1","client_secret":"sec-1","access_token":"tok-direct","api_base":%q}`, srv.URL)
		msg := &core.Message{
			Targets: []core.Target{{Kind: "group", ID: "G2"}},
			Payload: map[string]any{"title": "标题消息"},
		}
		res := mustSend(t, p, msg, cfg)
		if !res.OK || res.ExternalID != "m-2" {
			t.Fatalf("期望成功且 external_id=m-2: %+v", res)
		}
		reqs := got.all()
		if len(reqs) != 1 {
			t.Fatalf("配置 access_token 后应跳过换取，实际 %d 个请求", len(reqs))
		}
		if v := reqs[0].header.Get("Authorization"); v != "QQBot tok-direct" {
			t.Errorf("Authorization 期望 QQBot tok-direct，实际 %q", v)
		}
		var body map[string]any
		_ = json.Unmarshal(reqs[0].body, &body)
		if body["content"] != "标题消息" {
			t.Errorf("content 应回退 title: %s", reqs[0].body)
		}
	})

	t.Run("换 token 业务失败不可重试", func(t *testing.T) {
		srv, _ := startQQFake(t,
			http.StatusOK, `{"code":100016,"message":"appid/secret 错"}`,
			http.StatusOK, `{}`)
		cfg := fmt.Sprintf(`{"app_id":"app-1","client_secret":"sec-1","api_base":%q}`, srv.URL)
		res := mustSend(t, p, sampleMessage(map[string]any{"content": "x"}), cfg)
		if res.OK || res.Retryable {
			t.Fatalf("业务失败应不可重试: %+v", res)
		}
		if !strings.Contains(res.Error, "100016") {
			t.Errorf("error 应带 code 100016: %q", res.Error)
		}
	})

	t.Run("消息失败判定", func(t *testing.T) {
		cases := []struct {
			name      string
			status    int
			respBody  string
			wantRetry bool
			wantErr   string
		}{
			{"40054003 机器人不在群不可重试", http.StatusOK, `{"err_code":40054003,"message":"机器人不在群"}`, false, "40054003"},
			{"40034100 主动消息超频可重试", http.StatusOK, `{"err_code":40034100,"message":"主动消息超频"}`, true, "40034100"},
			{"429 可重试", http.StatusTooManyRequests, `{"message":"rate limited"}`, true, ""},
			{"500 可重试", http.StatusInternalServerError, `{"message":"sys error"}`, true, ""},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv, _ := startQQFake(t,
					http.StatusOK, `{"access_token":"tok-1"}`,
					tc.status, tc.respBody)
				cfg := fmt.Sprintf(`{"app_id":"app-1","client_secret":"sec-1","api_base":%q}`, srv.URL)
				res := mustSend(t, p, sampleMessage(map[string]any{"content": "x"}), cfg)
				if res.OK || res.Retryable != tc.wantRetry {
					t.Errorf("结果不符: %+v", res)
				}
				if tc.wantErr != "" && !strings.Contains(res.Error, tc.wantErr) {
					t.Errorf("error 应含 %q: %q", tc.wantErr, res.Error)
				}
			})
		}
	})

	t.Run("出厂严格 hosts 拒绝本地 api_base", func(t *testing.T) {
		sp := loadOfficial(t, "qq-bot") // 正式目录：hosts 只有 api.bot.qq.com
		srv, got := startQQFake(t,
			http.StatusOK, `{"access_token":"tok-1"}`,
			http.StatusOK, `{"id":"m-3"}`)
		cfg := fmt.Sprintf(`{"app_id":"app-1","client_secret":"sec-1","api_base":%q}`, srv.URL)
		msg := sampleMessage(map[string]any{"content": "x"})
		res, err := sp.Send(context.Background(), msg, json.RawMessage(cfg))
		if err == nil {
			t.Fatalf("期望白名单拒绝抛错，实际 res=%+v", res)
		}
		if !strings.Contains(err.Error(), "白名单") {
			t.Fatalf("错误应含白名单拒绝信息: %v", err)
		}
		if n := len(got.all()); n != 0 {
			t.Fatalf("出站应被白名单拦截，实际发出 %d 个请求", n)
		}
	})
}

// widenHostsCopy 把插件目录复制到临时目录并放宽 plugin.yaml 的 hosts 白名单。
// 仅测试副本放宽（只做 hosts 一行文本替换），出厂配置保持严格。
func widenHostsCopy(t *testing.T, srcDir, extra string) string {
	t.Helper()
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		t.Fatalf("读取插件目录: %v", err)
	}
	dst := t.TempDir()
	oldLine := `hosts: ["api.bot.qq.com"]`
	newLine := fmt.Sprintf(`hosts: ["api.bot.qq.com", %q]`, extra)
	replaced := false
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(srcDir, e.Name()))
		if err != nil {
			t.Fatalf("读取 %s: %v", e.Name(), err)
		}
		if e.Name() == "plugin.yaml" {
			s := string(data)
			if !strings.Contains(s, oldLine) {
				t.Fatalf("plugin.yaml 未找到 %s 行，白名单改写失败", oldLine)
			}
			data = []byte(strings.Replace(s, oldLine, newLine, 1))
			replaced = true
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), data, 0o644); err != nil {
			t.Fatalf("写入测试副本 %s: %v", e.Name(), err)
		}
	}
	if !replaced {
		t.Fatal("plugin.yaml 白名单改写未生效")
	}
	return dst
}

// startQQFake 启动极简 QQ 机器人 API 假服务：token 端点 + 消息端点，记录全部请求。
func startQQFake(t *testing.T, tokenStatus int, tokenBody string, msgStatus int, msgBody string) (*httptest.Server, *capture) {
	t.Helper()
	got := &capture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got.add(capturedReq{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: body})
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/app/getAppAccessToken" {
			w.WriteHeader(tokenStatus)
			_, _ = w.Write([]byte(tokenBody))
			return
		}
		w.WriteHeader(msgStatus)
		_, _ = w.Write([]byte(msgBody))
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

// ---------------------------------------------------------------------------
// 极简假 SMTP 服务器（自写实现，不跨包引用）：按行应答
// EHLO/AUTH/MAIL/RCPT/DATA/QUIT，记录全部流量供断言。
// ---------------------------------------------------------------------------

type fakeSMTP struct {
	ln  net.Listener
	wg  sync.WaitGroup
	mu  sync.Mutex
	buf strings.Builder
}

func startFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	fs := &fakeSMTP{ln: ln}
	fs.wg.Add(1)
	go func() {
		defer fs.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			fs.wg.Add(1)
			go func() {
				defer fs.wg.Done()
				fs.handle(conn)
			}()
		}
	}()
	return fs
}

// hostPort 返回假 SMTP 的监听地址与端口。
func (s *fakeSMTP) hostPort(t *testing.T) (string, int) {
	t.Helper()
	host, portStr, err := net.SplitHostPort(s.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func (s *fakeSMTP) close() {
	_ = s.ln.Close()
	s.wg.Wait()
}

func (s *fakeSMTP) record(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.WriteString(line)
	s.buf.WriteByte('\n')
}

func (s *fakeSMTP) transcript() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *fakeSMTP) handle(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	bw := bufio.NewWriter(c)
	reply := func(line string) {
		_, _ = bw.WriteString(line + "\r\n")
		_ = bw.Flush()
	}
	reply("220 fake.smtp ESMTP")

	inData := false
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		s.record(line)
		if inData {
			if line == "." {
				inData = false
				reply("250 OK")
			}
			continue
		}
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			reply("250-fake.smtp")
			reply("250-AUTH PLAIN")
			reply("250 OK")
		case strings.HasPrefix(upper, "HELO"):
			reply("250 fake.smtp")
		case strings.HasPrefix(upper, "AUTH"):
			reply("235 2.7.0 Authentication successful")
		case strings.HasPrefix(upper, "MAIL"), strings.HasPrefix(upper, "RCPT"), strings.HasPrefix(upper, "RSET"):
			reply("250 OK")
		case strings.HasPrefix(upper, "DATA"):
			inData = true
			reply("354 End data with <CR><LF>.<CR><LF>")
		case strings.HasPrefix(upper, "QUIT"):
			reply("221 Bye")
			return
		default:
			reply("502 5.5.2 Command not implemented")
		}
	}
}

// ---------------------------------------------------------------------------
// 7. 富消息渲染（docs/message-format.md：markdown/card 分支 + 降级兜底）
// ---------------------------------------------------------------------------

// TestOfficialDingTalkRich 钉钉 markdown 分支：
// payload.markdown（或 format=markdown/card）→ msgtype=markdown，title/text 正确；
// card.image 内嵌 ![](url)、card.link 降级链接行、attachments 链接列表；
// 无 markdown/card → text 消息不变。
func TestOfficialDingTalkRich(t *testing.T) {
	p := loadOfficial(t, "dingtalk-robot")
	okResp := `{"errcode":0,"errmsg":"ok"}`

	t.Run("markdown 分支：msgtype=markdown 且 title/text 正确", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, okResp)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		msg := sampleMessage(map[string]any{"title": "标题", "content": "正文", "markdown": "**加粗**"})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body map[string]any
		if err := json.Unmarshal(got.last().body, &body); err != nil {
			t.Fatalf("body 不是合法 JSON: %v\n%s", err, got.last().body)
		}
		if body["msgtype"] != "markdown" {
			t.Fatalf("msgtype 期望 markdown，实际 %v: %s", body["msgtype"], got.last().body)
		}
		md, _ := body["markdown"].(map[string]any)
		if md == nil || md["title"] != "标题" || md["text"] != "**加粗**" {
			t.Errorf("markdown.title/text 不符: %s", got.last().body)
		}
	})

	t.Run("card 与附件追加：图片行/链接行/附件列表", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, okResp)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		msg := &core.Message{
			Targets: []core.Target{{Kind: "group", ID: "g1"}},
			Payload: map[string]any{
				"title":    "标题",
				"content":  "正文",
				"markdown": "m",
				"card": map[string]any{
					"image":     "https://img/x.png",
					"link":      "https://l",
					"link_text": "看板",
				},
			},
			Attachments: []core.Attachment{{Type: "file", URL: "https://files/a.pdf", Name: "日报.pdf"}},
		}
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body map[string]any
		_ = json.Unmarshal(got.last().body, &body)
		md, _ := body["markdown"].(map[string]any)
		want := "m\n![](https://img/x.png)\n[看板](https://l)\n[日报.pdf](https://files/a.pdf)"
		if md == nil || md["text"] != want {
			t.Errorf("markdown.text 期望 %q，实际 %v", want, md)
		}
	})

	t.Run("format=markdown 无 payload.markdown：content 当 markdown 正文", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, okResp)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		msg := &core.Message{
			Targets: []core.Target{{Kind: "group", ID: "g1"}},
			Format:  "markdown",
			Payload: map[string]any{"content": "纯文本正文"},
		}
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body map[string]any
		_ = json.Unmarshal(got.last().body, &body)
		md, _ := body["markdown"].(map[string]any)
		if body["msgtype"] != "markdown" || md == nil || md["text"] != "纯文本正文" {
			t.Errorf("format=markdown 应发 markdown 消息: %s", got.last().body)
		}
		if md["title"] != "纯文本正文" { // title 缺省取纯文本首行
			t.Errorf("markdown.title 期望纯文本首行，实际 %v", md["title"])
		}
	})

	t.Run("无 markdown/card → text 消息不变", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, okResp)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		msg := sampleMessage(map[string]any{"title": "标题", "content": "正文"})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body map[string]any
		_ = json.Unmarshal(got.last().body, &body)
		if body["msgtype"] != "text" {
			t.Fatalf("msgtype 期望 text，实际 %v: %s", body["msgtype"], got.last().body)
		}
		text, _ := body["text"].(map[string]any)
		if text == nil || text["content"] != "正文" {
			t.Errorf("text.content 不符: %s", got.last().body)
		}
	})
}

// TestOfficialFeishuRich 飞书 interactive 分支：
// card/markdown → msg_type=interactive，元素顺序固定 markdown → img → action；
// 无 → text 消息不变。
func TestOfficialFeishuRich(t *testing.T) {
	p := loadOfficial(t, "feishu-robot")
	okResp := `{"code":0,"msg":"success"}`

	t.Run("card → interactive 卡片：元素顺序 markdown/img/action", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, okResp)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		msg := sampleMessage(map[string]any{
			"title":    "标题",
			"content":  "正文",
			"markdown": "**加粗**",
			"card": map[string]any{
				"image":     "https://img/x.png",
				"link":      "https://l",
				"link_text": "查看变更清单",
			},
		})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body map[string]any
		if err := json.Unmarshal(got.last().body, &body); err != nil {
			t.Fatalf("body 不是合法 JSON: %v\n%s", err, got.last().body)
		}
		if body["msg_type"] != "interactive" {
			t.Fatalf("msg_type 期望 interactive，实际 %v: %s", body["msg_type"], got.last().body)
		}
		card, _ := body["card"].(map[string]any)
		if card == nil {
			t.Fatalf("缺少 card: %s", got.last().body)
		}
		if wide, _ := card["config"].(map[string]any); wide == nil || wide["wide_screen_mode"] != true {
			t.Errorf("card.config.wide_screen_mode 应为 true: %s", got.last().body)
		}
		header, _ := card["header"].(map[string]any)
		htitle, _ := header["title"].(map[string]any)
		if htitle == nil || htitle["tag"] != "plain_text" || htitle["content"] != "标题" {
			t.Errorf("card.header.title 不符: %s", got.last().body)
		}
		elements, _ := card["elements"].([]any)
		if len(elements) != 3 {
			t.Fatalf("elements 期望 3 个（markdown/img/action），实际 %d: %s", len(elements), got.last().body)
		}
		e0, _ := elements[0].(map[string]any)
		if e0["tag"] != "markdown" || e0["text"] != "**加粗**" {
			t.Errorf("elements[0] 应为 markdown 元素且 text=**加粗**: %v", e0)
		}
		e1, _ := elements[1].(map[string]any)
		img, _ := e1["img"].(map[string]any)
		alt, _ := img["alt"].(map[string]any)
		if e1["tag"] != "img" || img == nil || img["src"] != "https://img/x.png" {
			t.Errorf("elements[1] 应为 img 元素且 src 正确: %v", e1)
		}
		if alt == nil || alt["tag"] != "plain_text" || alt["content"] != "标题" {
			t.Errorf("img.alt 不符: %v", img)
		}
		e2, _ := elements[2].(map[string]any)
		actions, _ := e2["actions"].([]any)
		if e2["tag"] != "action" || len(actions) != 1 {
			t.Fatalf("elements[2] 应为 action 元素且含 1 个按钮: %v", e2)
		}
		btn, _ := actions[0].(map[string]any)
		btext, _ := btn["text"].(map[string]any)
		if btn["tag"] != "button" || btext == nil || btext["content"] != "查看变更清单" ||
			btn["url"] != "https://l" || btn["type"] != "primary" {
			t.Errorf("按钮形状不符: %v", btn)
		}
	})

	t.Run("仅 markdown → interactive 单元素", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, okResp)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		msg := sampleMessage(map[string]any{"title": "标题", "markdown": "# 报告"})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body map[string]any
		_ = json.Unmarshal(got.last().body, &body)
		card, _ := body["card"].(map[string]any)
		elements, _ := card["elements"].([]any)
		if body["msg_type"] != "interactive" || len(elements) != 1 {
			t.Fatalf("仅 markdown 应为单元素 interactive: %s", got.last().body)
		}
		if e0, _ := elements[0].(map[string]any); e0["tag"] != "markdown" || e0["text"] != "# 报告" {
			t.Errorf("elements[0] 不符: %v", e0)
		}
	})

	t.Run("无 markdown/card → text 消息不变", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, okResp)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		msg := sampleMessage(map[string]any{"title": "标题", "content": "正文"})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body map[string]any
		_ = json.Unmarshal(got.last().body, &body)
		content, _ := body["content"].(map[string]any)
		if body["msg_type"] != "text" || content == nil || content["text"] != "正文" {
			t.Errorf("text 消息形状不符: %s", got.last().body)
		}
	})
}

// TestOfficialWecomRich 企微 markdown 分支：
// payload.markdown（或 format=markdown/card）→ msgtype=markdown，markdown.content 正确
// （card.image 降级 [图片](url)、card.link 降级链接行、attachments 链接列表）；
// 无 → text 消息不变。
func TestOfficialWecomRich(t *testing.T) {
	p := loadOfficial(t, "wecom-robot")
	okResp := `{"errcode":0,"errmsg":"ok"}`

	t.Run("markdown 分支：msgtype=markdown 且 content 正确", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, okResp)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		msg := &core.Message{
			Targets: []core.Target{{Kind: "group", ID: "g1"}},
			Payload: map[string]any{
				"title":    "标题",
				"content":  "正文",
				"markdown": "**加粗**",
				"card":     map[string]any{"image": "https://img/x.png", "link": "https://l"},
			},
			Attachments: []core.Attachment{{Type: "file", URL: "https://files/a.pdf", Name: "日报.pdf"}},
		}
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body map[string]any
		if err := json.Unmarshal(got.last().body, &body); err != nil {
			t.Fatalf("body 不是合法 JSON: %v\n%s", err, got.last().body)
		}
		if body["msgtype"] != "markdown" {
			t.Fatalf("msgtype 期望 markdown，实际 %v: %s", body["msgtype"], got.last().body)
		}
		md, _ := body["markdown"].(map[string]any)
		// 企微 markdown 不支持图片语法 → card.image 降级 [图片](url) 链接行。
		want := "**加粗**\n[图片](https://img/x.png)\n[查看详情](https://l)\n[日报.pdf](https://files/a.pdf)"
		if md == nil || md["content"] != want {
			t.Errorf("markdown.content 期望 %q，实际 %v", want, md)
		}
	})

	t.Run("无 markdown/card → text 消息不变", func(t *testing.T) {
		srv, got := startCapture(t, http.StatusOK, okResp)
		cfg := fmt.Sprintf(`{"webhook":%q}`, srv.URL)
		msg := sampleMessage(map[string]any{"title": "标题", "content": "正文"})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body map[string]any
		_ = json.Unmarshal(got.last().body, &body)
		text, _ := body["text"].(map[string]any)
		if body["msgtype"] != "text" || text == nil || text["content"] != "正文" {
			t.Errorf("text 消息形状不符: %s", got.last().body)
		}
	})
}

// TestOfficialEmailRich 邮件 HTML 正文：
// <h2>title</h2> + markdown 极简转换（#→h3、**→<b>）+ card.image <img> +
// card.link 按钮行 <a> + attachments <a> 链接列表；text/plain 回退 = content + 链接罗列。
func TestOfficialEmailRich(t *testing.T) {
	p := loadOfficial(t, "email")

	t.Run("HTML 正文与纯文本回退", func(t *testing.T) {
		fs := startFakeSMTP(t)
		defer fs.close()
		host, port := fs.hostPort(t)
		cfg := fmt.Sprintf(`{"host":%q,"port":%d,"from":"bot@example.com","tls":"none"}`, host, port)
		msg := &core.Message{
			Targets: []core.Target{{Kind: "email", ID: "alice@example.com"}},
			Format:  "card",
			Payload: map[string]any{
				"subject":  "发布完成",
				"title":    "发布完成",
				"content":  "v1.4.2 已全量",
				"markdown": "# 日报\n**加粗** 正文",
				"card": map[string]any{
					"image":     "https://img/x.png",
					"link":      "https://l",
					"link_text": "查看变更清单",
				},
			},
			Attachments: []core.Attachment{{
				Type: "file", URL: "https://files/a.pdf", Name: "日报.pdf", MIME: "application/pdf", Size: 42,
			}},
		}
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		tr := fs.transcript()
		for _, want := range []string{
			"Subject: 发布完成",
			"<h2>发布完成</h2>",                            // title 标题
			"<h3>日报</h3>",                              // markdown # → h3
			"<b>加粗</b>",                                // markdown ** → <b>
			`<img src="https://img/x.png"`,             // card.image → <img>
			`<a href="https://l">查看变更清单</a>`,           // card.link → 按钮行 <a>
			`<a href="https://files/a.pdf">日报.pdf</a>`, // attachments → <a> 文件名
			"v1.4.2 已全量",                               // text/plain 回退 = content
			"查看变更清单: https://l",                        // text/plain 链接罗列
			"日报.pdf: https://files/a.pdf",
		} {
			if !strings.Contains(tr, want) {
				t.Errorf("SMTP 记录缺少 %q:\n%s", want, tr)
			}
		}
	})

	t.Run("降级文本：无 markdown/card 只发纯文本正文", func(t *testing.T) {
		fs := startFakeSMTP(t)
		defer fs.close()
		host, port := fs.hostPort(t)
		cfg := fmt.Sprintf(`{"host":%q,"port":%d,"from":"bot@example.com","tls":"none"}`, host, port)
		msg := sampleMessage(map[string]any{"title": "标题", "content": "只有正文"})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		tr := fs.transcript()
		if !strings.Contains(tr, "只有正文") {
			t.Errorf("纯文本正文缺失:\n%s", tr)
		}
		if strings.Contains(tr, "<img") || strings.Contains(tr, "<h3>") {
			t.Errorf("无 card/markdown 不应出现 <img>/<h3>:\n%s", tr)
		}
	})
}

// ---------------------------------------------------------------------------
// 8. 附件引用数组透传（webhook payload 透传 + 脚本边界 msg.attachments）
// ---------------------------------------------------------------------------

// TestOfficialAttachmentsPassthrough 附件只传引用：
// webhook 把 payload.attachments 原样透传；脚本边界 msg.attachments 完整到达
// （序列化后为小写 json 形状 {type,url,name,mime,size}）。
func TestOfficialAttachmentsPassthrough(t *testing.T) {
	t.Run("webhook 透传 payload.attachments 引用数组", func(t *testing.T) {
		p := loadOfficial(t, "webhook")
		srv, got := startCapture(t, http.StatusOK, `{"ok":true}`)
		cfg := fmt.Sprintf(`{"endpoint":%q}`, srv.URL)
		att := map[string]any{
			"type": "file", "url": "https://files/a.pdf",
			"name": "日报.pdf", "mime": "application/pdf", "size": float64(42),
		}
		msg := sampleMessage(map[string]any{
			"content":     "见附件",
			"attachments": []any{att},
		})
		res := mustSend(t, p, msg, cfg)
		if !res.OK {
			t.Fatalf("期望成功: %+v", res)
		}
		var body struct {
			Payload struct {
				Attachments []map[string]any `json:"attachments"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(got.last().body, &body); err != nil {
			t.Fatalf("body 不是合法 JSON: %v\n%s", err, got.last().body)
		}
		if len(body.Payload.Attachments) != 1 {
			t.Fatalf("attachments 期望 1 项，实际 %d: %s", len(body.Payload.Attachments), got.last().body)
		}
		got0 := body.Payload.Attachments[0]
		for k, want := range att {
			if got0[k] != want {
				t.Errorf("attachments[0].%s 期望 %v，实际 %v\nbody: %s", k, want, got0[k], got.last().body)
			}
		}
	})

	t.Run("脚本边界 msg.attachments 形状", func(t *testing.T) {
		src := `function send(msg, cfg, host) {
            return { ok: true, external_id: host.json.encode(msg.attachments) };
        }`
		prog, err := scriptjs.New().Compile("probe.js", []byte(src), plugin.Caps{}, plugin.Limits{Timeout: 5 * time.Second})
		if err != nil {
			t.Fatalf("编译脚本: %v", err)
		}
		res, err := prog.Send(context.Background(), plugin.ScriptMessage{
			Target: "g1",
			Attachments: []core.Attachment{{
				Type: "file", URL: "https://files/a.pdf", Name: "日报.pdf", MIME: "application/pdf", Size: 42,
			}},
		}, nil)
		if err != nil || !res.OK {
			t.Fatalf("脚本执行失败: res=%+v err=%v", res, err)
		}
		var atts []map[string]any
		if err := json.Unmarshal([]byte(res.ExternalID), &atts); err != nil {
			t.Fatalf("external_id 不是附件 JSON: %v\n%s", err, res.ExternalID)
		}
		if len(atts) != 1 {
			t.Fatalf("attachments 期望 1 项，实际 %d: %s", len(atts), res.ExternalID)
		}
		want := map[string]any{
			"type": "file", "url": "https://files/a.pdf",
			"name": "日报.pdf", "mime": "application/pdf", "size": float64(42),
		}
		for k, w := range want {
			if atts[0][k] != w {
				t.Errorf("msg.attachments[0].%s 期望 %v，实际 %v\n%s", k, w, atts[0][k], res.ExternalID)
			}
		}
	})
}
