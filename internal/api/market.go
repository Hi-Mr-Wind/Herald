package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/market"
	"github.com/hi-mr-wind/herald/internal/store"
)

// 插件市场：Git 源识别/下载/安装/更新（internal/market 实现，这里只做协议适配）。

// marketCli 是插件市场客户端（默认官方端点；测试可替换）。
var marketCli = market.NewClient()

// marketSourceDTO 是 MarketSource 形状（web/src/api/types.ts）。
type marketSourceDTO struct {
	ID            string                    `json:"id,omitempty"`
	URL           string                    `json:"url"`
	Host          string                    `json:"host"`
	Owner         string                    `json:"owner"`
	Repo          string                    `json:"repo"`
	Branch        string                    `json:"branch,omitempty"`
	LastError     string                    `json:"last_error,omitempty"`
	LastCheckedAt *time.Time                `json:"last_checked_at,omitempty"`
	CreatedAt     *time.Time                `json:"created_at,omitempty"`
	Plugins       []market.MarketPluginInfo `json:"plugins,omitempty"`
}

// marketInstallResultDTO 是安装结果（{id, version, updated}）。
type marketInstallResultDTO struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Updated bool   `json:"updated"`
	// Signed 表示插件包是否带 SIGNATURE（市场来源通常为 false）。
	Signed bool `json:"signed"`
}

type marketURLRequest struct {
	URL string `json:"url"`
}

type marketInstallRequest struct {
	PluginID string `json:"plugin_id"`
}

// marketBatchInstallRequest 是批量安装请求（{"plugin_ids": ["a","b"]}）。
type marketBatchInstallRequest struct {
	PluginIDs []string `json:"plugin_ids"`
}

// marketBatchInstallDTO 是批量安装响应（逐条结果；单条失败不影响其它）。
type marketBatchInstallDTO struct {
	Results []market.BatchInstallResult `json:"results"`
}

func (s *Server) registerMarketRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/admin/market/resolve", s.handleMarketResolve)
	mux.HandleFunc("GET /v1/admin/market/sources", s.handleMarketListSources)
	mux.HandleFunc("POST /v1/admin/market/sources", s.handleMarketCreateSource)
	mux.HandleFunc("POST /v1/admin/market/sources/{id}/refresh", s.handleMarketRefreshSource)
	mux.HandleFunc("POST /v1/admin/market/sources/{id}/install", s.handleMarketInstall)
	mux.HandleFunc("POST /v1/admin/market/sources/{id}/install_batch", s.handleMarketInstallBatch)
	mux.HandleFunc("DELETE /v1/admin/market/sources/{id}", s.handleMarketDeleteSource)
}

