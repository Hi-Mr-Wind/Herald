package scriptjs

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/plugin"
)

// 编译测试脚本，失败即 Fatal。
func compile(t *testing.T, src string, caps plugin.Caps, lim plugin.Limits) plugin.ScriptProgram {
	t.Helper()
	p, err := New().Compile("test.js", []byte(src), caps, lim)
	if err != nil {
		t.Fatalf("Compile 失败: %v", err)
	}
	return p
}

// 执行一次 Send，脚本报错即 Fatal。
func mustSend(t *testing.T, p plugin.ScriptProgram, msg plugin.ScriptMessage, cfg string) *plugin.ScriptResult {
	t.Helper()
	res, err := p.Send(context.Background(), msg, json.RawMessage(cfg))
	if err != nil {
		t.Fatalf("Send 报错: %v", err)
	}
	return res
}

// 1. 成功：脚本用 host.http.post 发 JSON，httptest 断言收到的 body/header，返回 ok+external_id。
func TestSendHTTPPostSuccess(t *testing.T) {
	var gotBody, gotAuth, gotCT, gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody, gotAuth, gotCT, gotURL = string(b), r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"request_id":"req-1"}`)
	}))
	defer srv.Close()

	src := `
function send(msg, config, host) {
	var resp = host.http.post(config.endpoint + "/hook", {
		headers: { Authorization: "key=" + config.api_key },
		json: { to: msg.target, title: msg.payload.title },
	});
	if (resp.status === 200 && resp.json && resp.json.request_id) {
		return { ok: true, external_id: resp.json.request_id };
	}
	return { ok: false, retryable: resp.status >= 500, error: "HTTP " + resp.status };
}
`
	p := compile(t, src, plugin.Caps{HTTP: true}, plugin.Limits{Timeout: 5 * time.Second})
	msg := plugin.ScriptMessage{
		Target:    "u1",
		Payload:   map[string]any{"title": "hi"},
		Variables: map[string]string{"tenant": "acme"},
		Priority:  "high",
	}
	cfg := fmt.Sprintf(`{"endpoint":%q,"api_key":"s3cret"}`, srv.URL)

	res := mustSend(t, p, msg, cfg)
	if !res.OK {
		t.Fatalf("期望成功: %+v", res)
	}
	if res.ExternalID != "req-1" {
		t.Fatalf("external_id 不符: %+v", res)
	}

	// httptest 侧断言收到的请求
	if gotURL != "/hook" {
		t.Fatalf("URL 不符: %q", gotURL)
	}
	if gotAuth != "key=s3cret" {
		t.Fatalf("Authorization 不符: %q", gotAuth)
	}
	if gotCT != "application/json" {
		t.Fatalf("Content-Type 不符: %q", gotCT)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(gotBody), &body); err != nil {
		t.Fatalf("body 不是 JSON: %q", gotBody)
	}
	if body["to"] != "u1" || body["title"] != "hi" {
		t.Fatalf("body 内容不符: %s", gotBody)
	}
}

// 2. 5xx：脚本按响应判定返回 {ok:false, retryable:true}，宿主原样透传。
func TestSend5xxRetryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, "bad gateway")
	}))
	defer srv.Close()

	src := `
