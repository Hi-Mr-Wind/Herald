// Package api 提供 HTTP 接入层：POST /v1/notify、消息查询与管理面 CRUD。
// 全部 handler 只做协议转换，业务在 engine 与 store（薄适配原则，ADR-0005 同理）。
package api

import (
	"embed"
	_ "embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"sync"

	"github.com/hi-mr-wind/herald/internal/auth"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/hosted"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/state"
	"github.com/hi-mr-wind/herald/internal/store"
)

//go:embed web
var webFS embed.FS

// breakerReporter 是渠道健康度上报接口（state.Gate 实现）。
type breakerReporter interface {
	BreakerSnapshots() map[string]state.BreakerSnapshot
}

// Server 聚合 API 依赖。APIKey 非空时对 /v1/* 启用 Bearer 鉴权。
type Server struct {
	Store    store.Store
	Plugins  *plugin.Registry
	Manager  *plugin.Manager
	Enqueuer *engine.Enqueuer
	// Gate 提供熔断器快照（渠道健康度）；可 nil。
	Gate breakerReporter
	// Series 提供内存时序汇总（GET /v1/admin/metrics/summary）；可 nil（返回零汇总）。
	Series *obs.Series
	Sys    *obs.SysSampler // 系统资源采样（可空 → summary 给零值）
	// ApplySettings 是全局设置热生效回调（PUT /v1/admin/settings 后调用，
	// 入参为合并默认值后的完整设置）；可 nil。
	ApplySettings func([]store.Setting)
	// MetricsHandler 挂 /metrics（Prometheus）；可 nil。
	MetricsHandler http.Handler
	// LogRing 提供最近系统日志（/v1/admin/logs）；可 nil。
	LogRing interface{ Lines(last int) []string }
	// Hosted 是 hosted 渠道运行时（/sse、/ws 连接端点 + 在线会话表）；可 nil。
	Hosted *hosted.Server
	// AssetsDir 是附件资产库的文件根目录（缺省 data/assets）；
	// 实际布局 <AssetsDir>/<id2>/<id>（两级目录，内容寻址分片）。
	AssetsDir string
	APIKey    string
	Log       *slog.Logger

	// LoginLimiter 是登录限流器（internal/auth 内存令牌桶，每 IP+用户名
	// 默认 10 次/分钟）；nil 时懒初始化默认限流。可注入自定义额度（测试）。
	LoginLimiter *auth.LoginLimiter
	loginOnce    sync.Once
}

