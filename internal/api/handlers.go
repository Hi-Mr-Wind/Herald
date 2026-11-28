package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/digest"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/store"
)

// —— POST /v1/notify / POST /v1/notify/batch ——

type targetDTO struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type notifyRequest struct {
	AppID          string            `json:"app_id"`
	RouteID        string            `json:"route_id"`
	IdempotencyKey string            `json:"idempotency_key"`
	Format         string            `json:"format"`
	Targets        []targetDTO       `json:"targets"`
	Payload        map[string]any    `json:"payload"`
	Variables      map[string]string `json:"variables"`
	Metadata       map[string]string `json:"metadata"`
	Attachments    []core.Attachment `json:"attachments"`
	CallbackURL    string            `json:"callback_url"`
	CallbackEvents []string          `json:"callback_events"`
	Params         map[string]any    `json:"params"`
	Priority       string            `json:"priority"`
	TTL            string            `json:"ttl"`
	ScheduleAt     *time.Time        `json:"schedule_at"`
	// Digest 是可选的聚合摘要配置（向前兼容）：窗口内同 key 消息合并为一条摘要
	// 发送（trailing digest，docs/specs/policy-spec.md「聚合摘要」节）。
	Digest *digest.Request `json:"digest,omitempty"`
	DryRun bool            `json:"dry_run"`
}

type notifyResponse struct {
	MessageID string `json:"message_id"`
	Status    string `json:"status,omitempty"`
	Created   bool   `json:"created"`
	// Deduped=true 表示被去重窗口抑制，message_id 为首条消息。
	Deduped bool `json:"deduped,omitempty"`
}

// prepareNotify 校验单条 notify 字段并组装 EnqueueRequest
// （POST /v1/notify 与 POST /v1/notify/batch 共用同一套校验，字段语义一致）。
// idemKeyHeader 是请求头 Idempotency-Key（body 字段优先，Stripe 惯例）。
// 返回 error 为用户可见的校验错误信息。
func prepareNotify(req *notifyRequest, idemKeyHeader string) (*engine.EnqueueRequest, error) {
	if req.RouteID == "" {
		return nil, errors.New("route_id 必填")
	}
	// Idempotency-Key 头与 body 字段等价（Stripe 惯例），body 优先。
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = idemKeyHeader
	}
	switch req.Format {
	case "", "text", "markdown", "card", "custom":
	default:
		return nil, errors.New("format 只能是 text/markdown/card/custom")
	}
	for i, a := range req.Attachments {
		if a.URL == "" || a.Type == "" {
			return nil, fmt.Errorf("attachments[%d] 必须含 type 与 url", i)
		}
	}
	if req.CallbackURL != "" {
		if err := engine.ValidateCallbackURL(req.CallbackURL); err != nil {
			return nil, err
		}
		for _, ev := range req.CallbackEvents {
			if !engine.ValidCallbackEvents[ev] {
				return nil, errors.New("callback_events 含非法事件 " + ev + "（合法：delivery.succeeded / delivery.dead / all）")
			}
		}
	}
	priority := core.Priority(req.Priority)
	switch priority {
	case "", core.PriorityLow, core.PriorityNormal, core.PriorityHigh, core.PriorityUrgent:
	default:
		return nil, errors.New("priority 只能是 low/normal/high/urgent")
	}
	var ttl time.Duration
	if req.TTL != "" {
		d, err := time.ParseDuration(req.TTL)
		if err != nil {
			return nil, errors.New("ttl 不是合法的 duration（如 1h、30m）")
		}
		ttl = d
	}
	targets := make([]core.Target, 0, len(req.Targets))
	for _, t := range req.Targets {
		targets = append(targets, core.Target{Kind: t.Kind, ID: t.ID})
	}
	return &engine.EnqueueRequest{
		AppID: req.AppID, RouteID: req.RouteID, IdempotencyKey: req.IdempotencyKey,
		Format: req.Format, Targets: targets, Payload: req.Payload,
		Variables: req.Variables, Metadata: req.Metadata, Attachments: req.Attachments,
		CallbackURL: req.CallbackURL, CallbackEvents: req.CallbackEvents,
		Params: req.Params, Priority: priority, TTL: ttl, ScheduleAt: req.ScheduleAt,
		Digest: req.Digest,
	}, nil
}

