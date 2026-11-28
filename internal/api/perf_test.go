package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// —— 性能层（v8）响应形状：指标新字段 / 列表瘦身 / ListRuns 分页外壳 ——

// seedQueue 往 memstore 里放 2 行待发（pending 到期 30s + waiting 到期 5s）+ 1 行终态。
func seedQueue(t *testing.T, st store.Store) {
	t.Helper()
	t0 := time.Now()
	mk := func(id, status string, next time.Time) store.OutboxRecord {
		return store.OutboxRecord{
			ID: id, MessageID: "msg_q", ChannelID: "ch_" + id, ProviderID: "p",
			PluginVersion: "1.0.0", ConfigSnapshot: json.RawMessage(`{}`), Target: "u:1",
			Status: status, MaxAttempts: 3, NextAttemptAt: next,
			CreatedAt: t0, UpdatedAt: t0,
		}
	}
	msg := store.MessageRecord{
		ID: "msg_q", RouteID: "route_q", Targets: []core.Target{{Kind: "user", ID: "u1"}},
		Payload: map[string]any{"title": "q"}, Priority: core.PriorityNormal,
		Status: core.MessageStatusSending, CreatedAt: t0, UpdatedAt: t0,
	}
	_, err := st.Enqueue(context.Background(), msg, []store.OutboxRecord{
		mk("qp", core.OutboxStatusPending, t0.Add(-30*time.Second)),
		mk("qw", core.OutboxStatusWaiting, t0.Add(-5*time.Second)),
		mk("qd", core.OutboxStatusDead, t0.Add(-time.Hour)),
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
}

// TestMetricsSummaryPerfFields 验证汇总响应新增性能字段（只加字段，向前兼容）：
// queue_depth / oldest_pending_seconds 来自 store.QueueDepth；
// throughput_per_min = 窗口内发送数 / 窗口分钟数。
func TestMetricsSummaryPerfFields(t *testing.T) {
	s, series, _ := newMetricsTestServer()
	seedQueue(t, s.Store)
	series.DeliveryAttempt("ch1", "p1", obs.OutcomeOK, 10*time.Millisecond)
	h := metricsMux(s)

	rr := doReq(t, h, "GET", "/v1/admin/metrics/summary?window=1h", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body)
	}

	// 形状：三个新键必须存在（raw map 断言，防止 struct 零值掩盖缺字段）。
	var raw map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	for _, key := range []string{"queue_depth", "oldest_pending_seconds", "throughput_per_min"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("响应缺少新字段 %q: %s", key, rr.Body)
		}
	}

	var got obs.Summary
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.QueueDepth != 2 { // pending + waiting（dead 不计）
		t.Errorf("queue_depth = %d, want 2", got.QueueDepth)
	}
	if got.OldestPendingSeconds < 25 || got.OldestPendingSeconds > 60 {
		t.Errorf("oldest_pending_seconds = %d, want ≈30", got.OldestPendingSeconds)
	}
	// 1h 窗口 sent=1 → 1/60 每分钟。
	if got.ThroughputPerMin <= 0 || got.ThroughputPerMin > 0.02 {
		t.Errorf("throughput_per_min = %v, want ≈%v", got.ThroughputPerMin, 1.0/60.0)
	}

	// 老字段形状不变（向前兼容）。
	if got.Window != "1h" || len(got.Buckets) != 60 || got.Totals.Sent != 1 {
		t.Errorf("既有字段被破坏: %+v", got)
	}

	// 空库：队列字段为 0 但键仍在。
	s2 := &Server{Store: memstore.New()}
	rr = doReq(t, metricsMux(s2), "GET", "/v1/admin/metrics/summary", "")
	var got2 obs.Summary
	if err := json.Unmarshal(rr.Body.Bytes(), &got2); err != nil {
		t.Fatal(err)
	}
	if got2.QueueDepth != 0 || got2.OldestPendingSeconds != 0 || got2.ThroughputPerMin != 0 {
		t.Errorf("空库新字段应全 0: %+v", got2)
	}
}