function send(msg, config, host) {
	var resp = host.http.get(config.endpoint);
	if (resp.status >= 500) {
		return { ok: false, retryable: true, error: "HTTP " + resp.status };
	}
	return { ok: true };
}
`
	p := compile(t, src, plugin.Caps{HTTP: true}, plugin.Limits{Timeout: 5 * time.Second})
	res := mustSend(t, p, plugin.ScriptMessage{}, fmt.Sprintf(`{"endpoint":%q}`, srv.URL))
	if res.OK {
		t.Fatalf("期望失败: %+v", res)
	}
	if !res.Retryable {
		t.Fatalf("期望可重试透传: %+v", res)
	}
	if res.Error != "HTTP 502" {
		t.Fatalf("error 不符: %+v", res)
	}
}

// 3. 异常与契约错误：JS 抛异常/返回值缺 ok/字段类型不符 → error；
// 语法错误与无 send 函数 → Compile 报错。
func TestScriptErrors(t *testing.T) {
	lim := plugin.Limits{Timeout: 2 * time.Second}

	t.Run("JS抛异常", func(t *testing.T) {
		p := compile(t, `function send(){ throw new Error("boom"); }`, plugin.Caps{}, lim)
		_, err := p.Send(context.Background(), plugin.ScriptMessage{}, nil)
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("期望含 boom 的 error: %v", err)
		}
	})
	t.Run("返回值缺ok", func(t *testing.T) {
		p := compile(t, `function send(){ return { external_id: "x" }; }`, plugin.Caps{}, lim)
		_, err := p.Send(context.Background(), plugin.ScriptMessage{}, nil)
		if err == nil || !strings.Contains(err.Error(), "ok") {
			t.Fatalf("期望缺 ok 的 error: %v", err)
		}
	})
	t.Run("字段类型不符", func(t *testing.T) {
		p := compile(t, `function send(){ return { ok: "yes" }; }`, plugin.Caps{}, lim)
		_, err := p.Send(context.Background(), plugin.ScriptMessage{}, nil)
		if err == nil || !strings.Contains(err.Error(), "类型不符") {
			t.Fatalf("期望类型不符 error: %v", err)
		}
	})
	t.Run("返回非对象", func(t *testing.T) {
		p := compile(t, `function send(){ return 42; }`, plugin.Caps{}, lim)
		_, err := p.Send(context.Background(), plugin.ScriptMessage{}, nil)
		if err == nil || !strings.Contains(err.Error(), "不是对象") {
			t.Fatalf("期望非对象 error: %v", err)
		}
	})
	t.Run("语法错误Compile报错", func(t *testing.T) {
		_, err := New().Compile("bad.js", []byte("function send( {"), plugin.Caps{}, lim)
		if err == nil {
			t.Fatal("语法错误应导致 Compile 失败")
		}
	})
	t.Run("无send函数Compile报错", func(t *testing.T) {
		_, err := New().Compile("nosend.js", []byte("function other(){ return 1; }"), plugin.Caps{}, lim)
		if err == nil || !strings.Contains(err.Error(), "send") {
			t.Fatalf("期望缺少 send 的 error: %v", err)
		}
	})
}

// 4. 超时：死循环脚本在 lim.Timeout=50ms 被中断，返回可重试失败且耗时远小于 2s。
func TestTimeoutInfiniteLoop(t *testing.T) {
	p := compile(t, `function send(){ while(true){} }`, plugin.Caps{}, plugin.Limits{Timeout: 50 * time.Millisecond})
	start := time.Now()
	res, err := p.Send(context.Background(), plugin.ScriptMessage{}, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("超时应返回结果而非 error: %v", err)
	}
	if res.OK || !res.Retryable {
		t.Fatalf("期望 OK=false/Retryable=true: %+v", res)
	}
	if !strings.Contains(res.Error, "中断") {
		t.Fatalf("错误文案不符: %+v", res)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("中断耗时过长: %v", elapsed)
	}
}

// 5. 权限：caps.HTTP=false 时 host.http 为 undefined；AllowedHosts 不匹配抛错。
func TestCapsAndAllowedHosts(t *testing.T) {
	lim := plugin.Limits{Timeout: 5 * time.Second}

	t.Run("未授权能力为undefined", func(t *testing.T) {
		src := `
function send(msg, config, host) {
	return { ok: typeof host.http === "undefined", external_id: typeof host.crypto };
}
`
		p := compile(t, src, plugin.Caps{}, lim) // HTTP/Crypto 均未授权
		res := mustSend(t, p, plugin.ScriptMessage{}, "")
		if !res.OK {
			t.Fatal("caps.HTTP=false 时 host.http 不应存在")
		}
		if res.ExternalID != "undefined" {
			t.Fatalf("caps.Crypto=false 时 host.crypto 不应存在: %q", res.ExternalID)
		}
	})

	t.Run("白名单拒绝127.0.0.1", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "ok")
		}))
		defer srv.Close()
		src := `function send(msg, config, host){ var r = host.http.get(config.url); return { ok: true }; }`
		p := compile(t, src, plugin.Caps{HTTP: true, AllowedHosts: []string{"api.example.com"}}, lim)
		_, err := p.Send(context.Background(), plugin.ScriptMessage{}, json.RawMessage(fmt.Sprintf(`{"url":%q}`, srv.URL)))
		if err == nil || !strings.Contains(err.Error(), "白名单") {
			t.Fatalf("期望白名单拒绝 error: %v", err)
		}
	})

	t.Run("白名单精确匹配放行", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"ok":1}`)
		}))
		defer srv.Close()
		src := `
function send(msg, config, host) {
	var r = host.http.get(config.url);
	return { ok: r.status === 200, external_id: r.text };
}
`
		p := compile(t, src, plugin.Caps{HTTP: true, AllowedHosts: []string{"127.0.0.1"}}, lim)
		res := mustSend(t, p, plugin.ScriptMessage{}, fmt.Sprintf(`{"url":%q}`, srv.URL))
		if !res.OK {
			t.Fatalf("白名单精确匹配应放行: %+v", res)
		}
	})
}

