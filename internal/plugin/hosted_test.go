package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/hosted"
)

// streamSSEDir / streamWSDir 是官方 hosted 插件目录（相对测试包目录）。
const (
	streamSSEDir = "../../plugins/stream-sse"
	streamWSDir  = "../../plugins/stream-ws"
)

// captureSession 捕获广播信封的假会话（可模拟写失败）。
type captureSession struct {
	envs   [][]byte
	fail   bool
	closed bool
}

func (c *captureSession) session(id, ch string) *hosted.Session {
	return &hosted.Session{
		ID:        id,
		ChannelID: ch,
		Send: func(env []byte) error {
			if c.fail {
				return hosted.ErrSlowConsumer
			}
			c.envs = append(c.envs, append([]byte(nil), env...))
			return nil
		},
		Close: func() { c.closed = true },
	}
}

// testHostedProvider 组装 hosted 插件执行器（显式注入运行时，不依赖全局）。
func testHostedProvider(t *testing.T, transport, envelope string) *HostedProvider {
	t.Helper()
	m := &manifest{ID: "stream-x", Version: "1.0.0", Mode: string(core.ModeHosted), Capabilities: []string{"text"}}
	spec := &HostedSpec{}
	spec.Hosted.Transport = transport
	spec.Envelope.Template = envelope
	p, err := newHostedProvider(m, spec, &configSchema{Properties: map[string]schemaProp{}}, nil)
	if err != nil {
		t.Fatalf("构造 HostedProvider: %v", err)
	}
	return p
}

