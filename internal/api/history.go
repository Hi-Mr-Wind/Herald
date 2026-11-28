package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// —— 消息历史 / 审计日志 / 系统日志（管理台数据页）——

type messageSummaryDTO struct {
	ID             string    `json:"id"`
	RouteID        string    `json:"route_id"`
	Status         string    `json:"status"`
	Priority       string    `json:"priority"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// handleListMessages GET /v1/admin/messages?status=&route_id=&q=&limit=&offset=
// 列表走瘦身摘要查询（不载 payload/attachments 等大 TEXT；明细走 GET /v1/messages/{id}）。
//
// q 在 payload JSON 文本上做大小写不敏感子串匹配（% 与 _ 按字面量），
// 可与 status/route_id 组合；这是慢检索（LIKE 全表扫描），生产大数据量
// 建议外部检索（ES/Meili 等）。limit 上限照 pageParams=200。
func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := pageParams(r)
	list, err := s.Store.ListMessageSummaries(r.Context(), store.MessageFilter{
		RouteID: q.Get("route_id"),
		Status:  q.Get("status"),
		Q:       q.Get("q"),
		Limit:   limit,
		Offset:  offset,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取消息列表失败")
		return
	}
	out := make([]messageSummaryDTO, 0, len(list))
	for _, m := range list {
		out = append(out, messageSummaryDTO{
			ID: m.ID, RouteID: m.RouteID, Status: m.Status, Priority: string(m.Priority),
			IdempotencyKey: m.IdempotencyKey, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

type auditDTO struct {
	ID         string    `json:"id"`
	At         time.Time `json:"at"`
	Actor      string    `json:"actor"`
	Action     string    `json:"action"`
	TargetType string    `json:"target_type"`
	TargetID   string    `json:"target_id"`
	Detail     string    `json:"detail,omitempty"`
}

// pageResult 是分页响应外壳（{items, total, limit, offset}）。
// 审计与死信共用；total 为当前过滤下的总数，items 为当前页。
type pageResult[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// pageParams 解析 ?limit=&offset=：limit<=0 取 50、上限 200（防超大 limit 拖垮库），
// offset<0 取 0（与 store 分页语义一致）。
func pageParams(r *http.Request) (limit, offset int) {
	q := r.URL.Query()
	limit, _ = strconv.Atoi(q.Get("limit"))
	offset, _ = strconv.Atoi(q.Get("offset"))
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// handleListAudit GET /v1/admin/audit?limit=&offset=
// 响应 {items, total, limit, offset}（at 新→旧；offset 越界 items 为空、total 照常）。
func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	limit, offset := pageParams(r)
	list, total, err := s.Store.ListAudit(r.Context(), limit, offset)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取审计日志失败")
		return
	}
	out := make([]auditDTO, 0, len(list))
	for _, a := range list {
		out = append(out, auditDTO{
			ID: a.ID, At: a.At, Actor: a.Actor, Action: a.Action,
			TargetType: a.TargetType, TargetID: a.TargetID, Detail: a.Detail,
		})
	}
	writeJSON(w, http.StatusOK, pageResult[auditDTO]{Items: out, Total: total, Limit: limit, Offset: offset})
}

// deadLetterDTO 是死信投递的列表视图（GET /v1/admin/dead-letters）。
type deadLetterDTO struct {
	ID          string    `json:"id"`
	MessageID   string    `json:"message_id"`
	ChannelID   string    `json:"channel_id"`
	ProviderID  string    `json:"provider_id"`
	Attempts    int       `json:"attempts"`
	MaxAttempts int       `json:"max_attempts"`
	LastError   string    `json:"last_error"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// handleListDeadDeliveries GET /v1/admin/dead-letters?limit=&offset=
// 列死信投递（status=dead，updated_at 新→旧），响应 {items, total, limit, offset}。
// 列表走瘦身摘要视图（不含 config_snapshot 大 TEXT）。
// 重放仍走 POST /v1/messages/{id}/replay（死信行属于消息，整消息重放语义不变）。
func (s *Server) handleListDeadDeliveries(w http.ResponseWriter, r *http.Request) {
	limit, offset := pageParams(r)
	list, total, err := s.Store.ListDeadDeliveries(r.Context(), limit, offset)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取死信队列失败")
		return
	}
	out := make([]deadLetterDTO, 0, len(list))
	for _, ob := range list {
		out = append(out, deadLetterDTO{
			ID: ob.ID, MessageID: ob.MessageID, ChannelID: ob.ChannelID, ProviderID: ob.ProviderID,
			Attempts: ob.Attempts, MaxAttempts: ob.MaxAttempts, LastError: ob.LastError,
			CreatedAt: ob.CreatedAt, UpdatedAt: ob.UpdatedAt,
		})
	}
	writeJSON(w, http.StatusOK, pageResult[deadLetterDTO]{Items: out, Total: total, Limit: limit, Offset: offset})
}

// handleLogs GET /v1/admin/logs?limit=
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if s.LogRing == nil {
		writeJSON(w, http.StatusOK, map[string][]string{"lines": {}})
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"lines": s.LogRing.Lines(limit)})
}

// audit 记一条审计（best-effort：失败只打日志，不影响主流程）。
func (s *Server) audit(r *http.Request, action, targetType, targetID, detail string) {
	rec := store.AuditRecord{
		ID:         core.NewID("aud"),
		At:         time.Now(),
		Actor:      actorOf(r),
		Action:     action,
		TargetType: targetType,
		TargetID:   targetID,
		Detail:     detail,
	}
	if err := s.Store.AppendAudit(r.Context(), rec); err != nil && s.Log != nil {
		s.Log.Warn("写审计失败", "action", action, "err", err)
	}
}

// actorOf 从请求识别操作者：优先取鉴权上下文（authMiddleware 注入的 actor），
// 其次 X-Actor 头（未鉴权场景覆盖），最后兜底 admin。
func actorOf(r *http.Request) string {
	if a := ActorFrom(r.Context()); a != "" {
		return a
	}
	if a := r.Header.Get("X-Actor"); a != "" {
		return a
	}
	return "admin"
}
