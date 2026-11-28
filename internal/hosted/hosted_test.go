package hosted

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// —— 测试助手 ——

func discardLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// tokenMap 是渠道 token 表驱动的 TokenSource。
func tokenMap(m map[string]string, known map[string]bool) TokenSource {
	return func(_ context.Context, channelID string) (string, bool) {
		if known != nil && !known[channelID] {
			return "", false
		}
		return m[channelID], true
	}
}

// newTestServer 组装挂好端点的测试服务器。
func newTestServer(t *testing.T, srv *Server) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	srv.Mount(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	t.Cleanup(srv.Close)
	return ts
}

func waitOnline(t *testing.T, srv *Server, ch string, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv.Online(ch) >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待在线会话超时：%s=%d，期望 ≥%d", ch, srv.Online(ch), n)
}

// readFrame 读一个 SSE 帧（到空行为止），带防挂死超时。
func readFrame(t *testing.T, rd *bufio.Reader) []string {
	t.Helper()
	type result struct {
		lines []string
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		var lines []string
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				ch <- result{err: err}
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				ch <- result{lines: lines}
				return
			}
			lines = append(lines, line)
		}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("读取 SSE 帧失败: %v", r.err)
		}
		return r.lines
	case <-time.After(3 * time.Second):
		t.Fatal("读取 SSE 帧超时")
		return nil
	}
}

// wsURL 把 httptest 的 http(s) URL 转成 ws(s) 并拼路径。
func wsURL(base, path string) string {
	return strings.Replace(base, "http://", "ws://", 1) + path
}

// —— Registry ——

// TestRegistry_Broadcast计数与慢消费者 Broadcast 逐会话写：
// 成功计 online；缓冲满（ErrSlowConsumer）计 failed 并移除断开会话。
func TestRegistry_Broadcast计数与慢消费者(t *testing.T) {
	reg := newRegistry()
	var goodClosed, slowClosed bool
	good := &Session{ID: "g1", Send: func([]byte) error { return nil }, Close: func() { goodClosed = true }}
	// 慢消费者：真实发送缓冲（2 条），不启动消费协程 → 第 3 条起缓冲满。
	buf := newBufferedSender(2)
	slow := &Session{ID: "slow", Send: buf.send, Close: func() { slowClosed = true }}
	reg.Join("ch", good)
	reg.Join("ch", slow)

	if _, online, failed := reg.Broadcast("ch", []byte("1")); online != 2 || failed != 0 {
		t.Fatalf("第 1 次广播 = online %d failed %d", online, failed)
	}
	if _, online, failed := reg.Broadcast("ch", []byte("2")); online != 2 || failed != 0 {
		t.Fatalf("第 2 次广播 = online %d failed %d", online, failed)
	}
	results, online, failed := reg.Broadcast("ch", []byte("3")) // slow 缓冲满
	if online != 1 || failed != 1 {
		t.Fatalf("第 3 次广播 = online %d failed %d，期望 1/1", online, failed)
	}
	// 逐会话结果：按 ID 排序（g1 < slow），失败会话带错误文本。
	want := []SessionResult{
		{SessionID: "g1", OK: true},
		{SessionID: "slow", OK: false, Err: ErrSlowConsumer.Error()},
	}
	if len(results) != len(want) {
		t.Fatalf("结果条数 = %d：%+v", len(results), results)
	}
	for i, w := range want {
		if results[i] != w {
			t.Errorf("results[%d] = %+v，期望 %+v", i, results[i], w)
		}
	}
	if !slowClosed {
		t.Error("慢消费者应被 Close")
	}
	if slowClosed && goodClosed {
		t.Error("正常会话不应被关闭")
	}
	if got := reg.Online("ch"); got != 1 {
		t.Errorf("慢消费者应被移除，Online = %d", got)
	}
	// 正常会话不受影响
	if _, online, failed := reg.Broadcast("ch", []byte("4")); online != 1 || failed != 0 {
		t.Fatalf("第 4 次广播 = online %d failed %d", online, failed)
	}
}

