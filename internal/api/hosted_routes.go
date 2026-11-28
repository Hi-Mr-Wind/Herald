// hosted 连接端点挂载（docs/specs/hosted-and-mqtt.md §2）：
// GET /sse/{channel_id}、GET /ws/{channel_id} 走渠道级 token（channel config
// 的 token 字段），不走管理面 Bearer 鉴权 —— 与 SPA 同层公开路由区
// （authWhitelisted 放行前缀），订阅方是客户程序而非管理台用户。
package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/hi-mr-wind/herald/internal/hosted"
	"github.com/hi-mr-wind/herald/internal/store"
)

// mountHostedRoutes 把 hosted 连接端点挂到 mux（authMiddleware 白名单区）。
// hs.Tokens 未注入时用 store 兜底解析渠道 token（channel config 的 token）。
func (s *Server) mountHostedRoutes(mux *http.ServeMux, hs *hosted.Server) {
	if hs == nil {
		return
	}
	if hs.Tokens == nil && s.Store != nil {
		hs.Tokens = storeTokenSource(s.Store)
	}
	hs.Mount(mux)
}

// storeTokenSource 从渠道配置解析连接令牌：渠道不存在/配置不可解析 → 拒绝。
func storeTokenSource(st store.Store) hosted.TokenSource {
	return func(ctx context.Context, channelID string) (string, bool) {
		ch, err := st.GetChannel(ctx, channelID)
		if err != nil {
			return "", false
		}
		var cfg map[string]any
		if err := json.Unmarshal(ch.Config, &cfg); err != nil {
			return "", false
		}
		tok, _ := cfg["token"].(string)
		return tok, true
	}
}

// hostedOnline 返回渠道 hosted 在线会话数（非 hosted 渠道/未接入运行时为 0）。
func (s *Server) hostedOnline(channelID string) int {
	if s.Hosted == nil {
		return 0
	}
	return s.Hosted.Online(channelID)
}