// Handler 组装全部路由。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// 分域路由（各域在独立文件实现：auth/market/metrics）。
	s.registerAuthRoutes(mux)
	s.registerMarketRoutes(mux)
	s.registerMetricsRoutes(mux)

	// 管理台 SPA（构建产物内嵌，HashRouter 只需根路径与静态资源）。
	// public/ 下的根级文件（logo-dark.svg / icon.svg / favicon.*）也必须能直接
	// 访问：只挂 /assets/ 会让 /logo-dark.svg 404，表现为登录页与顶栏 logo 消失。
	if webRoot, err := fs.Sub(webFS, "web"); err == nil {
		files := http.FileServer(http.FS(webRoot))
		mux.Handle("GET /assets/", files)
		mux.HandleFunc("GET /{$}", serveIndex(webRoot))
		mux.HandleFunc("GET /admin", serveIndex(webRoot))
		// 兜底静态文件：命中内嵌产物里的根级文件就返回，否则 404。
		// 前端路由都在 # 之后（HashRouter），不依赖服务端回退到 index.html。
		// 注意用无方法模式 "/"（而不是 "GET /"）：/mcp 等无方法注册的更具体
		// 路径不会与它冲突（Go 1.22 ServeMux 的 pattern 包含关系）。
		mux.Handle("/", files)
	}

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// hosted 连接端点（/sse/{channel_id}、/ws/{channel_id}）：与 SPA 同层公开
	// 路由区（authWhitelisted 放行），鉴权走渠道级 token 而非 Bearer。
	s.mountHostedRoutes(mux, s.Hosted)

	mux.HandleFunc("POST /v1/notify", s.handleNotify)
	mux.HandleFunc("POST /v1/notify/batch", s.handleNotifyBatch)
	mux.HandleFunc("GET /v1/messages/{id}", s.handleGetMessage)
	mux.HandleFunc("POST /v1/messages/{id}/replay", s.handleReplay)

	// 附件资产库（assets.go）：POST /v1/assets 需鉴权，
	// GET /v1/assets/{id} 公开只读（authWhitelisted 白名单，前端 <img> 用）。
	s.registerAssetRoutes(mux)

	mux.HandleFunc("GET /v1/admin/channels", s.handleListChannels)
	mux.HandleFunc("POST /v1/admin/channels", s.handleCreateChannel)
	mux.HandleFunc("GET /v1/admin/channels/{id}", s.handleGetChannel)
	mux.HandleFunc("PUT /v1/admin/channels/{id}", s.handleUpdateChannel)
	mux.HandleFunc("DELETE /v1/admin/channels/{id}", s.handleDeleteChannel)
	mux.HandleFunc("POST /v1/admin/channels/{id}/test", s.handleTestChannel)

	mux.HandleFunc("GET /v1/admin/plugins", s.handleListPlugins)
	mux.HandleFunc("GET /v1/admin/plugins/{id}/readme", s.handlePluginReadme)
	mux.HandleFunc("POST /v1/admin/plugins", s.handleInstallPlugin)
	mux.HandleFunc("POST /v1/admin/plugins/{id}/enable", s.handleEnablePlugin)
	mux.HandleFunc("POST /v1/admin/plugins/{id}/disable", s.handleDisablePlugin)
	mux.HandleFunc("DELETE /v1/admin/plugins/{id}", s.handleUninstallPlugin)

	mux.HandleFunc("GET /v1/admin/channels/{id}/health", s.handleChannelHealth)
	mux.HandleFunc("GET /v1/admin/health", s.handleAllHealth)
	mux.HandleFunc("GET /v1/admin/messages", s.handleListMessages)
	mux.HandleFunc("GET /v1/admin/audit", s.handleListAudit)
	mux.HandleFunc("GET /v1/admin/dead-letters", s.handleListDeadDeliveries)
	mux.HandleFunc("GET /v1/admin/logs", s.handleLogs)
	if s.MetricsHandler != nil {
		mux.Handle("GET /metrics", s.MetricsHandler)
	}

	mux.HandleFunc("GET /v1/admin/routes", s.handleListRoutes)
	mux.HandleFunc("POST /v1/admin/routes", s.handleCreateRoute)
	mux.HandleFunc("GET /v1/admin/routes/{id}", s.handleGetRoute)
	mux.HandleFunc("PUT /v1/admin/routes/{id}", s.handleUpdateRoute)
	mux.HandleFunc("DELETE /v1/admin/routes/{id}", s.handleDeleteRoute)
	mux.HandleFunc("GET /v1/admin/routes/{id}/runs", s.handleListRuns)
	mux.HandleFunc("POST /v1/admin/routes/{id}/dry-run", s.handleDryRun)
	mux.HandleFunc("GET /v1/admin/runs/{id}", s.handleGetRun)
	mux.HandleFunc("POST /v1/admin/workflow/validate", s.handleValidateWorkflow)
	mux.HandleFunc("POST /v1/admin/workflows/generate", s.handleGenerateWorkflow)
	mux.HandleFunc("POST /v1/admin/workflows/generate/stream", s.handleGenerateWorkflowStream)
	mux.HandleFunc("POST /v1/admin/llm/test", s.handleLLMTest)

	// 链路：安全头 → 访问日志 → 鉴权 → 路由（SSE/WS 端点安全头豁免）。
	chain := s.securityHeadersMiddleware(s.loggingMiddleware(s.authMiddleware(mux)))
	// 内置 MCP HTTP 端点（/mcp）后注册：进程内工具执行回落 chain，
	// http.ServeMux 按请求时查表，注册顺序无碍（详见 mcp_http.go）。
	s.mountMCPRoutes(mux, chain)
	return chain
}

// serveIndex 返回内嵌 SPA 的 index.html。
func serveIndex(webRoot fs.FS) http.HandlerFunc {
	page, _ := fs.ReadFile(webRoot, "index.html")
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	}
}

// —— 通用 JSON 助手 ——

const maxBodyBytes = 1 << 20 // 1MB

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(v); err != nil {
		return err
	}
	return nil
}

// mapStoreErr 把存储错误映射为 HTTP 状态码；返回 false 表示是系统错误。
func mapStoreErr(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "记录不存在")
		return true
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "ID 或引用冲突")
		return true
	}
	writeErr(w, http.StatusInternalServerError, "内部错误")
	return true
}
