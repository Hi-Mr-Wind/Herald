package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/flow"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
)

// idPattern 与插件规范 §3.1 一致：小写字母开头，可含数字与连字符。
var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,63}$`)

// —— 渠道 ——

type channelDTO struct {
	ID         string          `json:"id"`
	ProviderID string          `json:"provider_id"`
	Name       string          `json:"name"`
	Config     json.RawMessage `json:"config"`
	Enabled    bool            `json:"enabled"`
	Version    int             `json:"version"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

type channelRequest struct {
	ID         string          `json:"id"`
	ProviderID string          `json:"provider_id"`
	Name       string          `json:"name"`
	Config     json.RawMessage `json:"config"`
	Enabled    *bool           `json:"enabled"`
}

func toChannelDTO(c store.ChannelRecord) channelDTO {
	return channelDTO{
		ID: c.ID, ProviderID: c.ProviderID, Name: c.Name,
		Config: c.Config, Enabled: c.Enabled, Version: c.Version,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
}

func (s *Server) handleListChannels(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListChannels(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取渠道列表失败")
		return
	}
	out := make([]channelDTO, 0, len(list))
	for _, c := range list {
		out = append(out, toChannelDTO(c))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetChannel(w http.ResponseWriter, r *http.Request) {
	c, err := s.Store.GetChannel(r.Context(), r.PathValue("id"))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toChannelDTO(*c))
}

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	var req channelRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	rec, code, msg := s.validateChannel(req, time.Now(), 1)
	if msg != "" {
		writeErr(w, code, msg)
		return
	}
	if err := s.Store.CreateChannel(r.Context(), rec); err != nil {
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "channel.create", "channel", rec.ID, rec.ProviderID)
	writeJSON(w, http.StatusCreated, toChannelDTO(rec))
}

func (s *Server) handleUpdateChannel(w http.ResponseWriter, r *http.Request) {
	var req channelRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	id := r.PathValue("id")
	req.ID = id // 路径为准
	old, err := s.Store.GetChannel(r.Context(), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	rec, code, msg := s.validateChannel(req, time.Now(), old.Version+1)
	if msg != "" {
		writeErr(w, code, msg)
		return
	}
	rec.CreatedAt = old.CreatedAt
	if err := s.Store.UpdateChannel(r.Context(), rec); err != nil {
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "channel.update", "channel", id, "")
	writeJSON(w, http.StatusOK, toChannelDTO(rec))
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	err := s.Store.DeleteChannel(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "渠道仍被路由引用，请先解除绑定")
			return
		}
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "channel.delete", "channel", r.PathValue("id"), "")
	w.WriteHeader(http.StatusNoContent)
}