// TestHandleListMessagesSlimShape 验证消息列表响应形状不回归（瘦身发生在 store 查询层）：
// JSON 只含 id/route_id/status/priority/idempotency_key/created_at/updated_at，
// 不含 payload 等内容键。
func TestHandleListMessagesSlimShape(t *testing.T) {
	st := memstore.New()
	msg := store.MessageRecord{
		ID: "msg_slim", RouteID: "route_slim", IdempotencyKey: "k-slim",
		Targets:  []core.Target{{Kind: "user", ID: "u1"}},
		Payload:  map[string]any{"title": strings.Repeat("x", 2048)},
		Priority: core.PriorityHigh, Status: core.MessageStatusQueued,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if _, err := st.Enqueue(context.Background(), msg, nil); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	s := &Server{Store: st}
	req := httptest.NewRequest("GET", "/v1/admin/messages?limit=10", nil)
	rr := httptest.NewRecorder()
	s.handleListMessages(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body)
	}

	var rows []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &rows); err != nil {
		t.Fatalf("解析响应: %v (%s)", err, rr.Body)
	}
	if len(rows) != 1 {
		t.Fatalf("应 1 条, got %d", len(rows))
	}
	for _, key := range []string{"id", "route_id", "status", "priority", "idempotency_key", "created_at", "updated_at"} {
		if _, ok := rows[0][key]; !ok {
			t.Errorf("摘要行缺少键 %q: %v", key, rows[0])
		}
	}
	for _, key := range []string{"payload", "targets", "metadata", "attachments", "policy", "variables"} {
		if _, ok := rows[0][key]; ok {
			t.Errorf("摘要行不应含内容键 %q", key)
		}
	}
	if rows[0]["priority"] != string(core.PriorityHigh) || rows[0]["idempotency_key"] != "k-slim" {
		t.Errorf("摘要字段值错误: %v", rows[0])
	}
}

// TestHandleListRunsEnvelope 验证 ListRuns 契约变化：
// 裸数组 → {items, total, limit, offset} 分页外壳（前端数组读取需适配）。
func TestHandleListRunsEnvelope(t *testing.T) {
	st := memstore.New()
	ctx := context.Background()
	for i, id := range []string{"run_a", "run_b", "run_c"} {
		ts := time.Now().Add(-time.Duration(i) * time.Minute)
		route := "route_run"
		if id == "run_c" {
			route = "route_other"
		}
		if err := st.CreateRun(ctx, store.RunRecord{
			ID: id, RouteID: route, MessageID: "msg_r",
			Status: core.RunStatusSucceeded, CreatedAt: ts, UpdatedAt: ts,
		}); err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
	}

	s := &Server{Store: st}
	req := httptest.NewRequest("GET", "/v1/admin/routes/route_run/runs?limit=1&offset=1", nil)
	req.SetPathValue("id", "route_run")
	rr := httptest.NewRecorder()
	s.handleListRuns(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body)
	}

	var env struct {
		Items  []map[string]any `json:"items"`
		Total  int              `json:"total"`
		Limit  int              `json:"limit"`
		Offset int              `json:"offset"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是分页外壳: %v (%s)", err, rr.Body)
	}
	if env.Total != 2 || env.Limit != 1 || env.Offset != 1 {
		t.Errorf("外壳 = %+v, want total=2 limit=1 offset=1", env)
	}
	if len(env.Items) != 1 || env.Items[0]["id"] != "run_b" {
		t.Errorf("第 2 页应 run_b（created_at desc）, got %+v", env.Items)
	}
	// item 字段与 runDTO 一致（既有字段不丢）。
	for _, key := range []string{"id", "route_id", "message_id", "status", "created_at", "updated_at"} {
		if _, ok := env.Items[0][key]; !ok {
			t.Errorf("运行行缺少键 %q: %v", key, env.Items[0])
		}
	}

	// 缺省 limit=50。
	req2 := httptest.NewRequest("GET", "/v1/admin/routes/route_run/runs", nil)
	req2.SetPathValue("id", "route_run")
	rr2 := httptest.NewRecorder()
	s.handleListRuns(rr2, req2)
	var env2 struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
		Limit int              `json:"limit"`
	}
	if err := json.Unmarshal(rr2.Body.Bytes(), &env2); err != nil {
		t.Fatal(err)
	}
	if env2.Limit != 50 || env2.Total != 2 || len(env2.Items) != 2 {
		t.Errorf("缺省分页 = %+v, want limit=50 total=2", env2)
	}
}
