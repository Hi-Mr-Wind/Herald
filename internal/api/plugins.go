package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/state"
	"github.com/hi-mr-wind/herald/internal/store"
)

const maxPluginZipBytes = 8 << 20 // 与插件规范的解压总量上限一致

// —— 插件管理 ——

type pluginInfoDTO struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Version      string          `json:"version"`
	Runtime      string          `json:"runtime"`
	Mode         string          `json:"mode"`
	Description  string          `json:"description,omitempty"`
	Capabilities []string        `json:"capabilities,omitempty"`
	Permissions  map[string]any  `json:"permissions,omitempty"`
	Enabled      bool            `json:"enabled"`
	ConfigSchema json.RawMessage `json:"config_schema,omitempty"`
}

func toPluginInfoDTO(i plugin.Info) pluginInfoDTO {
	return pluginInfoDTO{
		ID: i.ID, Name: i.Name, Version: i.Version,
		Runtime: i.Runtime, Mode: i.Mode, Description: i.Description,
		Capabilities: i.Capabilities, Permissions: i.Permissions,
		Enabled: i.Enabled, ConfigSchema: i.ConfigSchema,
	}
}

// handlePluginReadme 返回插件 README（markdown 原文，前端渲染）。
// 无文档 → 200 {"readme":""}；插件不存在 → 404。
func (s *Server) handlePluginReadme(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.Manager == nil {
		writeErr(w, http.StatusInternalServerError, "插件管理器未装配")
		return
	}
	text, err := s.Manager.Readme(id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "插件 "+id+" 不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "读取 README 失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "readme": text})
}

func (s *Server) handleListPlugins(w http.ResponseWriter, _ *http.Request) {
	infos := s.Manager.List()
	out := make([]pluginInfoDTO, 0, len(infos))
	for _, i := range infos {
		out = append(out, toPluginInfoDTO(i))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleInstallPlugin 安装/升级 .heraldplugin（请求体即 zip 字节）。
func (s *Server) handleInstallPlugin(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPluginZipBytes))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "读取插件包失败: "+err.Error())
		return
	}
	if len(body) == 0 {
		writeErr(w, http.StatusBadRequest, "请求体为空：请上传 .heraldplugin（zip）")
		return
	}
	p, err := s.Manager.Install(bytes.NewReader(body))
	if err != nil {
		// 版本冲突/已安装 → 409；包损坏/校验失败 → 400。
		if isVersionConflict(err) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, "安装失败: "+err.Error())
		return
	}
	s.audit(r, "plugin.install", "plugin", p.ID(), p.Version())
	writeJSON(w, http.StatusCreated, pluginInfoDTO{
		ID: p.ID(), Name: p.ID(), Version: p.Version(),
		Mode: string(p.Mode()), Enabled: true,
	})
}

func isVersionConflict(err error) bool {
	// Manager 的版本冲突错误文案含"版本"，避免引错误类型依赖做文本匹配的兜底；
	// Manager 实现返回的错误都经过 fmt.Errorf 包装，统一在此归类。
	return err != nil && (bytes.Contains([]byte(err.Error()), []byte("版本")) ||
		bytes.Contains([]byte(err.Error()), []byte("已安装")))
}