// hostAllowed 白名单匹配语义：精确匹配或 *.example.com 后缀。
func TestHostAllowed(t *testing.T) {
	cases := []struct {
		host string
		list []string
		want bool
	}{
		{"any.example.com", nil, true}, // 空 = 不限域名
		{"api.example.com", []string{"api.example.com"}, true},
		{"API.example.com", []string{"api.example.com"}, true},
		{"sub.api.example.com", []string{"api.example.com"}, false},
		{"api.example.com", []string{"*.example.com"}, true},
		{"example.com", []string{"*.example.com"}, true},
		{"badexample.com", []string{"*.example.com"}, false},
		{"evil.com", []string{"api.example.com"}, false},
		{"127.0.0.1", []string{"api.example.com"}, false},
		{"127.0.0.1", []string{"127.0.0.1"}, true},
		{"api.example.com", []string{"", "*.example.com"}, true},
	}
	for _, c := range cases {
		if got := hostAllowed(c.host, c.list); got != c.want {
			t.Fatalf("hostAllowed(%q, %v) = %v，期望 %v", c.host, c.list, got, c.want)
		}
	}
}

// 6. 宿主函数正确性：crypto 已知向量、模板渲染、base64、json、time、log 脱敏。
func TestHostFunctions(t *testing.T) {
	src := `
function send(msg, config, host) {
	var out = {};
	out.hmac = host.crypto.hmac_sha256("key", "The quick brown fox jumps over the lazy dog");
	out.sha = host.crypto.sha256("abc");
	out.b64 = host.crypto.base64_encode("hello");
	out.dec = host.crypto.base64_decode("aGVsbG8=");
	out.tpl = host.render("{{ upper (trim .msg.payload.title) }}|{{ default .msg.payload.missing \"x\" }}|{{ json .config }}", { msg: msg, config: config });
	out.def = host.render("{{ .msg.payload.title }}-{{ .config.k }}");
	out.enc = host.json.encode({ a: 1, b: "x" });
	out.dec2 = host.json.decode('{"n":2}').n;
	out.now = host.time.now();
	return { ok: true, external_id: JSON.stringify(out) };
}
`
	p := compile(t, src, plugin.Caps{Crypto: true, Render: true}, plugin.Limits{Timeout: 5 * time.Second})
	msg := plugin.ScriptMessage{Payload: map[string]any{"title": " hi "}}
	res := mustSend(t, p, msg, `{"k":"v"}`)
	if !res.OK {
		t.Fatalf("执行失败: %+v", res)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.ExternalID), &out); err != nil {
		t.Fatalf("结果不是 JSON: %q", res.ExternalID)
	}
	checks := map[string]string{
		// RFC/公开已知向量：HMAC-SHA256(key="key") 与 SHA-256("abc")
		"hmac": "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8",
		"sha":  "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		"b64":  "aGVsbG8=",
		"dec":  "hello",
		"tpl":  `HI|x|{"k":"v"}`,
		"def":  " hi -v",
		"enc":  `{"a":1,"b":"x"}`,
	}
	for k, want := range checks {
		if got := out[k]; got != want {
			t.Fatalf("%s = %v，期望 %q", k, got, want)
		}
	}
	if out["dec2"] != float64(2) {
		t.Fatalf("json.decode 不符: %v", out["dec2"])
	}
	if _, err := time.Parse(time.RFC3339, out["now"].(string)); err != nil {
		t.Fatalf("time.now() 不是 RFC3339: %v", out["now"])
	}

	t.Run("host.log脱敏与截断", func(t *testing.T) {
		old := Logf
		var logged string
		Logf = func(format string, args ...any) { logged = fmt.Sprintf(format, args...) }
		defer func() { Logf = old }()

		src := `
function send(msg, config, host) {
	host.log("info", { api_key: "TOPSECRET", title: "ok", nested: { password: "hunter2" } });
	return { ok: true };
}
`
		p := compile(t, src, plugin.Caps{}, plugin.Limits{Timeout: 2 * time.Second})
		mustSend(t, p, plugin.ScriptMessage{}, "")
		if strings.Contains(logged, "TOPSECRET") || strings.Contains(logged, "hunter2") {
			t.Fatalf("host.log 未脱敏: %s", logged)
		}
		if !strings.Contains(logged, "***") {
			t.Fatalf("host.log 缺打码标记: %s", logged)
		}
	})
}

