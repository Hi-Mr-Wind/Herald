package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// webhookPluginDir 定位仓库内官方 webhook 插件（M1 验收：端到端真实插件投递）。
func webhookPluginDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("定位测试文件失败")
	}
	// internal/api/e2e_test.go → 仓库根/plugins/webhook
	return filepath.Join(filepath.Dir(file), "..", "..", "plugins", "webhook")
}

// TestE2E_官方webhook插件全链路 —— M1 验收用例：
// HTTP API 收通知 → outbox → worker → 声明式 webhook 插件 → 真实 HTTP 打到接收端。
func TestE2E_官方webhook插件全链路(t *testing.T) {
	// 1) 接收端（模拟用户的 webhook 服务）
	got := make(chan map[string]any, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		got <- m
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"request_id":"req-e2e-1"}`))
	}))
	defer receiver.Close()

	// 2) 加载官方 webhook 插件
	p, err := plugin.LoadPlugin(webhookPluginDir(t))
	if err != nil {
		t.Fatalf("加载 webhook 插件失败: %v", err)
	}
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(p); err != nil {
		t.Fatal(err)
	}
	if p.ID() != "webhook" {
		t.Fatalf("插件 ID 应为 webhook，得到 %q", p.ID())
	}

	// 3) 组装 API + worker
	srv := &api.Server{
		Store:    st,
		Plugins:  reg,
		Enqueuer: &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3},
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 4) 渠道 + 路由（走管理面 API）
	post := func(path string, body any) map[string]any {
		buf, _ := json.Marshal(body)
		resp, err := ts.Client().Post(ts.URL+path, "application/json", bytes.NewReader(buf))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode >= 300 {
			t.Fatalf("POST %s → %d %v", path, resp.StatusCode, out)
		}
		return out
	}
	post("/v1/admin/channels", map[string]any{
		"id": "ch-webhook", "provider_id": "webhook", "name": "webhook 渠道",
		"config": map[string]any{"endpoint": receiver.URL, "method": "POST"},
	})
	post("/v1/admin/routes", map[string]any{
		"id": "r-e2e", "name": "e2e 路由", "channel_ids": []string{"ch-webhook"},
	})

	// 5) 发通知
	out := post("/v1/notify", map[string]any{
		"route_id": "r-e2e",
		"targets":  []map[string]any{{"kind": "user", "id": "u-42"}},
		"payload":  map[string]any{"title": "磁盘告警", "severity": "P1"},
	})
	msgID, _ := out["message_id"].(string)
	if msgID == "" {
		t.Fatalf("notify 未返回 message_id: %v", out)
	}

	// 6) worker 投递
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &engine.Worker{
		Store: st, Plugins: reg,
		Policy:  engine.RetryPolicy{MaxAttempts: 3, BaseBackoff: time.Millisecond, MaxBackoff: 10 * time.Millisecond},
		Workers: 2, Poll: 5 * time.Millisecond, Lease: 2 * time.Second, Timeout: 3 * time.Second,
	}
	go func() { _ = w.Run(ctx) }()

	// 7) 接收端收到正确的 JSON 信封
	select {
	case m := <-got:
		if m["target"] != "u-42" {
			t.Fatalf("target 应为 u-42: %v", m)
		}
		payload, _ := m["payload"].(map[string]any)
		if payload["title"] != "磁盘告警" {
			t.Fatalf("payload.title 不匹配: %v", payload)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("接收端未收到 webhook 调用")
	}

	// 8) 消息落账为 sent（含 external_id 对账）
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d, err := st.GetMessage(context.Background(), msgID)
		if err != nil {
			t.Fatal(err)
		}
		if d.Message.Status == core.MessageStatusSent {
			if len(d.Deliveries) != 1 {
				t.Fatalf("投递数应为 1: %d", len(d.Deliveries))
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	d, _ := st.GetMessage(context.Background(), msgID)
	t.Fatalf("消息未在超时内送达: status=%s", d.Message.Status)
}
