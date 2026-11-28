package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/state"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// newHarnessWith 与 api_test.newHarness 同构，但允许注入 Enqueuer（如带去重存储）。
func newHarnessWith(t *testing.T, st *memstore.MemStore, reg *plugin.Registry, enq *engine.Enqueuer, apiKey string) *harness {
	t.Helper()
	srv := &api.Server{Store: st, Plugins: reg, Enqueuer: enq, APIKey: apiKey}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &harness{ts: ts, st: st, reg: reg}
}

// batchResults 解析批量响应 {"results":[…]} 为定长切片（按 index 对齐）。
func batchResults(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	raw, ok := out["results"].([]any)
	if !ok {
		t.Fatalf("响应缺少 results 数组: %v", out)
	}
	res := make([]map[string]any, len(raw))
	for i, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			t.Fatalf("results[%d] 不是对象: %v", i, r)
		}
		res[i] = m
	}
	return res
}

// TestBatch_部分成功矩阵 逐条独立：单条坏字段/坏路由该条 error，其余照常入队。
// HTTP 恒 200（207 语义用每条结果表达）。
func TestBatch_部分成功矩阵(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t)

	resp, out := h.do(t, "POST", "/v1/notify/batch", map[string]any{
		"messages": []any{
			// 0：合法 → created
			map[string]any{"route_id": "r-main", "payload": map[string]any{"title": "ok-0"}},
			// 1：缺 route_id → 该条 error
			map[string]any{"payload": map[string]any{"title": "bad-1"}},
			// 2：坏 format → 该条 error
			map[string]any{"route_id": "r-main", "format": "yaml", "payload": map[string]any{}},
			// 3：路由不存在 → 该条 error（Enqueue 校验）
			map[string]any{"route_id": "r-ghost", "payload": map[string]any{}},
			// 4/5/6：坏 priority / ttl / 附件 → 逐字段校验 error
			map[string]any{"route_id": "r-main", "priority": "asap", "payload": map[string]any{}},
			map[string]any{"route_id": "r-main", "ttl": "3 days", "payload": map[string]any{}},
			map[string]any{"route_id": "r-main", "payload": map[string]any{},
				"attachments": []any{map[string]any{"type": "image"}}},
			// 7：合法 → created
			map[string]any{"route_id": "r-main", "payload": map[string]any{"title": "ok-7"}},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("批量应恒 200: %d %v", resp.StatusCode, out)
	}
	results := batchResults(t, out)
	if len(results) != 8 {
		t.Fatalf("应返回 8 条结果, got %d", len(results))
	}
	// index 连续且与请求对齐。
	for i, r := range results {
		if int(r["index"].(float64)) != i {
			t.Fatalf("results[%d].index = %v", i, r["index"])
		}
	}

	// 成功条：0 与 7。
	for _, i := range []int{0, 7} {
		r := results[i]
		if r["error"] != nil {
			t.Fatalf("results[%d] 不应有 error: %v", i, r)
		}
		if r["created"] != true || r["message_id"] == "" {
			t.Fatalf("results[%d] 应 created 且有 message_id: %v", i, r)
		}
	}
	// 失败条：1~6 —— error 非空、created=false、message_id 空；不影响其他条。
	for _, i := range []int{1, 2, 3, 4, 5, 6} {
		r := results[i]
		errStr, _ := r["error"].(string)
		if errStr == "" {
			t.Fatalf("results[%d] 应带 error: %v", i, r)
		}
		if r["created"] != false || r["message_id"] != "" {
			t.Fatalf("results[%d] 失败条应 created=false 且无 message_id: %v", i, r)
		}
	}
	// 单条 error 内容可读。
	if got := results[1]["error"].(string); !strings.Contains(got, "route_id") {
		t.Fatalf("results[1] error 应指出 route_id 必填: %q", got)
	}
	if got := results[3]["error"].(string); !strings.Contains(got, "r-ghost") {
		t.Fatalf("results[3] error 应指出路由不存在: %q", got)
	}
}

// TestBatch_幂等与去重 幂等键逐条生效（同键第二条返回原消息 created=false）；
// 去重窗口命中返回首条消息 ID 且 deduped=true。
func TestBatch_幂等与去重(t *testing.T) {
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(fakeProvider{}); err != nil {
		t.Fatal(err)
	}
	h := newHarnessWith(t, st, reg, &engine.Enqueuer{
		Store: st, Plugins: reg, MaxAttempts: 3, Dedup: state.NewMemDedup(),
	}, "")
	h.bootstrap(t)

	// 去重窗口路由（同键 5 分钟内只放行首条）。
	if resp, out := h.do(t, "POST", "/v1/admin/routes", map[string]any{
		"id": "r-dedup", "name": "去重路由", "channel_ids": []string{"ch-main"},
		"strategy": map[string]any{"type": "fanout", "dedup_window": "5m"},
	}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("建去重路由: %d %v", resp.StatusCode, out)
	}

	resp, out := h.do(t, "POST", "/v1/notify/batch", map[string]any{
		"messages": []any{
			map[string]any{"route_id": "r-main", "idempotency_key": "k-1", "payload": map[string]any{"n": 1}},
			map[string]any{"route_id": "r-main", "idempotency_key": "k-1", "payload": map[string]any{"n": 2}},
			map[string]any{"route_id": "r-dedup", "payload": map[string]any{"alert": "same"}},
			map[string]any{"route_id": "r-dedup", "payload": map[string]any{"alert": "same"}},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("批量: %d %v", resp.StatusCode, out)
	}
	results := batchResults(t, out)
	if len(results) != 4 {
		t.Fatalf("应 4 条结果, got %d", len(results))
	}
	// 幂等：0 创建、1 返回同一消息。
	if results[0]["created"] != true || results[1]["created"] != false {
		t.Fatalf("幂等键应让第二条 created=false: %v / %v", results[0], results[1])
	}
	if results[0]["message_id"] != results[1]["message_id"] {
		t.Fatalf("幂等应返回同一 message_id: %v vs %v", results[0]["message_id"], results[1]["message_id"])
	}
	if results[1]["deduped"] != false {
		t.Fatalf("幂等命中不应标 deduped: %v", results[1])
	}
	// 去重：2 创建、3 被抑制（deduped=true，message_id=首条）。
	if results[2]["created"] != true {
		t.Fatalf("去重首条应 created: %v", results[2])
	}
	if results[3]["deduped"] != true || results[3]["created"] != false {
		t.Fatalf("去重命中应 deduped=true/created=false: %v", results[3])
	}
	if results[3]["message_id"] != results[2]["message_id"] || results[3]["message_id"] == "" {
		t.Fatalf("去重命中 message_id 应为首条: %v vs %v", results[3]["message_id"], results[2]["message_id"])
	}
}

// TestBatch_请求级校验 空 messages / 超 100 条 / 非法 JSON → 400；
// dry_run 逐条拒绝（其余照常）。
func TestBatch_请求级校验(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t)

	// 空 messages → 400。
	resp, out := h.do(t, "POST", "/v1/notify/batch", map[string]any{"messages": []any{}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("空 messages 应 400: %d %v", resp.StatusCode, out)
	}
	// 缺 messages → 400。
	if resp, _ := h.do(t, "POST", "/v1/notify/batch", map[string]any{}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺 messages 应 400: %d", resp.StatusCode)
	}

	// 101 条 → 400。
	msgs := make([]any, 0, 101)
	for i := 0; i < 101; i++ {
		msgs = append(msgs, map[string]any{"route_id": "r-main", "payload": map[string]any{"n": i}})
	}
	resp, out = h.do(t, "POST", "/v1/notify/batch", map[string]any{"messages": msgs})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("101 条应 400: %d %v", resp.StatusCode, out)
	}
	if got, _ := out["error"].(string); !strings.Contains(got, "100") {
		t.Fatalf("错误应说明上限 100: %q", got)
	}

	// 100 条 → 200 全部受理（上限内）。
	msgs = msgs[:100]
	if resp, out := h.do(t, "POST", "/v1/notify/batch", map[string]any{"messages": msgs}); resp.StatusCode != http.StatusOK {
		t.Fatalf("100 条应 200: %d %v", resp.StatusCode, out)
	} else if res := batchResults(t, out); len(res) != 100 {
		t.Fatalf("应 100 条结果, got %d", len(res))
	}

	// dry_run 逐条拒绝，其余照常。
	resp, out = h.do(t, "POST", "/v1/notify/batch", map[string]any{
		"messages": []any{
			map[string]any{"route_id": "r-main", "dry_run": true, "payload": map[string]any{}},
			map[string]any{"route_id": "r-main", "payload": map[string]any{"title": "real"}},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dry_run 混批应 200: %d %v", resp.StatusCode, out)
	}
	res := batchResults(t, out)
	if res[0]["error"] == nil || res[0]["created"] != false {
		t.Fatalf("dry_run 条应 error: %v", res[0])
	}
	if res[1]["created"] != true {
		t.Fatalf("真实条应照常入队: %v", res[1])
	}
}