// testHostedServer 组装带假会话的 hosted 运行时。
func testHostedServer() *hosted.Server {
	return hosted.NewServer(slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// TestHostedProvider_结果映射 Send 结果映射（hosted-and-mqtt.md §2.3）：
// online≥1 或（online=0 且 require_online=false）→ ok:true external_id=online=N；
// online=0 且 require_online=true → 不可重试失败；部分会话失败不影响整体。
func TestHostedProvider_结果映射(t *testing.T) {
	srv := testHostedServer()
	p := testHostedProvider(t, "sse", "")
	p.server = srv
	ctx := context.Background()
	msg := &core.Message{ID: "msg-1", Payload: map[string]any{"title": "hi"}, CreatedAt: timeNow()}

	// 1 个在线会话 → ok:true, online=1
	c1 := &captureSession{}
	srv.Registry.Join("ch1", c1.session("s1", "ch1"))
	res, err := p.Send(ctx, msg, json.RawMessage(`{"channel":"ch1"}`))
	if err != nil || !res.OK || res.ExternalID != "online=1" {
		t.Fatalf("在线 1 = %+v err=%v", res, err)
	}

	// 无人在线 + require_online 缺省 → ok:true, online=0
	res, err = p.Send(ctx, msg, json.RawMessage(`{"channel":"ch-empty"}`))
	if err != nil || !res.OK || res.ExternalID != "online=0" {
		t.Fatalf("无人在线缺省 = %+v err=%v", res, err)
	}

	// 无人在线 + require_online=true → ok:false 不可重试（进死信可见）
	res, err = p.Send(ctx, msg, json.RawMessage(`{"channel":"ch-empty","require_online":true}`))
	if err != nil || res.OK || res.Retryable || res.Error != "无在线会话" {
		t.Fatalf("require_online 无人在线 = %+v err=%v", res, err)
	}

	// 2 会话其一写失败 → online=1 failed=1，整体 ok:true（部分失败记日志）
	c2 := &captureSession{fail: true}
	srv.Registry.Join("ch2", c2.session("s2", "ch2"))
	c3 := &captureSession{}
	srv.Registry.Join("ch2", c3.session("s3", "ch2"))
	res, err = p.Send(ctx, msg, json.RawMessage(`{"channel":"ch2","require_online":true}`))
	if err != nil || !res.OK || res.ExternalID != "online=1" {
		t.Fatalf("部分失败 = %+v err=%v", res, err)
	}
	if !c2.closed {
		t.Error("写失败会话应被断开")
	}

	// 缺渠道 ID → 适配器错误
	if _, err := p.Send(ctx, msg, json.RawMessage(`{"token":"t"}`)); err == nil || !strings.Contains(err.Error(), "channel") {
		t.Fatalf("缺 channel 应报错，实际 %v", err)
	}
}

// TestHostedProvider_信封模板 信封模板优先级：config.envelope_template > hosted.yaml > 内置消息 JSON。
func TestHostedProvider_信封模板(t *testing.T) {
	srv := testHostedServer()
	ctx := context.Background()
	msg := &core.Message{
		ID:        "msg-9",
		Format:    "markdown",
		Payload:   map[string]any{"title": "标题", "content": "正文"},
		CreatedAt: timeNow(),
	}

	// ① spec 模板（.msg 同 declarative msgMap）
	p := testHostedProvider(t, "sse", `{"id":"{{ .msg.id }}","title":{{ json .msg.payload.title }},"fmt":"{{ .msg.format }}"}`)
	p.server = srv
	c := &captureSession{}
	srv.Registry.Join("ch-tpl", c.session("s1", "ch-tpl"))
	if _, err := p.Send(ctx, msg, json.RawMessage(`{"channel":"ch-tpl"}`)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := string(c.envs[0]); got != `{"id":"msg-9","title":"标题","fmt":"markdown"}` {
		t.Fatalf("spec 模板信封 = %s", got)
	}

	// ② config.envelope_template 覆盖
	c2 := &captureSession{}
	srv.Registry.Join("ch-cfg", c2.session("s2", "ch-cfg"))
	cfg := json.RawMessage(`{"channel":"ch-cfg","envelope_template":"{\"title\":{{ json .msg.payload.title }}}"}`)
	if _, err := p.Send(ctx, msg, cfg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := string(c2.envs[0]); got != `{"title":"标题"}` {
		t.Fatalf("config 覆盖信封 = %s", got)
	}

	// ③ 内置缺省 = 消息 JSON（id/format/payload/attachments/metadata/priority）
	p3 := testHostedProvider(t, "ws", "")
	p3.server = srv
	c3 := &captureSession{}
	srv.Registry.Join("ch-def", c3.session("s3", "ch-def"))
	if _, err := p3.Send(ctx, msg, json.RawMessage(`{"channel":"ch-def"}`)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	var env map[string]any
	if err := json.Unmarshal(c3.envs[0], &env); err != nil {
		t.Fatalf("缺省信封不是 JSON: %s", c3.envs[0])
	}
	for _, k := range []string{"id", "format", "payload", "attachments", "metadata", "priority"} {
		if _, ok := env[k]; !ok {
			t.Errorf("缺省信封缺键 %s: %s", k, c3.envs[0])
		}
	}
	if env["id"] != "msg-9" {
		t.Errorf("缺省信封 id = %v", env["id"])
	}
}

// TestInjectChannelID 渠道 ID 注入：空配置补 channel；显式 channel/channel_id 不覆盖。
func TestInjectChannelID(t *testing.T) {
	if got := string(InjectChannelID(nil, "c1")); got != `{"channel":"c1"}` {
		t.Errorf("空配置 = %s", got)
	}
	if got := string(InjectChannelID(json.RawMessage(`{"token":"t"}`), "c1")); !strings.Contains(got, `"channel":"c1"`) {
		t.Errorf("注入 = %s", got)
	}
	if got := string(InjectChannelID(json.RawMessage(`{"channel":"keep"}`), "c1")); !strings.Contains(got, `"channel":"keep"`) {
		t.Errorf("显式 channel 不应覆盖: %s", got)
	}
	if got := string(InjectChannelID(json.RawMessage(`{"channel_id":"keep2"}`), "c1")); !strings.Contains(got, `"channel_id":"keep2"`) {
		t.Errorf("显式 channel_id 不应覆盖: %s", got)
	}
	bad := json.RawMessage(`{非法`)
	if got := string(InjectChannelID(bad, "c1")); got != string(bad) {
		t.Errorf("非法 JSON 应原样返回: %s", got)
	}
}

// TestLoadPluginStreamSSE 加载官方 stream-sse 插件：manifest/hosted.yaml/模板端到端。
func TestLoadPluginStreamSSE(t *testing.T) {
	srv := testHostedServer()
	SetHostedServer(srv)
	defer SetHostedServer(nil)

	p, err := LoadPlugin(streamSSEDir)
	if err != nil {
		t.Fatalf("LoadPlugin(stream-sse): %v", err)
	}
	if p.ID() != "stream-sse" {
		t.Errorf("ID = %q", p.ID())
	}
	if p.Mode() != core.ModeHosted {
		t.Errorf("Mode = %q", p.Mode())
	}
	if err := p.Validate(json.RawMessage(`{"token":"sek","require_online":false}`)); err != nil {
		t.Errorf("Validate: %v", err)
	}

	// 端到端：配置注入的 channel + 插件内置信封 → 在线会话收到渲染结果。
	c := &captureSession{}
	srv.Registry.Join("ch-live", c.session("s1", "ch-live"))
	msg := &core.Message{ID: "m1", Payload: map[string]any{"title": "通知标题"}, Format: "text", CreatedAt: timeNow()}
	cfg := InjectChannelID(json.RawMessage(`{"token":"sek"}`), "ch-live")
	res, err := p.Send(context.Background(), msg, cfg)
	if err != nil || !res.OK || res.ExternalID != "online=1" {
		t.Fatalf("Send = %+v err=%v", res, err)
	}
	var env map[string]any
	if err := json.Unmarshal(c.envs[0], &env); err != nil {
		t.Fatalf("信封不是 JSON: %s", c.envs[0])
	}
	if env["title"] != "通知标题" || env["id"] != "m1" {
		t.Fatalf("信封渲染 = %s", c.envs[0])
	}
}

// TestLoadPluginStreamWS 加载官方 stream-ws 插件并核对 transport/require_online 语义。
func TestLoadPluginStreamWS(t *testing.T) {
	srv := testHostedServer()
	SetHostedServer(srv)
	defer SetHostedServer(nil)

	p, err := LoadPlugin(streamWSDir)
	if err != nil {
		t.Fatalf("LoadPlugin(stream-ws): %v", err)
	}
	if p.ID() != "stream-ws" || p.Mode() != core.ModeHosted {
		t.Fatalf("ID/Mode = %q/%q", p.ID(), p.Mode())
	}
	msg := &core.Message{ID: "m2", Payload: map[string]any{"title": "x"}, CreatedAt: timeNow()}
	cfg := InjectChannelID(json.RawMessage(`{"require_online":true}`), "ch-none")
	res, err := p.Send(context.Background(), msg, cfg)
	if err != nil || res.OK || res.Retryable {
		t.Fatalf("require_online 无人在线应不可重试失败: %+v err=%v", res, err)
	}
}

// TestHostedProvider_Send会话日志 Send 的 SendResult.Log 含逐会话摘要：
// ok/failed 计数与失败会话 ID/原因；external_id 保持 "online=N" 兼容。
func TestHostedProvider_Send会话日志(t *testing.T) {
	srv := testHostedServer()
	p := testHostedProvider(t, "sse", "")
	p.server = srv
	ctx := context.Background()
	msg := &core.Message{ID: "msg-log", Payload: map[string]any{"title": "hi"}, CreatedAt: timeNow()}

	c1 := &captureSession{}
	srv.Registry.Join("ch-log", c1.session("s1", "ch-log"))
	c2 := &captureSession{fail: true}
	srv.Registry.Join("ch-log", c2.session("s2", "ch-log"))
	c3 := &captureSession{}
	srv.Registry.Join("ch-log", c3.session("s3", "ch-log"))

	res, err := p.Send(ctx, msg, json.RawMessage(`{"channel":"ch-log","require_online":true}`))
	if err != nil || !res.OK {
		t.Fatalf("Send = %+v err=%v", res, err)
	}
	if res.ExternalID != "online=2" {
		t.Errorf("external_id 应保持 online=N 兼容，实际 %q", res.ExternalID)
	}
	if !strings.Contains(res.Log, "sessions: ok=2 failed=1") {
		t.Errorf("Log 应含 ok/failed 摘要：%q", res.Log)
	}
	if !strings.Contains(res.Log, "failed: [s2:") {
		t.Errorf("Log 应含失败会话 ID：%q", res.Log)
	}
	if strings.Contains(res.Log, "s1:") || strings.Contains(res.Log, "s3:") {
		t.Errorf("Log 不应列出成功会话明细：%q", res.Log)
	}

	// 失败会话已被移除；成功会话的 Log 摘要为空失败段。
	res, err = p.Send(ctx, msg, json.RawMessage(`{"channel":"ch-log"}`))
	if err != nil || !res.OK || res.ExternalID != "online=2" {
		t.Fatalf("二次 Send = %+v err=%v", res, err)
	}
	if !strings.Contains(res.Log, "sessions: ok=2 failed=0") || strings.Contains(res.Log, "failed: [") {
		t.Errorf("无失败时 Log 应只含计数：%q", res.Log)
	}
}

// TestHostedProvider_TestSend会话表 TestSend 报告 Response 含同款摘要 +
// 逐会话表（每会话一行，截断 20 条并折叠余量）。
func TestHostedProvider_TestSend会话表(t *testing.T) {
	srv := testHostedServer()
	p := testHostedProvider(t, "ws", "")
	p.server = srv
	ctx := context.Background()
	msg := &core.Message{ID: "msg-tbl", Payload: map[string]any{"title": "hi"}, CreatedAt: timeNow()}

	// 25 个会话，s01/s03 写失败：表 20 行 + 折叠 5 条。
	for i := 1; i <= 25; i++ {
		c := &captureSession{fail: i == 1 || i == 3}
		srv.Registry.Join("ch-tbl", c.session(fmt.Sprintf("s%02d", i), "ch-tbl"))
	}
	report, err := p.TestSend(ctx, msg, json.RawMessage(`{"channel":"ch-tbl"}`))
	if err != nil || !report.OK {
		t.Fatalf("TestSend = %+v err=%v", report, err)
	}
	if report.ExternalID != "online=23" {
		t.Errorf("external_id = %q，期望 online=23", report.ExternalID)
	}
	if !strings.Contains(report.Response, "sessions: ok=23 failed=2") {
		t.Errorf("Response 应含摘要：%q", report.Response)
	}
	if !strings.Contains(report.Response, "s01 fail:") || !strings.Contains(report.Response, "s03 fail:") {
		t.Errorf("Response 表应含失败会话行：%q", report.Response)
	}
	if !strings.Contains(report.Response, "  s02 ok\n") {
		t.Errorf("Response 表应含成功会话行：%q", report.Response)
	}
	if strings.Contains(report.Response, "  s21 ok") || !strings.Contains(report.Response, "…(+5 more)") {
		t.Errorf("逐会话表应截断 20 条并折叠余量：%q", report.Response)
	}
}

// TestSessionSummary与表截断 摘要失败明细最多 10 条、整段截断 512 字符；
// 表行数上限 20。
func TestSessionSummary与表截断(t *testing.T) {
	// 12 个短错误失败 → 明细列 10 条，s11/s12 折叠为计数。
	var results []hosted.SessionResult
	for i := 1; i <= 12; i++ {
		results = append(results, hosted.SessionResult{SessionID: fmt.Sprintf("s%02d", i), OK: false, Err: "e"})
	}
	sum := sessionSummary(results)
	if !strings.Contains(sum, "ok=0 failed=12") {
		t.Errorf("摘要计数 = %q", sum)
	}
	if !strings.Contains(sum, "s01: e") || !strings.Contains(sum, "s10: e") {
		t.Errorf("摘要应列前 10 条失败明细：%q", sum)
	}
	if strings.Contains(sum, "s11:") || strings.Contains(sum, "s12:") {
		t.Errorf("失败明细应最多列 10 条：%q", sum)
	}
	if !strings.Contains(sum, "…(+2)") {
		t.Errorf("超出明细应折叠为计数：%q", sum)
	}

	// 超长错误文本 → 整段截断 512 字符（UTF-8 安全，截断处补省略号）。
	for i := range results {
		results[i].Err = strings.Repeat("长", 200)
	}
	sum = sessionSummary(results)
	if len(sum) > sessionLogMaxBytes+len("…") {
		t.Errorf("摘要应截断到 %d 字符，实际 %d：%q", sessionLogMaxBytes, len(sum), sum)
	}
	if !strings.HasSuffix(sum, "…") {
		t.Errorf("截断摘要应以省略号结尾：%q", sum)
	}

	// 表 20 行上限：24 个会话 → 20 行 + 折叠 4 条。
	var many []hosted.SessionResult
	for i := 1; i <= 24; i++ {
		many = append(many, hosted.SessionResult{SessionID: fmt.Sprintf("s%02d", i), OK: true})
	}
	if got := sessionTable(many); strings.Contains(got, "  s21") || !strings.Contains(got, "…(+4 more)") {
		t.Errorf("表应截断 20 行并折叠余量：%q", got)
	}
}

// timeNow 测试用当前时间。
func timeNow() time.Time { return time.Now() }
