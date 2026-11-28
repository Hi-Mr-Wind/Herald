package api_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/hosted"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// TestChannelHealth_在线会话数 channel health 响应的 online 字段：
// hosted 渠道 = 当前在线会话数；无会话/非 hosted 渠道为 0。
// 单渠道（/v1/admin/channels/{id}/health）与全量（/v1/admin/health）都带该字段。
func TestChannelHealth_在线会话数(t *testing.T) {
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(fakeProvider{}); err != nil {
		t.Fatal(err)
	}
	hs := hosted.NewServer(slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := &api.Server{
		Store:    st,
		Plugins:  reg,
		Enqueuer: &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3},
		Hosted:   hs,
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(hs.Close)
	h := &harness{ts: ts, st: st, reg: reg}

	for _, id := range []string{"ch-live", "ch-idle"} {
		if resp, _ := h.do(t, "POST", "/v1/admin/channels", map[string]any{
			"id": id, "provider_id": "webhook-test", "name": id,
			"config": map[string]any{"endpoint": "http://example.invalid"},
		}); resp.StatusCode != http.StatusCreated {
			t.Fatalf("建渠道 %s: %d", id, resp.StatusCode)
		}
	}
	// ch-live 挂 2 个在线会话；ch-idle 无会话（非 hosted 投递路径 → 0）。
	for _, sid := range []string{"s1", "s2"} {
		hs.Registry.Join("ch-live", &hosted.Session{
			ID:        sid,
			ChannelID: "ch-live",
			Send:      func([]byte) error { return nil },
			Close:     func() {},
		})
	}

	resp, health := h.do(t, "GET", "/v1/admin/channels/ch-live/health", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ch-live 健康度: %d", resp.StatusCode)
	}
	if got := health["online"]; got != float64(2) {
		t.Errorf("ch-live online = %v，期望 2（%v）", got, health)
	}
	resp, health = h.do(t, "GET", "/v1/admin/channels/ch-idle/health", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ch-idle 健康度: %d", resp.StatusCode)
	}
	if got := health["online"]; got != float64(0) {
		t.Errorf("ch-idle online = %v，期望 0（%v）", got, health)
	}

	// 全量健康度：每渠道一行同样带 online。
	resp2, err := ts.Client().Get(ts.URL + "/v1/admin/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var all []map[string]any
	if err := json.NewDecoder(resp2.Body).Decode(&all); err != nil {
		t.Fatalf("全量健康度不是数组: %v", err)
	}
	byID := map[string]map[string]any{}
	for _, row := range all {
		id, _ := row["channel_id"].(string)
		byID[id] = row
	}
	if got := byID["ch-live"]["online"]; got != float64(2) {
		t.Errorf("全量 ch-live online = %v，期望 2", got)
	}
	if got := byID["ch-idle"]["online"]; got != float64(0) {
		t.Errorf("全量 ch-idle online = %v，期望 0", got)
	}
}