// pluginListJSON 把插件清单序列化为缓存字符串（空清单存 "[]"，与"从未识别"区分）。
func pluginListJSON(list []market.MarketPluginInfo) string {
	if list == nil {
		return "[]"
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// marketManager 返回市场操作用的插件管理器（nil 安全）。
func (s *Server) marketManager() market.Installer {
	if s.Manager == nil {
		return nil
	}
	return s.Manager
}

// toMarketSourceDTO 组装 MarketSource 形状；branch 由 URL 现解析。
func toMarketSourceDTO(p store.PluginSource, plugins []market.MarketPluginInfo) marketSourceDTO {
	dto := marketSourceDTO{
		ID:            p.ID,
		URL:           p.URL,
		Host:          p.Host,
		Owner:         p.Owner,
		Repo:          p.Repo,
		LastError:     p.LastError,
		LastCheckedAt: p.LastCheckedAt,
		Plugins:       plugins,
	}
	// 列表接口不带 plugins 参数：回落到上次识别结果的缓存，避免每次打开市场都重下载归档。
	if plugins == nil && p.PluginsJSON != "" {
		var cached []market.MarketPluginInfo
		if json.Unmarshal([]byte(p.PluginsJSON), &cached) == nil && len(cached) > 0 {
			dto.Plugins = cached
		}
	}
	if !p.CreatedAt.IsZero() {
		t := p.CreatedAt
		dto.CreatedAt = &t
	}
	if ref, err := market.ParseSourceURL(p.URL); err == nil {
		dto.Branch = ref.Branch
	}
	return dto
}

// handleMarketResolve POST /v1/admin/market/resolve：识别仓库插件清单（不落库）。
// URL 非法 → 400；网络/404 等识别失败 → 200 + last_error（形状不变，便于前端内联展示）。
func (s *Server) handleMarketResolve(w http.ResponseWriter, r *http.Request) {
	var req marketURLRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	if _, err := market.ParseSourceURL(req.URL); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	info, _ := marketCli.Resolve(r.Context(), s.marketManager(), req.URL)
	if info == nil {
		writeErr(w, http.StatusBadRequest, "仓库地址不合法")
		return
	}
	s.audit(r, "market.resolve", "market", req.URL, info.LastError)
	writeJSON(w, http.StatusOK, toMarketSourceDTO(store.PluginSource{
		URL: info.URL, Host: info.Host, Owner: info.Owner, Repo: info.Repo,
		LastError: info.LastError, LastCheckedAt: &info.LastCheckedAt,
	}, info.Plugins))
}

// handleMarketListSources GET /v1/admin/market/sources：列出已登记的 Git 源；\n// plugins 取最近一次识别结果的缓存（从未识别过的源为空）。
func (s *Server) handleMarketListSources(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListPluginSources(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取插件市场源失败")
		return
	}
	out := make([]marketSourceDTO, 0, len(list))
	for _, p := range list {
		out = append(out, toMarketSourceDTO(p, nil))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleMarketCreateSource POST /v1/admin/market/sources：登记 Git 源（解析 host/owner/repo 落库）。
func (s *Server) handleMarketCreateSource(w http.ResponseWriter, r *http.Request) {
	var req marketURLRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	ref, err := market.ParseSourceURL(req.URL)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rec := store.PluginSource{
		ID:        core.NewID("src"),
		URL:       req.URL,
		Host:      ref.Kind,
		Owner:     ref.Owner,
		Repo:      ref.Repo,
		CreatedAt: time.Now(),
	}
	if err := s.Store.CreatePluginSource(r.Context(), rec); err != nil {
		mapStoreErr(w, err)
		return
	}

	// 登记后立刻识别一次：添加即能看到插件清单。识别失败只记 last_error，不影响登记。
	now := time.Now()
	rec.LastCheckedAt = &now
	var identified []market.MarketPluginInfo
	if info, _ := marketCli.Resolve(r.Context(), s.marketManager(), rec.URL); info != nil {
		rec.LastError = info.LastError
		rec.Host, rec.Owner, rec.Repo = info.Host, info.Owner, info.Repo
		if !info.LastCheckedAt.IsZero() {
			t := info.LastCheckedAt
			rec.LastCheckedAt = &t
		}
		identified = info.Plugins
		rec.PluginsJSON = pluginListJSON(identified)
		if err := s.Store.UpdatePluginSource(r.Context(), rec); err != nil {
			// 缓存写回失败不阻断登记：下次刷新会再写。
			rec.LastError = strings.TrimSpace(rec.LastError)
		}
	}
	s.audit(r, "market.source.create", "market", rec.ID, rec.URL)
	writeJSON(w, http.StatusCreated, toMarketSourceDTO(rec, identified))
}

// handleMarketRefreshSource POST /v1/admin/market/sources/{id}/refresh：
// 重新识别并更新 LastCheckedAt/LastError。识别失败也刷新记录（last_error 带可读原因），
// 返回 200 + MarketSource 形状（含 plugins）。
func (s *Server) handleMarketRefreshSource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rec, err := s.Store.GetPluginSource(r.Context(), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	now := time.Now()
	rec.LastCheckedAt = &now
	var plugins []market.MarketPluginInfo
	info, _ := marketCli.Resolve(r.Context(), s.marketManager(), rec.URL)
	if info != nil {
		rec.LastError = info.LastError
		rec.Host, rec.Owner, rec.Repo = info.Host, info.Owner, info.Repo
		plugins = info.Plugins
		rec.PluginsJSON = pluginListJSON(plugins)
		if !info.LastCheckedAt.IsZero() {
			t := info.LastCheckedAt
			rec.LastCheckedAt = &t
		}
	} else {
		rec.LastError = "仓库地址不合法"
	}
	if err := s.Store.UpdatePluginSource(r.Context(), *rec); err != nil {
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "market.source.refresh", "market", id, rec.LastError)
	writeJSON(w, http.StatusOK, toMarketSourceDTO(*rec, plugins))
}

// handleMarketInstall POST /v1/admin/market/sources/{id}/install：body {"plugin_id"}。
// 成功 200 {id, version, updated}；下载/校验/版本低于已装等失败一律 400 原文。
func (s *Server) handleMarketInstall(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req marketInstallRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	req.PluginID = strings.TrimSpace(req.PluginID)
	if req.PluginID == "" {
		writeErr(w, http.StatusBadRequest, "plugin_id 不能为空")
		return
	}
	rec, err := s.Store.GetPluginSource(r.Context(), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	res, err := marketCli.Install(r.Context(), s.marketManager(), *rec, req.PluginID)
	if err != nil {
		s.audit(r, "market.install", "plugin", req.PluginID, "失败: "+err.Error())
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	detail := res.Version
	if !res.Signed {
		detail += "（未签名·市场来源）"
	}
	s.audit(r, "market.install", "plugin", res.ID, detail)
	writeJSON(w, http.StatusOK, marketInstallResultDTO{
		ID: res.ID, Version: res.Version, Updated: res.Updated, Signed: res.Signed,
	})
}

// handleMarketInstallBatch POST /v1/admin/market/sources/{id}/install_batch：
// 一次下载归档、批量安装/更新多个插件；单条失败记在该条结果里，整体仍返回 200。
func (s *Server) handleMarketInstallBatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req marketBatchInstallRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	if len(req.PluginIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "plugin_ids 不能为空")
		return
	}
	rec, err := s.Store.GetPluginSource(r.Context(), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	results, err := marketCli.InstallMany(r.Context(), s.marketManager(), *rec, req.PluginIDs)
	if err != nil {
		s.audit(r, "market.install_batch", "market", id, "失败: "+err.Error())
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ok, unsigned := 0, 0
	for _, res := range results {
		if res.Error != "" {
			continue
		}
		ok++
		if !res.Signed {
			unsigned++
		}
	}
	detail := fmt.Sprintf("%d/%d 成功", ok, len(results))
	if unsigned > 0 {
		detail += fmt.Sprintf("，%d 个未签名（市场来源）", unsigned)
	}
	s.audit(r, "market.install_batch", "market", id, detail)
	writeJSON(w, http.StatusOK, marketBatchInstallDTO{Results: results})
}

// handleMarketDeleteSource DELETE /v1/admin/market/sources/{id}：删除源（204）。
func (s *Server) handleMarketDeleteSource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Store.DeletePluginSource(r.Context(), id); err != nil {
		mapStoreErr(w, err)
		return
	}
	s.audit(r, "market.source.delete", "market", id, "")
	w.WriteHeader(http.StatusNoContent)
}