// TestRegistry_Broadcast逐会话结果 Broadcast 逐会话结果语义：
// 成功/失败混合、结果按会话 ID 排序（顺序稳定）、失败会话被移除并 Close。
func TestRegistry_Broadcast逐会话结果(t *testing.T) {
	reg := newRegistry()
	var closed []string
	mk := func(id string, fail bool) *Session {
		return &Session{
			ID: id,
			Send: func([]byte) error {
				if fail {
					return errors.New("写超时")
				}
				return nil
			},
			Close: func() { closed = append(closed, id) },
		}
	}
	// 故意乱序登记：结果必须按会话 ID 排序（s1 < s10 < s2 < s3 < s5）。
	reg.Join("ch", mk("s3", false))
	reg.Join("ch", mk("s1", false))
	reg.Join("ch", mk("s2", true))
	reg.Join("ch", mk("s10", false))
	reg.Join("ch", mk("s5", true))

	results, online, failed := reg.Broadcast("ch", []byte("env"))
	if online != 3 || failed != 2 {
		t.Fatalf("派生计数 = online %d failed %d，期望 3/2", online, failed)
	}
	want := []SessionResult{
		{SessionID: "s1", OK: true},
		{SessionID: "s10", OK: true},
		{SessionID: "s2", OK: false, Err: "写超时"},
		{SessionID: "s3", OK: true},
		{SessionID: "s5", OK: false, Err: "写超时"},
	}
	if len(results) != len(want) {
		t.Fatalf("结果条数 = %d：%+v", len(results), results)
	}
	for i, w := range want {
		if results[i] != w {
			t.Errorf("results[%d] = %+v，期望 %+v", i, results[i], w)
		}
	}
	// 失败会话被移除并 Close；成功的保留且不 Close。
	closedSet := map[string]bool{}
	for _, id := range closed {
		closedSet[id] = true
	}
	if !closedSet["s2"] || !closedSet["s5"] {
		t.Errorf("失败会话应被 Close：%v", closed)
	}
	if closedSet["s1"] || closedSet["s3"] || closedSet["s10"] {
		t.Errorf("成功会话不应被 Close：%v", closed)
	}
	if got := reg.Online("ch"); got != 3 {
		t.Errorf("失败会话应被移除，Online = %d，期望 3", got)
	}
}

// TestRegistry_Leave幂等 Leave 重复调用无副作用；渠道清空后回收。
func TestRegistry_Leave幂等(t *testing.T) {
	reg := newRegistry()
	reg.Join("ch", &Session{ID: "s1", Send: func([]byte) error { return nil }, Close: func() {}})
	reg.Leave("ch", "s1")
	reg.Leave("ch", "s1")
	reg.Leave("ch", "不存在")
	if got := reg.Online("ch"); got != 0 {
		t.Errorf("Leave 后 Online = %d", got)
	}
}

// TestBufferedSender_缓冲满 bufferedSender 非阻塞入队，满则 ErrSlowConsumer。
func TestBufferedSender_缓冲满(t *testing.T) {
	b := newBufferedSender(2)
	if err := b.send([]byte("1")); err != nil {
		t.Fatalf("第 1 条入队: %v", err)
	}
	if err := b.send([]byte("2")); err != nil {
		t.Fatalf("第 2 条入队: %v", err)
	}
	if err := b.send([]byte("3")); !errors.Is(err, ErrSlowConsumer) {
		t.Errorf("第 3 条应 ErrSlowConsumer，实际 %v", err)
	}
}

// —— SSE ——