func (s *Server) handleEnablePlugin(w http.ResponseWriter, r *http.Request) {
	p, err := s.Manager.Enable(r.PathValue("id"))
	if err != nil {
		writeErr(w, statusOfPluginErr(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, pluginInfoDTO{ID: p.ID(), Version: p.Version(), Enabled: true})
}

func (s *Server) handleDisablePlugin(w http.ResponseWriter, r *http.Request) {
	if err := s.Manager.Disable(r.PathValue("id")); err != nil {
		writeErr(w, statusOfPluginErr(err), err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleUninstallPlugin 卸载插件。仍被渠道引用时拒绝（409）。
func (s *Server) handleUninstallPlugin(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	channels, err := s.Store.ListChannels(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取渠道失败")
		return
	}
	for _, c := range channels {
		if c.ProviderID == id {
			writeErr(w, http.StatusConflict, "插件仍被渠道 "+c.ID+" 引用，请先删除或迁移该渠道")
			return
		}
	}
	if err := s.Manager.Uninstall(id); err != nil {
		writeErr(w, statusOfPluginErr(err), err.Error())
		return
	}
	s.audit(r, "plugin.uninstall", "plugin", id, "")
	w.WriteHeader(http.StatusNoContent)
}

func statusOfPluginErr(err error) int {
	if errors.Is(err, store.ErrNotFound) {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}

// —— 渠道试发（test-send）——

type testChannelRequest struct {
	Target  string         `json:"target"`
	Payload map[string]any `json:"payload"`
}

// handleTestChannel 用样例消息对渠道做一次真实试发，返回脱敏报告（plugin-spec §10）。
func (s *Server) handleTestChannel(w http.ResponseWriter, r *http.Request) {
	var req testChannelRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := readJSON(w, r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
			return
		}
	}
	ch, err := s.Store.GetChannel(r.Context(), r.PathValue("id"))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	p, ok := s.Plugins.Get(ch.ProviderID)
	if !ok {
		writeErr(w, http.StatusBadRequest, "插件 "+ch.ProviderID+" 未安装或已禁用")
		return
	}
	if req.Payload == nil {
		req.Payload = map[string]any{
			"title":   "herald 测试消息",
			"content": "这是一条 test-send 试发消息，收到即代表渠道配置可用。",
		}
	}
	msg := &core.Message{
		ID:        core.NewID("test"),
		Payload:   req.Payload,
		Priority:  core.PriorityNormal,
		CreatedAt: time.Now(),
	}
	// 接收方：显式 target 优先，缺省回落到渠道配置的 default_target
	// （docs/api.md POST /v1/admin/channels/{id}/test；与入队同语义）。
	// 邮件/短信等按 target 定位收件人的渠道，靠它把"渠道 = 固定接收方"跑通。
	if target := strings.TrimSpace(req.Target); target != "" {
		msg.Targets = []core.Target{{Kind: "raw", ID: target}}
	} else if target := core.DefaultTargetFromConfig(ch.Config); target != "" {
		msg.Targets = []core.Target{{Kind: "raw", ID: target}}
	}
	report, err := plugin.TestProvider(r.Context(), p, msg, ch.Config)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "试发失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// —— 渠道健康度（policy-spec §7）——

func (s *Server) handleChannelHealth(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ch, err := s.Store.GetChannel(r.Context(), id)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	snap := state.BreakerSnapshot{State: state.BreakerClosed}
	if s.Gate != nil {
		if v, ok := s.Gate.BreakerSnapshots()[id]; ok {
			snap = v
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"channel_id":  ch.ID,
		"provider_id": ch.ProviderID,
		"enabled":     ch.Enabled,
		"breaker":     snap,
		"online":      s.hostedOnline(ch.ID),
	})
}

func (s *Server) handleAllHealth(w http.ResponseWriter, r *http.Request) {
	channels, err := s.Store.ListChannels(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取渠道失败")
		return
	}
	snaps := map[string]state.BreakerSnapshot{}
	if s.Gate != nil {
		snaps = s.Gate.BreakerSnapshots()
	}
	out := make([]map[string]any, 0, len(channels))
	for _, c := range channels {
		snap := snaps[c.ID]
		if snap.State == "" {
			snap = state.BreakerSnapshot{State: state.BreakerClosed}
		}
		out = append(out, map[string]any{
			"channel_id":  c.ID,
			"provider_id": c.ProviderID,
			"enabled":     c.Enabled,
			"breaker":     snap,
			"online":      s.hostedOnline(c.ID),
		})
	}
	writeJSON(w, http.StatusOK, out)
}
