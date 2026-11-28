package api

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/hosted"
	"github.com/hi-mr-wind/herald/internal/obs"
)

// loggingMiddleware 记录每个请求的结构化访问日志（方法/路径/状态/耗时/操作者），
// 供系统日志页观测。/healthz 静默跳过。
// 一行形如：http method=GET path=/v1/... status=200 dur=12ms actor=xxx
//
// 链路为 logging(auth(mux))：auth 的 WithContext 对本层不可见，
// 因此把 actorBox 放进请求 context 供 auth 中间件回填（同包协作），
// 读取顺序：ActorFrom(ctx) → actorBox → "-"。

// actorBox 是日志中间件放进请求 context 的可变槽（同一请求内单协程读写）。
type actorBox struct{ actor string }

// actorBoxKey 是 actorBox 的 context key（包内私有）。
type actorBoxKey struct{}

// actorFromRequest 解析操作者：auth 注入的 context actor 优先，其次回填槽。
func actorFromRequest(ctx context.Context, box *actorBox) string {
	if a := ActorFrom(ctx); a != "" {
		return a
	}
	if box != nil && box.actor != "" {
		return box.actor
	}
	return "-"
}

// statusRecorder 透传 ResponseWriter 并记录状态码。
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

// Unwrap 返回被包装的 ResponseWriter（http.ResponseController 靠它找到
// Flusher/Hijacker —— 缺了它 SSE 等长连接的 Flush 会报 ErrNotSupported）。
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status = code
		r.wrote = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.status = http.StatusOK
		r.wrote = true
	}
	return r.ResponseWriter.Write(b)
}

// loggingMiddleware 记录每个请求一行访问日志。由 server.Handler 挂链。
func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		box := &actorBox{}
		r = r.WithContext(context.WithValue(r.Context(), actorBoxKey{}, box))
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()

		// 入口 span：每请求一个（/healthz 除外，与访问日志同口径），名
		// "http <method> <route>"。notify handler 在请求内回填 message_id
		// （obs.SetAttrs），此处补 http.status 与 actor 后结束。
		ctx, end := obs.StartSpan(r.Context(), "http "+r.Method+" "+r.URL.Path,
			obs.String("http.method", r.Method))
		r = r.WithContext(ctx)
		next.ServeHTTP(rec, r)
		obs.SetAttrs(r.Context(),
			obs.Int("http.status", rec.status),
			obs.String("actor", actorFromRequest(r.Context(), box)))
		end()

		s.logger().Info("http",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"dur", fmt.Sprintf("%dms", time.Since(start).Milliseconds()),
			"actor", actorFromRequest(r.Context(), box),
		)
	})
}

// logger 返回访问日志出口，Server.Log 未设置时用 slog.Default()。
func (s *Server) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// —— 安全响应头 ——

// securityHeadersMiddleware 给 SPA/API 响应加基础安全头：
// X-Content-Type-Options: nosniff（禁 MIME 嗅探）、
// X-Frame-Options: DENY（禁 iframe 内嵌点击劫持）、
// Referrer-Policy: no-referrer（不外泄 Referer，托管端点 ?token= 查询串
// 也不会经 Referer 泄给外站）。
//
// hosted 连接端点（/sse/、/ws/）豁免：客户端是客户程序/浏览器跨域订阅，
// 需保留其自有 CORS 语义（见 internal/hosted），不在其上加帧/来源策略。
func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostedStreamPath(r.URL.Path) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "no-referrer")
		}
		next.ServeHTTP(w, r)
	})
}

// hostedStreamPath 判断是否 hosted 流式连接端点（SSE/WS，安全头豁免）。
func hostedStreamPath(path string) bool {
	return strings.HasPrefix(path, hosted.SSEPathPrefix) || strings.HasPrefix(path, hosted.WSPathPrefix)
}

// clientIP 取客户端 IP（RemoteAddr 的主机部分）。
// 不信任 X-Forwarded-For（可伪造）；反代部署需在网络层保证来源可信，
// 或在部署层终止后透传真实 IP（见 docs/security.md 部署硬化清单）。
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
