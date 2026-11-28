package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/state"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// newM3Harness：带 state.Gate + MemDedup + Prometheus 的测试环境（fakeProvider 同 api_test.go）。
func newM3Harness(t *testing.T) *harness {
	t.Helper()
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(fakeProvider{}); err != nil {
		t.Fatal(err)
	}
	m := obs.NewProm(prometheus.NewRegistry())
	gate := state.NewGate(state.Options{}, m)
	dedup := state.NewMemDedup()
	srv := &api.Server{
		Store:          st,
		Plugins:        reg,
		Enqueuer:       &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3, Dedup: dedup, Metrics: m, Gate: gate},
		Gate:           gate,
		MetricsHandler: m.Handler(),
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &harness{ts: ts, st: st, reg: reg}
}

func TestM3_策略对象入参与校验(t *testing.T) {
	h := newM3Harness(t)
	post := func(path string, body any) (int, map[string]any) {
		buf, _ := json.Marshal(body)
		r, err := h.ts.Client().Post(h.ts.URL+path, "application/json", bytes.NewReader(buf))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out
	}
	post("/v1/admin/channels", map[string]any{
		"id": "ch-a", "provider_id": "webhook-test", "name": "A",
		"config": map[string]any{"endpoint": "http://example.invalid"},
	})
	post("/v1/admin/channels", map[string]any{
		"id": "ch-b", "provider_id": "webhook-test", "name": "B",
		"config": map[string]any{"endpoint": "http://example.invalid"},
	})

	// failover 策略对象 → 201
	code, out := post("/v1/admin/routes", map[string]any{
		"id": "r-failover", "name": "备选链",
		"strategy":    map[string]any{"type": "failover", "order": []string{"ch-a", "ch-b"}, "dedup_window": "5m"},
		"channel_ids": []string{"ch-a", "ch-b"},
	})
	if code != http.StatusCreated {
		t.Fatalf("failover 策略应 201: %d %v", code, out)
	}
	// 旧字符串形式兼容 → 201
	if code, _ := post("/v1/admin/routes", map[string]any{
		"id": "r-old", "name": "旧格式", "strategy": "fanout", "channel_ids": []string{"ch-a"},
	}); code != http.StatusCreated {
		t.Fatalf("字符串策略应 201: %d", code)
	}
	// 策略引用未绑定渠道 → 400
	if code, out := post("/v1/admin/routes", map[string]any{
		"id": "r-bad", "name": "坏", "channel_ids": []string{"ch-a"},
		"strategy": map[string]any{"type": "failover", "order": []string{"ch-不存在"}},
	}); code != http.StatusBadRequest {
		t.Fatalf("未绑定渠道引用应 400: %d %v", code, out)
	}
	// 未知策略类型 → 400
	if code, _ := post("/v1/admin/routes", map[string]any{
		"id": "r-bad2", "name": "坏2", "channel_ids": []string{"ch-a"},
		"strategy": map[string]any{"type": "magic"},
	}); code != http.StatusBadRequest {
		t.Fatalf("未知类型应 400")
	}
}

func TestM3_健康度与指标端点(t *testing.T) {
	h := newM3Harness(t)
	post := func(path string, body any) int {
		buf, _ := json.Marshal(body)
		r, err := h.ts.Client().Post(h.ts.URL+path, "application/json", bytes.NewReader(buf))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		return r.StatusCode
	}
	if code := post("/v1/admin/channels", map[string]any{
		"id": "ch-h", "provider_id": "webhook-test", "name": "H",
		"config": map[string]any{"endpoint": "http://example.invalid"},
	}); code != http.StatusCreated {
		t.Fatalf("建渠道: %d", code)
	}
	// 打一发 notify 让指标有观测值（Prometheus 无观测的序列不输出）。
	post("/v1/admin/routes", map[string]any{
		"id": "r-h", "name": "H", "channel_ids": []string{"ch-h"},
	})
	post("/v1/notify", map[string]any{"route_id": "r-h", "payload": map[string]any{"title": "m"}})

	// 单渠道健康度
	resp, err := h.ts.Client().Get(h.ts.URL + "/v1/admin/channels/ch-h/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var health map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&health)
	if resp.StatusCode != http.StatusOK || health["channel_id"] != "ch-h" {
		t.Fatalf("健康度: %d %v", resp.StatusCode, health)
	}
	brk, _ := health["breaker"].(map[string]any)
	if brk["state"] != string(state.BreakerClosed) {
		t.Fatalf("新渠道熔断应 closed: %v", brk)
	}

	// 全量健康度
	if resp2, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/health"); resp2.StatusCode != http.StatusOK {
		t.Fatalf("全量健康度: %d", resp2.StatusCode)
	}
	// Prometheus 指标端点
	resp3, err := h.ts.Client().Get(h.ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp3.Body)
	if resp3.StatusCode != http.StatusOK || !bytes.Contains(buf.Bytes(), []byte("herald_notify_received_total")) {
		t.Fatalf("/metrics 应输出 herald_notify_received_total: %d %s", resp3.StatusCode, buf.String()[:min(200, buf.Len())])
	}
}

func TestM3_去重窗口抑制(t *testing.T) {
	h := newM3Harness(t)
	post := func(path string, body any) (int, map[string]any) {
		buf, _ := json.Marshal(body)
		r, err := h.ts.Client().Post(h.ts.URL+path, "application/json", bytes.NewReader(buf))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&out)
		return r.StatusCode, out
	}
	post("/v1/admin/channels", map[string]any{
		"id": "ch-d", "provider_id": "webhook-test", "name": "D",
		"config": map[string]any{"endpoint": "http://example.invalid"},
	})
	post("/v1/admin/routes", map[string]any{
		"id": "r-dedup", "name": "去重", "channel_ids": []string{"ch-d"},
		"strategy": map[string]any{"type": "fanout", "dedup_window": "1m"},
	})

	_, out1 := post("/v1/notify", map[string]any{"route_id": "r-dedup", "payload": map[string]any{"alert_id": "a-1"}})
	code2, out2 := post("/v1/notify", map[string]any{"route_id": "r-dedup", "payload": map[string]any{"alert_id": "a-1"}})
	if code2 != http.StatusOK || out2["deduped"] != true {
		t.Fatalf("第二条应被去重: %d %v", code2, out2)
	}
	if out1["message_id"] != out2["message_id"] {
		t.Fatalf("去重应返回首条 message_id: %v vs %v", out1["message_id"], out2["message_id"])
	}
	// 消息应只有一次投递展开（去重不新增）
	msgID, _ := out1["message_id"].(string)
	d, err := h.st.GetMessage(t.Context(), msgID)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Deliveries) != 1 {
		t.Fatalf("去重不应新增投递: %d", len(d.Deliveries))
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