func (s *Server) handleNotify(w http.ResponseWriter, r *http.Request) {
	var req notifyRequest
	if err := readJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	ereq, err := prepareNotify(&req, r.Header.Get("Idempotency-Key"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	// dry_run：同路径校验与展开，零写入（workfow-dsl §9 的 notify 侧对称能力）。
	if req.DryRun {
		preview, derr := s.Enqueuer.DryRun(r.Context(), *ereq)
		if derr != nil {
			writeErr(w, http.StatusBadRequest, derr.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"dry_run": true, "preview": preview})
		return
	}

	res, err := s.Enqueuer.Enqueue(r.Context(), *ereq)
	if err != nil {
		// 入队校验失败是请求问题（路由不存在/禁用/缺渠道/缺插件）。
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// notify 请求 span 上记 message_id（异步投递经消息 metadata 回指入口）。
	obs.SetAttrs(r.Context(), obs.String("message_id", res.MessageID))
	if !res.Created {
		writeJSON(w, http.StatusOK, notifyResponse{MessageID: res.MessageID, Created: false, Deduped: res.Deduped})
		return
	}
	s.audit(r, "notify.send", "message", res.MessageID, req.RouteID)
	// 正常消息 queued；digest 挂起消息 waiting（聚合摘要，policy-spec「聚合摘要」节）。
	status := res.Status
	if status == "" {
		status = core.MessageStatusQueued
	}
	writeJSON(w, http.StatusAccepted, notifyResponse{MessageID: res.MessageID, Status: status, Created: true})
}

// —— POST /v1/notify/batch ——

// batchRequest 是批量发送的请求外壳：messages[] 每条与 POST /v1/notify 的
// body 同形（单条 notify 字段），≤100 条/次。
type batchRequest struct {
	Messages []notifyRequest `json:"messages"`
}

// batchItemResult 是批量结果的逐条表达。HTTP 状态恒为 200：
// 207 Multi-Status 语义用「200 + results 逐条 created/deduped/error」表达。
type batchItemResult struct {
	Index int `json:"index"`
	// MessageID：成功/幂等命中/去重命中时为对应消息 ID（去重命中=首条消息）；失败为空。
	MessageID string `json:"message_id"`
	Created   bool   `json:"created"`
	Deduped   bool   `json:"deduped"`
	// Error 为该条失败原因；成功为 null。
	Error *string `json:"error"`
}

// maxBatchItems 单次批量条数上限。
const maxBatchItems = 100

// maxBatchBodyBytes 批量请求体上限（4 MB：100 条 × ~40KB，单条 notify 仍为 1MB）。
const maxBatchBodyBytes = 4 << 20

// handleNotifyBatch POST /v1/notify/batch
//
// 逐条独立走既有 Enqueue（幂等/去重/策略各自生效）；单条失败不影响其他条。
// 响应恒 200 {"results":[{index, message_id, created, deduped, error}, …]}——
// 207 语义用 200 + 每条结果表达（见 docs/api.md）。
//
// 请求级校验（不合法 → 400）：messages 缺失/为空、>100 条、body 超 4MB。
// 单条坏字段只影响该条（error 字段），其余照常。
// 注意：Idempotency-Key 头不适用于批量（无法映射到多条），逐条用 body
// idempotency_key；dry_run 也不支持（预演请逐条用 POST /v1/notify）。
func (s *Server) handleNotifyBatch(w http.ResponseWriter, r *http.Request) {
	var req batchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBatchBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	if len(req.Messages) == 0 {
		writeErr(w, http.StatusBadRequest, "messages 不能为空")
		return
	}
	if len(req.Messages) > maxBatchItems {
		writeErr(w, http.StatusBadRequest,
			fmt.Sprintf("messages 最多 %d 条/次（收到 %d 条）", maxBatchItems, len(req.Messages)))
		return
	}

	results := make([]batchItemResult, 0, len(req.Messages))
	ids := make([]string, 0, len(req.Messages))
	for i := range req.Messages {
		item := &req.Messages[i]
		out := batchItemResult{Index: i}
		if item.DryRun {
			msg := "批量发送不支持 dry_run（预演请用 POST /v1/notify）"
			out.Error = &msg
			results = append(results, out)
			continue
		}
		ereq, err := prepareNotify(item, "") // 批量只认 body idempotency_key
		if err != nil {
			msg := err.Error()
			out.Error = &msg
			results = append(results, out)
			continue
		}
		res, err := s.Enqueuer.Enqueue(r.Context(), *ereq)
		if err != nil {
			msg := err.Error()
			out.Error = &msg
			results = append(results, out)
			continue
		}
		out.MessageID = res.MessageID
		out.Created = res.Created
		out.Deduped = res.Deduped
		if res.MessageID != "" {
			ids = append(ids, res.MessageID)
		}
		if res.Created {
			s.audit(r, "notify.send", "message", res.MessageID, item.RouteID)
		}
		results = append(results, out)
	}
	// notify 请求 span 上记 message_id（批量为逐条消息 ID 逗号拼接）。
	if len(ids) > 0 {
		obs.SetAttrs(r.Context(), obs.String("message_id", strings.Join(ids, ",")))
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// —— GET /v1/messages/{id} ——

type attemptDTO struct {
	Attempt    int       `json:"attempt"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	OK         bool      `json:"ok"`
	Retryable  bool      `json:"retryable"`
	Error      string    `json:"error,omitempty"`
	ExternalID string    `json:"external_id,omitempty"`
}

type deliveryDTO struct {
	ID            string       `json:"id"`
	ChannelID     string       `json:"channel_id"`
	ProviderID    string       `json:"provider_id"`
	PluginVersion string       `json:"plugin_version"`
	Target        string       `json:"target,omitempty"`
	Status        string       `json:"status"`
	Attempts      int          `json:"attempts"`
	MaxAttempts   int          `json:"max_attempts"`
	NextAttemptAt time.Time    `json:"next_attempt_at"`
	LastError     string       `json:"last_error,omitempty"`
	ExternalID    string       `json:"external_id,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
	UpdatedAt     time.Time    `json:"updated_at"`
	AttemptLogs   []attemptDTO `json:"attempt_logs"`
}

type messageDTO struct {
	ID             string            `json:"id"`
	AppID          string            `json:"app_id,omitempty"`
	RouteID        string            `json:"route_id"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	Format         string            `json:"format,omitempty"`
	Targets        []targetDTO       `json:"targets,omitempty"`
	Payload        map[string]any    `json:"payload"`
	Variables      map[string]string `json:"variables,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	Attachments    []core.Attachment `json:"attachments,omitempty"`
	Priority       string            `json:"priority"`
	Status         string            `json:"status"`
	ScheduleAt     *time.Time        `json:"schedule_at,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
	Deliveries     []deliveryDTO     `json:"deliveries"`
}

func (s *Server) handleGetMessage(w http.ResponseWriter, r *http.Request) {
	detail, err := s.Store.GetMessage(r.Context(), r.PathValue("id"))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toMessageDTO(detail))
}

// —— POST /v1/messages/{id}/replay ——

func (s *Server) handleReplay(w http.ResponseWriter, r *http.Request) {
	n, err := s.Store.ReplayDead(r.Context(), r.PathValue("id"), time.Now())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "消息不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "重放失败: "+err.Error())
		return
	}
	s.audit(r, "message.replay", "message", r.PathValue("id"), strconv.Itoa(n))
	writeJSON(w, http.StatusOK, map[string]int{"replayed": n})
}

func toMessageDTO(d *store.MessageDetail) messageDTO {
	dto := messageDTO{
		ID:             d.Message.ID,
		AppID:          d.Message.AppID,
		RouteID:        d.Message.RouteID,
		IdempotencyKey: d.Message.IdempotencyKey,
		Format:         d.Message.Format,
		Payload:        d.Message.Payload,
		Variables:      d.Message.Variables,
		Metadata:       d.Message.Metadata,
		Attachments:    d.Message.Attachments,
		Priority:       string(d.Message.Priority),
		Status:         d.Message.Status,
		ScheduleAt:     d.Message.ScheduleAt,
		CreatedAt:      d.Message.CreatedAt,
		UpdatedAt:      d.Message.UpdatedAt,
		Deliveries:     make([]deliveryDTO, 0, len(d.Deliveries)),
	}
	for _, t := range d.Message.Targets {
		dto.Targets = append(dto.Targets, targetDTO{Kind: t.Kind, ID: t.ID})
	}
	for _, o := range d.Deliveries {
		del := deliveryDTO{
			ID:            o.ID,
			ChannelID:     o.ChannelID,
			ProviderID:    o.ProviderID,
			PluginVersion: o.PluginVersion,
			Target:        o.Target,
			Status:        o.Status,
			Attempts:      o.Attempts,
			MaxAttempts:   o.MaxAttempts,
			NextAttemptAt: o.NextAttemptAt,
			LastError:     o.LastError,
			ExternalID:    o.ExternalID,
			CreatedAt:     o.CreatedAt,
			UpdatedAt:     o.UpdatedAt,
			AttemptLogs:   make([]attemptDTO, 0),
		}
		for _, a := range d.Attempts[o.ID] {
			del.AttemptLogs = append(del.AttemptLogs, attemptDTO{
				Attempt:    a.Attempt,
				StartedAt:  a.StartedAt,
				FinishedAt: a.FinishedAt,
				OK:         a.OK,
				Retryable:  a.Retryable,
				Error:      a.Error,
				ExternalID: a.ExternalID,
			})
		}
		dto.Deliveries = append(dto.Deliveries, del)
	}
	return dto
}