// validateChannel 做请求级校验并组装记录：ID 格式、插件存在、config 过插件校验。
func (s *Server) validateChannel(req channelRequest, now time.Time, version int) (store.ChannelRecord, int, string) {
	if req.ID == "" || !idPattern.MatchString(req.ID) {
		return store.ChannelRecord{}, http.StatusBadRequest, "id 必须匹配 ^[a-z][a-z0-9-]{1,63}$"
	}
	if req.ProviderID == "" {
		return store.ChannelRecord{}, http.StatusBadRequest, "provider_id 必填"
	}
	if req.Name == "" {
		return store.ChannelRecord{}, http.StatusBadRequest, "name 必填"
	}
	p, ok := s.Plugins.Get(req.ProviderID)
	if !ok {
		return store.ChannelRecord{}, http.StatusBadRequest, "插件 " + req.ProviderID + " 未安装"
	}
	cfg := req.Config
	if len(cfg) == 0 {
		cfg = json.RawMessage("{}")
	}
	// hosted 渠道：把渠道记录 id 注入配置 channel 键（缺省值），
	// hosted 插件 Send 据此广播到 /sse、/ws/{channel_id} 的在线会话。
	if p.Mode() == core.ModeHosted {
		cfg = plugin.InjectChannelID(cfg, req.ID)
	}
	if err := p.Validate(cfg); err != nil {
		return store.ChannelRecord{}, http.StatusBadRequest, "渠道配置校验失败: " + err.Error()
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	return store.ChannelRecord{
		ID: req.ID, ProviderID: req.ProviderID, Name: req.Name,
		Config: cfg, Enabled: enabled, Version: version,
		CreatedAt: now, UpdatedAt: now,
	}, 0, ""
}

// —— 路由 ——

type routeDTO struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Strategy   json.RawMessage `json:"strategy"`
	Workflow   json.RawMessage `json:"workflow,omitempty"`
	ChannelIDs []string        `json:"channel_ids"`
	Enabled    bool            `json:"enabled"`
	Version    int             `json:"version"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

type routeRequest struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Strategy   json.RawMessage `json:"strategy"` // 字符串 "fanout" 或策略对象（policy-spec §2）
	Workflow   json.RawMessage `json:"workflow"` // 可选：PipelineSpec JSON（pipeline-dsl），非空则走工作流执行
	ChannelIDs []string        `json:"channel_ids"`
	Enabled    *bool           `json:"enabled"`
}

func toRouteDTO(r store.RouteRecord) routeDTO {
	return routeDTO{
		ID: r.ID, Name: r.Name, Strategy: r.StrategyJSON, Workflow: r.Workflow,
		ChannelIDs: r.ChannelIDs, Enabled: r.Enabled, Version: r.Version,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

func (s *Server) handleListRoutes(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListRoutes(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取路由列表失败")
		return
	}
	out := make([]routeDTO, 0, len(list))
	for _, rt := range list {
		out = append(out, toRouteDTO(rt))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetRoute(w http.ResponseWriter, r *http.Request) {
	rt, err := s.Store.GetRoute(r.Context(), r.PathValue("id"))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toRouteDTO(*rt))
}

func (s *Server) handleCreateRoute(w http.ResponseWriter, r *http.Request) {
	var req routeRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	rec, code, msg := s.validateRoute(req, r, time.Now(), 1)
	if msg != "" {
		writeErr(w, code, msg)
		return
	}
	if err := s.Store.CreateRoute(r.Context(), rec); err != nil {
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "route.create", "route", rec.ID, "")
	writeJSON(w, http.StatusCreated, toRouteDTO(rec))
}

func (s *Server) handleUpdateRoute(w http.ResponseWriter, r *http.Request) {
	var req routeRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	id := r.PathValue("id")
	req.ID = id
	old, err := s.Store.GetRoute(r.Context(), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	rec, code, msg := s.validateRoute(req, r, time.Now(), old.Version+1)
	if msg != "" {
		writeErr(w, code, msg)
		return
	}
	rec.CreatedAt = old.CreatedAt
	if err := s.Store.UpdateRoute(r.Context(), rec); err != nil {
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "route.update", "route", id, "")
	writeJSON(w, http.StatusOK, toRouteDTO(rec))
}

func (s *Server) handleDeleteRoute(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.DeleteRoute(r.Context(), r.PathValue("id")); err != nil {
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "route.delete", "route", r.PathValue("id"), "")
	w.WriteHeader(http.StatusNoContent)
}

// validateRoute 组装路由记录：ID 格式、strategy 白名单、绑定渠道必须存在。
func (s *Server) validateRoute(req routeRequest, r *http.Request, now time.Time, version int) (store.RouteRecord, int, string) {
	if req.ID == "" || !idPattern.MatchString(req.ID) {
		return store.RouteRecord{}, http.StatusBadRequest, "id 必须匹配 ^[a-z][a-z0-9-]{1,63}$"
	}
	if req.Name == "" {
		return store.RouteRecord{}, http.StatusBadRequest, "name 必填"
	}
	strategyJSON := req.Strategy
	if len(strategyJSON) == 0 {
		strategyJSON = json.RawMessage(`"fanout"`)
	}
	strat, err := core.ParseStrategy(strategyJSON)
	if err != nil {
		return store.RouteRecord{}, http.StatusBadRequest, err.Error()
	}
	// 策略引用的渠道必须在绑定集内（防止拼写错误静默丢通知）。
	bound := make(map[string]bool, len(req.ChannelIDs))
	for _, cid := range req.ChannelIDs {
		bound[cid] = true
	}
	for _, ch := range strat.ReferencedChannels() {
		if !bound[ch] {
			return store.RouteRecord{}, http.StatusBadRequest, "策略引用了未绑定的渠道 " + ch
		}
	}
	// 工作流路由：结构校验（flow.Validate）；send 节点引用的渠道**自动绑定**到
	// 路由（channel_ids 并集），保证路由列表显示与运行时实际投递一致。
	channelIDs := append([]string(nil), req.ChannelIDs...)
	if len(req.Workflow) > 0 {
		var spec core.PipelineSpec
		if uerr := json.Unmarshal(req.Workflow, &spec); uerr != nil {
			return store.RouteRecord{}, http.StatusBadRequest, "工作流定义不是合法 JSON: " + uerr.Error()
		}
		if verr := flow.Validate(spec); verr != nil {
			return store.RouteRecord{}, http.StatusBadRequest, "工作流校验失败: " + verr.Error()
		}
		seen := make(map[string]bool, len(channelIDs))
		for _, cid := range channelIDs {
			seen[cid] = true
		}
		for _, n := range spec.Nodes {
			if n.Type != "send" {
				continue
			}
			var w struct {
				Channel string `json:"channel"`
			}
			_ = json.Unmarshal(n.With, &w)
			if w.Channel != "" && !seen[w.Channel] {
				seen[w.Channel] = true
				channelIDs = append(channelIDs, w.Channel)
			}
		}
	}
	// 提供 workflow 即可为空渠道（编辑中间态：新建空工作流进编辑器慢慢画）；
	// send 节点引用的渠道在上方已自动并入 channelIDs（显示与运行一致）。
	if len(channelIDs) == 0 && len(req.Workflow) == 0 {
		return store.RouteRecord{}, http.StatusBadRequest, "channel_ids 不能为空（或提供 workflow）"
	}
	for _, cid := range channelIDs {
		if _, err := s.Store.GetChannel(r.Context(), cid); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return store.RouteRecord{}, http.StatusBadRequest, "渠道 " + cid + " 不存在"
			}
			return store.RouteRecord{}, http.StatusInternalServerError, "读取渠道 " + cid + " 失败"
		}
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	return store.RouteRecord{
		ID: req.ID, Name: req.Name, StrategyJSON: strategyJSON, Workflow: req.Workflow,
		ChannelIDs: channelIDs, Enabled: enabled, Version: version,
		CreatedAt: now, UpdatedAt: now,
	}, 0, ""
}