// 7. host.smtp.send：极简假 SMTP 服务器断言信封与邮件头被正确送出。
func TestSMTPSend(t *testing.T) {
	fs := startFakeSMTP(t)
	defer fs.close()
	server, portStr, err := net.SplitHostPort(fs.addr())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	src := `
function send(msg, config, host) {
	var ok = host.smtp.send({
		server: { host: config.host, port: config.port, username: config.username, password: config.password, tls: "none" },
		from: "bot@example.com",
		to: ["alice@example.com"],
		cc: ["carol@example.com"],
		subject: "推送测试",
		text: "hello " + msg.payload.title,
	});
	return { ok: ok, external_id: "mail-1" };
}
`
	p := compile(t, src, plugin.Caps{SMTP: true}, plugin.Limits{Timeout: 5 * time.Second})
	cfg := fmt.Sprintf(`{"host":%q,"port":%d,"username":"u","password":"p"}`, server, port)
	res := mustSend(t, p, plugin.ScriptMessage{Payload: map[string]any{"title": "hi"}}, cfg)
	if !res.OK || res.ExternalID != "mail-1" {
		t.Fatalf("smtp 发送失败: %+v", res)
	}

	transcript := fs.transcript()
	for _, want := range []string{
		"AUTH PLAIN",
		"MAIL FROM:<bot@example.com>",
		"RCPT TO:<alice@example.com>",
		"RCPT TO:<carol@example.com>",
		"Subject: 推送测试",
		"hello hi",
	} {
		if !strings.Contains(transcript, want) {
			t.Fatalf("SMTP 记录缺少 %q:\n%s", want, transcript)
		}
	}
}

// 8. TestSend 报告脱敏：Authorization 等敏感头打码为 ***，响应摘要入报告。
func TestTestSendReportRedaction(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true,"id":"req-9"}`)
	}))
	defer srv.Close()

	src := `
