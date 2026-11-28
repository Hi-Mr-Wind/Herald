package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/flow"
	"github.com/hi-mr-wind/herald/internal/store"
)

// —— 工作流运行查询 ——

type runDTO struct {
	ID        string          `json:"id"`
	RouteID   string          `json:"route_id"`
	MessageID string          `json:"message_id"`
	Status    string          `json:"status"`
	Error     string          `json:"error,omitempty"`
	WakeAt    *time.Time      `json:"wake_at,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type nodeRunDTO struct {
	NodeID     string          `json:"node_id"`
	Status     string          `json:"status"`
	Iteration  int             `json:"iteration"`
	Output     json.RawMessage `json:"output,omitempty"`
	Error      string          `json:"error,omitempty"`
	StartedAt  *time.Time      `json:"started_at,omitempty"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
}

func toRunDTO(r store.RunRecord) runDTO {
	return runDTO{
		ID: r.ID, RouteID: r.RouteID, MessageID: r.MessageID,
		Status: r.Status, Error: r.Error, WakeAt: r.WakeAt,
		Input: r.Input, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// handleListRuns GET /v1/admin/routes/{id}/runs?limit=&offset=
// 响应 {items, total, limit, offset}（created_at 新→旧；total 为该路由下运行总数）。
// 契约变化：原裸数组（固定 limit=50）升级为分页外壳，与 audit/dead-letters 一致；
// 前端数组读取需适配（兼容包装可后补），并支持 ?limit=&offset=（缺省 limit=50）。
func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	limit, offset := pageParams(r)
	runs, total, err := s.Store.ListRunsPage(r.Context(), r.PathValue("id"), limit, offset)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取运行列表失败")
		return
	}
	out := make([]runDTO, 0, len(runs))
	for _, run := range runs {
		out = append(out, toRunDTO(run))
	}
	writeJSON(w, http.StatusOK, pageResult[runDTO]{Items: out, Total: total, Limit: limit, Offset: offset})
}

// handleGetRun GET /v1/admin/runs/{id}
func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	run, nodes, err := s.Store.GetRunDetail(r.Context(), r.PathValue("id"))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	nodeDTOs := make([]nodeRunDTO, 0, len(nodes))
	for _, n := range nodes {
		nodeDTOs = append(nodeDTOs, nodeRunDTO{
			NodeID: n.NodeID, Status: n.Status, Iteration: n.Iteration,
			Output: n.Output, Error: n.Error, StartedAt: n.StartedAt, FinishedAt: n.FinishedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"run":   toRunDTO(*run),
		"nodes": nodeDTOs,
	})
}

type dryRunRequest struct {
	Payload   map[string]any    `json:"payload"`
	Variables map[string]string `json:"variables"`
	Targets   []targetDTO       `json:"targets"`
	Priority  string            `json:"priority"`
	// NodeOverrides 按节点注入模拟结果（nodeID → {mode:"fail"|"success", error?, output?}）：
	// 用于在干跑里推演失败分支（把 send 模拟成失败验证 error 边/兜底链）。
	NodeOverrides map[string]flow.NodeOverride `json:"node_overrides"`
}

// handleDryRun POST /v1/admin/routes/{id}/dry-run —— 干跑预览（不落库、不真实投递）。
// 请求体可选 node_overrides 注入节点模拟结果（见 flow.NodeOverride）。
func (s *Server) handleDryRun(w http.ResponseWriter, r *http.Request) {
	var req dryRunRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := readJSON(w, r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
			return
		}
	}
	rt, err := s.Store.GetRoute(r.Context(), r.PathValue("id"))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	if len(rt.Workflow) == 0 {
		writeErr(w, http.StatusBadRequest, "该路由没有工作流定义，无法干跑")
		return
	}
	var spec core.PipelineSpec
	if err := json.Unmarshal(rt.Workflow, &spec); err != nil {
		writeErr(w, http.StatusBadRequest, "工作流定义损坏: "+err.Error())
		return
	}
	targets := make([]core.Target, 0, len(req.Targets))
	for _, t := range req.Targets {
		targets = append(targets, core.Target{Kind: t.Kind, ID: t.ID})
	}
	preview, err := flow.DryRunWith(r.Context(), s.Store, s.Plugins, spec, flow.DryRunOptions{
		Input: flow.Input{
			Payload:   req.Payload,
			Variables: req.Variables,
			Targets:   targets,
			Priority:  req.Priority,
		},
		Overrides: req.NodeOverrides,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "干跑失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, preview)
}
