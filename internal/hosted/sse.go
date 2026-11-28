package hosted

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// sseSession 是一条 SSE 连接会话：每会话发送缓冲 + 独立写协程
// （事件帧 / 15s 注释心跳），写阻塞超过 sseWriteWait 即断开。
type sseSession struct {
	srv       *Server
	id        string
	channelID string
	buf       *bufferedSender
	w         http.ResponseWriter
	rc        *http.ResponseController

	closeOnce sync.Once
	cancel    context.CancelFunc
	done      chan struct{} // 写协程退出
}

// session 组装注册表用的 Session 视图。
func (sess *sseSession) session() *Session {
	return &Session{
		ID:          sess.id,
		ChannelID:   sess.channelID,
		ConnectedAt: time.Now(),
		Send:        sess.buf.send,
		Close:       sess.close,
	}
}

// close 幂等收尾：停写协程 + 移出注册表（传输收尾在写协程/Handler）。
func (sess *sseSession) close() {
	sess.closeOnce.Do(func() {
		sess.cancel()
		sess.srv.reg.Leave(sess.channelID, sess.id)
	})
}

// write 写一帧并 flush；每次写带截止时间（写阻塞超时即断开该会话）。
func (sse *sseSession) write(text string) error {
	if sse.srv.sseWriteWait > 0 {
		_ = sse.rc.SetWriteDeadline(time.Now().Add(sse.srv.sseWriteWait))
	}
	if _, err := io.WriteString(sse.w, text); err != nil {
		return err
	}
	return sse.rc.Flush()
}

// writeLoop 写协程：信封事件 + 注释心跳；写失败即断开会话。
func (sess *sseSession) writeLoop(ctx context.Context) {
	defer close(sess.done)
	ticker := time.NewTicker(sess.srv.sseHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case env := <-sess.buf.ch:
			if err := sess.write(sseEventFrame(env)); err != nil {
				sess.srv.logger().Warn("SSE 写失败，断开会话", "channel", sess.channelID, "session", sess.id, "err", err)
				sess.close()
				return
			}
		case <-ticker.C:
			if err := sess.write(": ping\n\n"); err != nil { // 注释行心跳（SSE 兼容）
				sess.srv.logger().Warn("SSE 心跳写失败，断开会话", "channel", sess.channelID, "session", sess.id, "err", err)
				sess.close()
				return
			}
		}
	}
}

// sseEventFrame 组装 SSE 事件帧：event: message + data 行（多行信封逐行 data: 前缀）。
func sseEventFrame(env []byte) string {
	var sb strings.Builder
	sb.WriteString("event: message\n")
	for _, line := range strings.Split(string(env), "\n") {
		sb.WriteString("data: ")
		sb.WriteString(line)
		sb.WriteString("\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

// handleSSE 处理 GET /sse/{channel_id}：
// 渠道 token 鉴权（?token= / Authorization 头）→ 事件流响应 → 注册会话。
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	channelID := r.PathValue("channel_id")
	if channelID == "" {
		writeAuthError(w, "缺少渠道 ID")
		return
	}
	if !s.authorize(r, channelID) {
		s.logger().Warn("SSE 连接鉴权失败", "channel", channelID, "remote", r.RemoteAddr)
		writeAuthError(w, "token 无效")
		return
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")          // 反代不缓冲
	h.Set("Access-Control-Allow-Origin", "*") // 客户端跨域订阅（token 鉴权）
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	sess := &sseSession{
		srv:       s,
		id:        newSessionID("sse"),
		channelID: channelID,
		buf:       newBufferedSender(sendBuffer),
		w:         w,
		rc:        rc,
		done:      make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(r.Context())
	sess.cancel = cancel

	// 初始帧：重连间隔 + 立即 flush（EventSource onopen 即触发）。
	if err := sess.write("retry: 5000\n\n"); err != nil {
		s.logger().Warn("SSE 初始帧写失败（检查中间件是否实现 Unwrap）", "channel", channelID, "err", err)
		cancel()
		return
	}

	session := sess.session()
	s.reg.Join(channelID, session)
	s.logger().Info("SSE 会话接入", "channel", channelID, "session", session.ID)
	defer func() {
		sess.close()
		<-sess.done // 写协程退出后再返回，避免向已断开连接写
		s.logger().Info("SSE 会话断开", "channel", channelID, "session", session.ID)
	}()

	go sess.writeLoop(ctx)
	<-ctx.Done() // 客户端断开或会话被关闭
}
