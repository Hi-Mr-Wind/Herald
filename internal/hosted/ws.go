package hosted

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// wsSession 是一条 WebSocket 连接会话：每会话发送缓冲（64 条，满则断开慢消费者）
// + 写协程（文本帧信封 / ping 心跳）+ 读协程（排空入站并驱动 pong）。
type wsSession struct {
	srv       *Server
	id        string
	channelID string
	buf       *bufferedSender
	conn      *websocket.Conn

	closeOnce sync.Once
	cancel    context.CancelFunc
	wg        sync.WaitGroup // 读/写两协程
}

// session 组装注册表用的 Session 视图。
func (sess *wsSession) session() *Session {
	return &Session{
		ID:          sess.id,
		ChannelID:   sess.channelID,
		ConnectedAt: time.Now(),
		Send:        sess.buf.send,
		Close:       sess.close,
	}
}

// close 幂等收尾：停读写协程 + 移出注册表（连接关闭在写协程）。
func (sess *wsSession) close() {
	sess.closeOnce.Do(func() {
		sess.cancel()
		sess.srv.reg.Leave(sess.channelID, sess.id)
	})
}

// writeLoop 写协程：信封文本帧 + ping/pong 心跳；写失败/心跳超时即断开。
func (sess *wsSession) writeLoop(ctx context.Context) {
	defer sess.wg.Done()
	ticker := time.NewTicker(sess.srv.wsPingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = sess.conn.Close(websocket.StatusNormalClosure, "")
			return
		case env := <-sess.buf.ch:
			wctx, cancel := context.WithTimeout(ctx, sess.srv.wsWriteWait)
			err := sess.conn.Write(wctx, websocket.MessageText, env)
			cancel()
			if err != nil {
				sess.srv.logger().Warn("WS 写失败，断开会话", "channel", sess.channelID, "session", sess.id, "err", err)
				sess.close()
				_ = sess.conn.CloseNow()
				return
			}
		case <-ticker.C:
			// Ping 等待 pong；超时视为连接已死。需并发 Reader（readLoop 在跑）。
			pctx, cancel := context.WithTimeout(ctx, sess.srv.wsPingWait)
			err := sess.conn.Ping(pctx)
			cancel()
			if err != nil {
				sess.srv.logger().Warn("WS 心跳超时，断开会话", "channel", sess.channelID, "session", sess.id, "err", err)
				sess.close()
				_ = sess.conn.CloseNow()
				return
			}
		}
	}
}

// readLoop 读协程：持续读取（客户端消息暂不消费，仅订阅端），
// 读取同时驱动库内控制帧处理（pong）；对端断开则收尾会话。
func (sess *wsSession) readLoop(ctx context.Context) {
	defer sess.wg.Done()
	for {
		if _, _, err := sess.conn.Read(ctx); err != nil {
			sess.close()
			return
		}
	}
}

// handleWS 处理 GET /ws/{channel_id}：
// 渠道 token 鉴权（?token= / Authorization 头，握手前 401）→ 升级 → 注册会话。
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	channelID := r.PathValue("channel_id")
	if channelID == "" {
		writeAuthError(w, "缺少渠道 ID")
		return
	}
	if !s.authorize(r, channelID) {
		s.logger().Warn("WS 连接鉴权失败", "channel", channelID, "remote", r.RemoteAddr)
		writeAuthError(w, "token 无效")
		return
	}

	// 客户端是客户产品的前端/服务（跨域订阅是常态），端点自身走渠道 token 鉴权。
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		s.logger().Warn("WS 握手失败", "channel", channelID, "err", err)
		return
	}

	sess := &wsSession{
		srv:       s,
		id:        newSessionID("ws"),
		channelID: channelID,
		buf:       newBufferedSender(sendBuffer),
		conn:      conn,
	}
	ctx, cancel := context.WithCancel(r.Context())
	sess.cancel = cancel

	session := sess.session()
	s.reg.Join(channelID, session)
	s.logger().Info("WS 会话接入", "channel", channelID, "session", session.ID)
	defer func() {
		sess.close()
		sess.wg.Wait()
		s.logger().Info("WS 会话断开", "channel", channelID, "session", session.ID)
	}()

	sess.wg.Add(2)
	go sess.writeLoop(ctx)
	go sess.readLoop(ctx)
	<-ctx.Done() // 客户端断开或会话被关闭
}
