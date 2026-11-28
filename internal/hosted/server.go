package hosted

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
)

// 传输端点（docs/specs/hosted-and-mqtt.md §2.4）：
//
//	GET /sse/{channel_id}  SSE 事件流（event: message + data 信封）
//	GET /ws/{channel_id}   WebSocket（文本帧信封）
//
// 连接端点挂在管理面 Bearer 鉴权之外（api.authWhitelisted 放行前缀），
// 鉴权走渠道级 token（channel config 的 token 字段，x-secret）。
const (
	SSEPathPrefix = "/sse/"
	WSPathPrefix  = "/ws/"
)

// TokenSource 解析渠道的期望连接令牌（channel config 的 token）。
// ok=false 表示渠道不存在/不可解析 → 拒绝连接（fail-closed）。
type TokenSource func(ctx context.Context, channelID string) (token string, ok bool)

// Server 是 hosted 运行时：会话注册表 + 连接端点 + 鉴权。
// 由 main 构造一份，api 挂载端点，hosted 插件经 Broadcast 投递。
type Server struct {
	// Registry 会话注册表（Join/Leave/Broadcast/Online）。
	Registry Registry
	// Tokens 渠道 token 来源（main/api 注入 store 查询）；nil 时拒绝全部连接。
	Tokens TokenSource
	Log    *slog.Logger
	// Broadcaster 跨实例广播总线（可选）：非 nil 时 Broadcast 额外 Publish，
	// 远端消息回环写本地会话。nil = 单实例，行为与现状完全一致。
	Broadcaster Broadcaster

	reg *registry // NewServer 装入的具体实现（Close 收口全部会话）

	// 心跳与写超时间隔（可调，测试用；零值取默认）。
	sseHeartbeat time.Duration // SSE 注释心跳，缺省 15s
	sseWriteWait time.Duration // SSE 单次写超时（写阻塞即断开），缺省 10s
	wsPingEvery  time.Duration // WS ping/pong 心跳，缺省 30s
	wsPingWait   time.Duration // WS ping 等待 pong 超时，缺省 10s
	wsWriteWait  time.Duration // WS 单次写超时，缺省 10s
}

// NewServer 创建 hosted 运行时（会话表 + 传输参数缺省值）。
func NewServer(log *slog.Logger) *Server {
	reg := newRegistry()
	return &Server{
		Registry:     reg,
		reg:          reg,
		Log:          log,
		sseHeartbeat: 15 * time.Second,
		sseWriteWait: 10 * time.Second,
		wsPingEvery:  30 * time.Second,
		wsPingWait:   10 * time.Second,
		wsWriteWait:  10 * time.Second,
	}
}

// Mount 把连接端点挂到 mux（GET /sse/{channel_id}、GET /ws/{channel_id}）。
// 需挂载在管理面 Bearer 鉴权之外（api.hosted_routes 负责挂载位置）。
func (s *Server) Mount(mux *http.ServeMux) {
	mux.HandleFunc("GET "+SSEPathPrefix+"{channel_id}", s.handleSSE)
	mux.HandleFunc("GET "+WSPathPrefix+"{channel_id}", s.handleWS)
}

// Broadcast 把信封写给渠道全部在线会话（hosted 插件 Send 的投递原语）。
// 返回逐会话结果（按会话 ID 排序）与 online（成功写入数）/failed
// （写失败并被移除的会话数）。
//
// 配置了 Broadcaster 时额外 Publish 到跨实例总线（远端实例写各自的本地
// 会话）；本实例的回环消息由订阅侧按 origin 丢弃，不重发。
func (s *Server) Broadcast(channelID string, env []byte) (results []SessionResult, online, failed int) {
	results, online, failed = s.reg.Broadcast(channelID, env)
	if s.Broadcaster != nil {
		if err := s.Broadcaster.Publish(channelID, env); err != nil {
			// 发布失败不影响本地会话投递（可用性优先）；远端实例暂时收不到。
			s.logger().Warn("跨实例广播发布失败（本地已投递）", "channel", channelID, "err", err)
		}
	}
	if failed > 0 {
		s.logger().Warn("部分会话写入失败已断开", "channel", channelID, "failed", failed, "online", online)
	}
	return results, online, failed
}

// StartBroadcast 启动跨实例广播订阅回环：远端实例发布的信封写入本地会话
// （只写本地，不再转发）。Broadcaster 为 nil 时为空操作（单实例行为）。
// 返回后订阅已建立；回环在后台运行直到 ctx 取消。
func (s *Server) StartBroadcast(ctx context.Context) error {
	if s.Broadcaster == nil {
		return nil
	}
	return s.Broadcaster.Subscribe(ctx, func(channel string, envelope []byte) {
		results, online, failed := s.reg.Broadcast(channel, envelope)
		_ = results
		if failed > 0 {
			s.logger().Warn("远端广播部分会话写入失败已断开",
				"channel", channel, "failed", failed, "online", online)
		}
	})
}

// EnableRedisBroadcast 按配置启用跨实例广播（main 一行装配）：
// redis.addr 空 = 不启用（单实例，行为与现状完全一致）；非空则接入
// Redis pub/sub 总线并启动订阅回环。出错返回 error 由调用方告警。
func (s *Server) EnableRedisBroadcast(ctx context.Context, redisAddr, redisPassword string, redisDB int) error {
	if strings.TrimSpace(redisAddr) == "" {
		return nil // 未配置 Redis：单实例行为不变
	}
	s.Broadcaster = NewRedisBroadcasterAddr(redisAddr, redisPassword, redisDB, "", s.logger())
	return s.StartBroadcast(ctx)
}

// Online 返回渠道在线会话数（管理台渠道健康度）。
func (s *Server) Online(channelID string) int {
	return s.reg.Online(channelID)
}

// Close 关闭全部在线会话（进程关停）并释放广播总线。
func (s *Server) Close() {
	s.reg.closeAll()
	if s.Broadcaster != nil {
		_ = s.Broadcaster.Close()
	}
}

func (s *Server) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// authorize 校验连接鉴权（渠道级 token）：
// 取 ?token=（SSE/EventSource 只能走 query）或 Authorization 头（Bearer 或原样），
// 与渠道配置的 token 常量时间比较。渠道 token 为空 = 该渠道不启用鉴权（auth: none）。
func (s *Server) authorize(r *http.Request, channelID string) bool {
	if s.Tokens == nil {
		return false // 未接入 token 来源：fail-closed
	}
	expected, ok := s.Tokens(r.Context(), channelID)
	if !ok {
		return false // 渠道不存在/配置不可解析
	}
	if expected == "" {
		return true // auth: none
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(clientToken(r))) == 1
}

// clientToken 提取客户端出示的令牌：query token 优先，其次 Authorization 头。
func clientToken(r *http.Request) string {
	if t := r.URL.Query().Get("token"); t != "" {
		return t
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if auth == "" {
		return ""
	}
	if scheme, token, ok := strings.Cut(auth, " "); ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(token)
	}
	return auth
}

// writeAuthError 鉴权失败响应（401 JSON，风格同 api 层）。
func writeAuthError(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"` + msg + `"}`))
}

// newSessionID 生成会话 ID。
func newSessionID(transport string) string {
	return core.NewID(transport)
}