// TestSSE_广播信封与心跳 SSE 连接收到广播信封帧（event: message + data）与注释心跳。
func TestSSE_广播信封与心跳(t *testing.T) {
	srv := NewServer(discardLog())
	srv.Tokens = tokenMap(map[string]string{"ch1": "sek"}, nil)
	srv.sseHeartbeat = 30 * time.Millisecond
	ts := newTestServer(t, srv)

	req, _ := http.NewRequest("GET", ts.URL+"/sse/ch1?token=sek", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("连接 SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE 状态码 = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}

	rd := bufio.NewReader(resp.Body)
	if frame := readFrame(t, rd); len(frame) != 1 || frame[0] != "retry: 5000" {
		t.Fatalf("初始帧 = %v", frame)
	}
	waitOnline(t, srv, "ch1", 1)

	if _, online, failed := srv.Broadcast("ch1", []byte(`{"id":"m1","title":"hi"}`)); online != 1 || failed != 0 {
		t.Fatalf("广播 = online %d failed %d", online, failed)
	}
	frame := readFrame(t, rd)
	want := []string{"event: message", `data: {"id":"m1","title":"hi"}`}
	if len(frame) != len(want) || frame[0] != want[0] || frame[1] != want[1] {
		t.Fatalf("广播帧 = %v", frame)
	}

	// 心跳：注释行（不触发 EventSource message 事件）
	deadline := time.Now().Add(2 * time.Second)
	gotPing := false
	for time.Now().Before(deadline) && !gotPing {
		for _, line := range readFrame(t, rd) {
			if line == ": ping" {
				gotPing = true
			}
		}
	}
	if !gotPing {
		t.Fatal("应收到 : ping 注释心跳")
	}
}

// TestSSE_鉴权 token 不符 401；?token= / Authorization 头均可；空渠道 token = 不鉴权。
func TestSSE_鉴权(t *testing.T) {
	srv := NewServer(discardLog())
	srv.Tokens = tokenMap(map[string]string{"open": "", "ch1": "sek"}, map[string]bool{"open": true, "ch1": true})
	ts := newTestServer(t, srv)

	do := func(path string, header http.Header) int {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.Header = header
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求 %s: %v", path, err)
		}
		// SSE 成功响应是长流，不能读到 EOF：拿到状态码即关。
		defer resp.Body.Close()
		return resp.StatusCode
	}

	if code := do("/sse/ch1", nil); code != http.StatusUnauthorized {
		t.Errorf("无 token 应 401，实际 %d", code)
	}
	if code := do("/sse/ch1?token=bad", nil); code != http.StatusUnauthorized {
		t.Errorf("错 token 应 401，实际 %d", code)
	}
	if code := do("/sse/ch1?token=sek", nil); code != http.StatusOK {
		t.Errorf("query token 应 200，实际 %d", code)
	}
	h := http.Header{"Authorization": []string{"Bearer sek"}}
	if code := do("/sse/ch1", h); code != http.StatusOK {
		t.Errorf("Authorization token 应 200，实际 %d", code)
	}
	if code := do("/sse/open", nil); code != http.StatusOK {
		t.Errorf("空渠道 token（auth: none）应放行，实际 %d", code)
	}
}

// Test鉴权_未知渠道与未注入TokenSource 未知渠道 401；TokenSource 为 nil 全拒（fail-closed）。
func Test鉴权_未知渠道与未注入TokenSource(t *testing.T) {
	srv := NewServer(discardLog())
	srv.Tokens = tokenMap(nil, map[string]bool{}) // 任何渠道都未知
	ts := newTestServer(t, srv)
	req, _ := http.NewRequest("GET", ts.URL+"/sse/ghost?token=whatever", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("未知渠道应 401，实际 %d", resp.StatusCode)
	}

	srv2 := NewServer(discardLog()) // Tokens 未注入
	ts2 := newTestServer(t, srv2)
	req2, _ := http.NewRequest("GET", ts2.URL+"/sse/ch1?token=x", nil)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("请求: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("TokenSource 缺失应 fail-closed 401，实际 %d", resp2.StatusCode)
	}
}

// —— WebSocket ——

// TestWS_收发 WS 文本帧收到广播信封；客户端消息被排空不影响后续广播。
func TestWS_收发(t *testing.T) {
	srv := NewServer(discardLog())
	srv.Tokens = tokenMap(map[string]string{"ch2": "sek"}, nil)
	ts := newTestServer(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(ts.URL, "/ws/ch2?token=sek"), nil)
	if err != nil {
		t.Fatalf("WS 握手: %v", err)
	}
	defer conn.CloseNow()
	waitOnline(t, srv, "ch2", 1)

	if _, online, failed := srv.Broadcast("ch2", []byte(`{"id":"m1"}`)); online != 1 || failed != 0 {
		t.Fatalf("广播 = online %d failed %d", online, failed)
	}
	typ, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("读广播: %v", err)
	}
	if typ != websocket.MessageText || string(data) != `{"id":"m1"}` {
		t.Fatalf("收到 %v %q", typ, data)
	}

	// 客户端入站消息：读协程排空，连接不断开
	if err := conn.Write(ctx, websocket.MessageText, []byte("客户端消息")); err != nil {
		t.Fatalf("客户端写: %v", err)
	}
	if _, online, failed := srv.Broadcast("ch2", []byte(`{"id":"m2"}`)); online != 1 || failed != 0 {
		t.Fatalf("二次广播 = online %d failed %d", online, failed)
	}
	if _, data, err := conn.Read(ctx); err != nil || string(data) != `{"id":"m2"}` {
		t.Fatalf("二次广播 = %q %v", data, err)
	}
}

// TestWS_鉴权 WS 握手前 token 校验：不符 401（Dial 拿到响应状态码）。
func TestWS_鉴权(t *testing.T) {
	srv := NewServer(discardLog())
	srv.Tokens = tokenMap(map[string]string{"ch3": "sek"}, nil)
	ts := newTestServer(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, resp, err := websocket.Dial(ctx, wsURL(ts.URL, "/ws/ch3?token=bad"), nil)
	if err == nil {
		t.Fatal("错 token 的 WS 握手应失败")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("错 token 应 401，实际 %+v", resp)
	}

	// Authorization 头（服务端订阅方常用）
	conn, _, err := websocket.Dial(ctx, wsURL(ts.URL, "/ws/ch3"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer sek"}},
	})
	if err != nil {
		t.Fatalf("Authorization 头握手应成功: %v", err)
	}
	conn.CloseNow()
}

// TestServer_Close关闭全部会话 进程关停语义：Close 后在线数归零。
func TestServer_Close关闭全部会话(t *testing.T) {
	srv := NewServer(discardLog())
	srv.Tokens = tokenMap(map[string]string{"c": "t"}, nil)
	ts := newTestServer(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, _ := http.NewRequest("GET", ts.URL+"/sse/c?token=t", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE: %v", err)
	}
	defer resp.Body.Close()
	conn, _, err := websocket.Dial(ctx, wsURL(ts.URL, "/ws/c?token=t"), nil)
	if err != nil {
		t.Fatalf("WS: %v", err)
	}
	defer conn.CloseNow()
	waitOnline(t, srv, "c", 2)

	srv.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && srv.Online("c") != 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if got := srv.Online("c"); got != 0 {
		t.Fatalf("Close 后 Online = %d", got)
	}
}

// TestSSEEventFrame_多行信封 多行信封逐行 data: 前缀（SSE 规范）。
func TestSSEEventFrame_多行信封(t *testing.T) {
	got := sseEventFrame([]byte("{\n\"a\": 1\n}"))
	want := "event: message\ndata: {\ndata: \"a\": 1\ndata: }\n\n"
	if got != want {
		t.Fatalf("帧 = %q，期望 %q", got, want)
	}
}
