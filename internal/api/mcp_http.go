package api

import (
	"context"
	"net/http"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hi-mr-wind/herald/internal/mcp"
)

// 内置 MCP HTTP 端点（Streamable HTTP）：主服务直接暴露 MCP，不必另起
// stdio 二进制（cmd/herald-mcp 仍保留，两种模式对照见 docs/mcp.md）。
//
// 传输选型：go-sdk v1.8.0 的 mcp.NewStreamableHTTPHandler（官方 Streamable
// HTTP 服务端）。配置 Stateless+JSONResponse——每个请求独立建会话与 Server
// （免会话粘滞、多实例无需共享状态），响应用单条 application/json（streamable
// HTTP 允许 JSON 与 SSE 二选一；无会话即无服务端推送可流）。
//
// 鉴权：挂进 authMiddleware 链（Bearer = 会话 token / API Key / 主密钥）。
// 工具执行经 mcp.NewLocalClient 把 REST 调用直接落回本服务 handler 链，
// 并继承调用方 Bearer 身份——审计 actor、访问日志与 stdio 模式一致。
//
// 开关：每次请求读设置 mcp_enabled（缺省 "true"）；"false" 时 503
// {"error":"MCP 端点已在设置中禁用"}——PUT /v1/admin/settings 热生效，
// 无需重启（不缓存，MCP 请求低频，读设置的成本可忽略）。

// mountMCPRoutes 把 MCP 端点挂到 mux（/mcp 及其子路径）。
// chain 是完整 handler 链，供进程内工具执行回落；必须在 chain 构造后调用
// （http.ServeMux 按请求时查表，注册顺序无碍）。
func (s *Server) mountMCPRoutes(mux *http.ServeMux, chain http.Handler) {
	handler := mcpsdk.NewStreamableHTTPHandler(func(r *http.Request) *mcpsdk.Server {
		// 每请求按调用方身份建 Server：工具执行继承该 Bearer（见 NewLocalClient）。
		return mcp.NewServer(mcp.NewLocalClient(chain, bearerToken(r)))
	}, &mcpsdk.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})
	mux.Handle("/mcp", s.mcpEnabledGate(handler))
	mux.Handle("/mcp/", s.mcpEnabledGate(handler))
}

// mcpEnabledGate 请求级检查设置 mcp_enabled（缺省 true；非 "false" 均视为启用，
// 读侧容错脏数据）。PUT 设置即热生效（下次请求生效）。
func (s *Server) mcpEnabledGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.mcpEnabled(r.Context()) {
			writeErr(w, http.StatusServiceUnavailable, "MCP 端点已在设置中禁用")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// mcpEnabled 读取 mcp_enabled 设置：缺失或读取失败按缺省 true（启用）。
func (s *Server) mcpEnabled(ctx context.Context) bool {
	st, err := s.Store.GetSetting(ctx, SettingMCPEnabled)
	if err != nil || st == nil {
		return true
	}
	return st.Value != "false"
}