function send(msg, config, host) {
	var resp = host.http.post(config.endpoint, {
		headers: { Authorization: "Bearer TOPSECRET-TOKEN", "X-Api-Key": "k-123" },
		json: { title: msg.payload.title },
	});
	return { ok: resp.status === 200, external_id: resp.json.id };
}
`
	p := compile(t, src, plugin.Caps{HTTP: true}, plugin.Limits{Timeout: 5 * time.Second})
	tester, ok := p.(plugin.Tester)
	if !ok {
		t.Fatal("ScriptProgram 应实现 plugin.Tester")
	}

	msg := &core.Message{
		Targets:  []core.Target{{Kind: "user", ID: "u1"}},
		Payload:  map[string]any{"title": "hello"},
		Priority: core.PriorityHigh,
	}
	cfg := json.RawMessage(fmt.Sprintf(`{"endpoint":%q}`, srv.URL))
	report, err := tester.TestSend(context.Background(), msg, cfg)
	if err != nil {
		t.Fatalf("TestSend 报错: %v", err)
	}
	if !report.OK || report.ExternalID != "req-9" {
		t.Fatalf("报告结果不符: %+v", report)
	}
	if !strings.Contains(report.Request, "***") {
		t.Fatalf("请求未脱敏: %s", report.Request)
	}
	if strings.Contains(report.Request, "TOPSECRET-TOKEN") || strings.Contains(report.Request, "k-123") {
		t.Fatalf("敏感头泄露: %s", report.Request)
	}
	if !strings.Contains(report.Request, srv.URL) || !strings.Contains(report.Request, "hello") {
		t.Fatalf("请求摘要缺失: %s", report.Request)
	}
	if !strings.Contains(report.Response, "HTTP 200") || !strings.Contains(report.Response, "req-9") {
		t.Fatalf("响应摘要缺失: %s", report.Response)
	}
	// 线上请求头是真实值：脱敏只影响报告。
	if gotAuth != "Bearer TOPSECRET-TOKEN" {
		t.Fatalf("实际请求头被改动: %q", gotAuth)
	}

	t.Run("JS异常进报告", func(t *testing.T) {
		p := compile(t, `function send(){ throw new Error("explosion"); }`, plugin.Caps{}, plugin.Limits{Timeout: 2 * time.Second})
		report, err := p.(plugin.Tester).TestSend(context.Background(), &core.Message{}, nil)
		if err != nil {
			t.Fatalf("期望报告而非 error: %v", err)
		}
		if report.OK {
			t.Fatalf("JS 异常应报告失败: %+v", report)
		}
		if !strings.Contains(report.Error, "explosion") {
			t.Fatalf("报告缺异常信息: %+v", report)
		}
	})
}

// ---------------------------------------------------------------------------
// 极简假 SMTP 服务器：按行应答 EHLO/MAIL/RCPT/DATA/QUIT，记录全部流量。
// ---------------------------------------------------------------------------

type fakeSMTP struct {
	ln   net.Listener
	wg   sync.WaitGroup
	mu   sync.Mutex
	buf  strings.Builder
	done chan struct{}
}

func startFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听失败: %v", err)
	}
	fs := &fakeSMTP{ln: ln, done: make(chan struct{})}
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

func (s *fakeSMTP) addr() string { return s.ln.Addr().String() }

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
// 9. smtp 传输加密（tls: auto）：按端口推断，端口与模式不匹配时错误自带提示。
// ---------------------------------------------------------------------------

// TestSMTPModePlan auto 按端口推断；显式模式不被端口覆盖。
func TestSMTPModePlan(t *testing.T) {
	cases := []struct {
		name         string
		mode         string
		port         int
		wantImplicit bool
		wantStartTLS bool
	}{
		{"缺省(空)465→隐式TLS", "", 465, true, false},
		{"auto 465→隐式TLS", "auto", 465, true, false},
		{"auto 994→隐式TLS", "auto", 994, true, false},
		{"auto 587→STARTTLS", "auto", 587, false, true},
		{"auto 25→STARTTLS", "auto", 25, false, true},
		{"显式 starttls 不因端口改判", "starttls", 465, false, true},
		{"显式 tls 不因端口改判", "tls", 587, true, false},
		{"none 明文", "none", 465, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			implicit, startTLS := smtpModePlan(tc.mode, tc.port)
			if implicit != tc.wantImplicit || startTLS != tc.wantStartTLS {
				t.Fatalf("smtpModePlan(%q,%d) = (implicit=%v, starttls=%v)，期望 (%v,%v)",
					tc.mode, tc.port, implicit, startTLS, tc.wantImplicit, tc.wantStartTLS)
			}
		})
	}
}

// TestSMTPModeHint 错误提示点名"该改成什么"：465 配 starttls 与 587 配 tls 各有专指。
func TestSMTPModeHint(t *testing.T) {
	cases := []struct {
		name string
		mode string
		port int
		want []string
	}{
		{"465 配 starttls 提示改 tls/auto", "starttls", 465, []string{"465", "隐式 TLS", "tls 或 auto", "starttls"}},
		{"587 配 tls 提示改 starttls/auto", "tls", 587, []string{"587", "starttls 或 auto"}},
		{"其它端口给通用映射", "auto", 2525, []string{"server.tls=auto", "465 用 tls", "587/25 用 starttls"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := smtpModeHint(tc.mode, tc.port)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("提示应含 %q，实际 %q", want, got)
				}
			}
		})
	}
}

// TestSMTPDialGreetingEOFHint 问候（220）前被断开——465 配 starttls 的典型症状——
// 错误里必须能看出端口与当前模式，否则用户只能看到一句 "建立会话: EOF"。
func TestSMTPDialGreetingEOFHint(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			// 不发 220 直接关：模拟"服务端在 TLS 握手上等，收不到 ClientHello 就断开"。
			_ = conn.Close()
		}
	}()
	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	_, err = smtpDial("starttls", host, port)
	if err == nil {
		t.Fatal("问候前断开应报错")
	}
	for _, want := range []string{"建立会话", "server.tls=starttls"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误应含 %q，实际 %q", want, err)
		}
	}
}

// TestSMTPAuto不降级明文 端口是明文 SMTP 且服务端未宣告 STARTTLS 时，
// auto 必须报错而不是退回明文（否则凭证/正文会裸奔）。
func TestSMTPAuto不降级明文(t *testing.T) {
	fs := startFakeSMTP(t)
	defer fs.close()
	host, portStr, err := net.SplitHostPort(fs.addr())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := smtpDial("auto", host, port); err == nil {
		t.Fatal("服务端不支持 STARTTLS 时 auto 不应成功（不得降级明文）")
	} else if !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("错误应指向 STARTTLS，实际 %q", err)
	}
}
