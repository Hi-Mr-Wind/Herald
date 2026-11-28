package api_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/digest"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// newDigestHarness：装配 digest.Manager 的测试环境（挂起响应/落库断言用）。
func newDigestHarness(t *testing.T) *harness {
	t.Helper()
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(fakeProvider{}); err != nil {
		t.Fatal(err)
	}
	enq := &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	enq.Digest = digest.NewManager(digest.Options{Store: st, Sender: enq,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	srv := &api.Server{Store: st, Plugins: reg, Enqueuer: enq}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	h := &harness{ts: ts, st: st, reg: reg}
	h.bootstrap(t)
	return h
}

// notifyDigest 发一条带 digest 配置的通知（缺省路由 r-main）。
func notifyDigest(t *testing.T, h *harness, body map[string]any) (int, map[string]any) {
	t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	if _, ok := body["route_id"]; !ok {
		body["route_id"] = "r-main"
	}
	if _, ok := body["payload"]; !ok {
		body["payload"] = map[string]any{"title": "x"}
	}
	resp, out := h.do(t, "POST", "/v1/notify", body)
	return resp.StatusCode, out
}

// —— notify digest 字段校验：非法/超限 → 400 ——

func TestNotify_Digest字段校验400(t *testing.T) {
	h := newM3Harness(t)
	seed := func() {
		t.Helper()
		if resp, _ := h.do(t, "POST", "/v1/admin/channels", map[string]any{
			"id": "ch-d", "provider_id": "webhook-test", "name": "D",
			"config": map[string]any{"endpoint": "http://example.invalid"},
		}); resp.StatusCode != http.StatusCreated {
			t.Fatalf("建渠道: %d", resp.StatusCode)
		}
		if resp, _ := h.do(t, "POST", "/v1/admin/routes", map[string]any{
			"id": "r-d", "name": "摘要路由", "channel_ids": []string{"ch-d"},
		}); resp.StatusCode != http.StatusCreated {
			t.Fatalf("建路由: %d", resp.StatusCode)
		}
	}
	seed()

	for _, c := range []struct {
		name   string
		digest map[string]any
		want   string
	}{
		{"window 非法", map[string]any{"window": "abc"}, "Go duration"},
		{"window 非正", map[string]any{"window": "0s"}, "正时长"},
		{"window 超 1h", map[string]any{"window": "2h"}, "上限"},
		{"key 编译失败", map[string]any{"key": "payload.["}, "key 表达式编译失败"},
		{"template 语法错误", map[string]any{"template": "{{.bad"}, "模板语法错误"},
	} {
		code, out := notifyDigest(t, h, map[string]any{
			"route_id": "r-d", "payload": map[string]any{"title": "x"}, "digest": c.digest,
		})
		if code != http.StatusBadRequest {
			t.Fatalf("%s 应 400: %d %v", c.name, code, out)
		}
		if msg, _ := out["error"].(string); !strings.Contains(msg, c.want) {
			t.Fatalf("%s 错误 = %v, want 含 %q", c.name, out, c.want)
		}
	}

	// 合法配置 → 202（向前兼容：无 digest 字段同为 202）。
	if code, _ := notifyDigest(t, h, map[string]any{"route_id": "r-d"}); code != http.StatusAccepted {
		t.Fatalf("无 digest 应 202: %d", code)
	}
	if code, _ := notifyDigest(t, h, map[string]any{
		"route_id": "r-d", "digest": map[string]any{"window": "5m", "key": "payload.alert_name"},
	}); code != http.StatusAccepted {
		t.Fatalf("合法 digest 应 202: %d", code)
	}
}

// —— 挂起消息响应 waiting 与落库可查 ——

func TestNotify_Digest挂起响应与落库(t *testing.T) {
	h := newDigestHarness(t)

	notify := func(title string) (int, map[string]any) {
		return notifyDigest(t, h, map[string]any{
			"payload": map[string]any{"alert_name": "CPU", "title": title},
			"digest":  map[string]any{"window": "5m", "key": "payload.alert_name"},
		})
	}

	// 首条即时：202 + queued。
	code, out := notify("t1")
	if code != http.StatusAccepted || out["status"] != core.MessageStatusQueued {
		t.Fatalf("首条 = %d %v, want 202/queued", code, out)
	}
	// 第二条挂起：202 + waiting（记录在库、可查询）。
	code, out = notify("t2")
	if code != http.StatusAccepted || out["status"] != digest.StatusWaiting {
		t.Fatalf("挂起 = %d %v, want 202/waiting", code, out)
	}
	msgID, _ := out["message_id"].(string)
	if msgID == "" {
		t.Fatal("缺 message_id")
	}

	// GET /v1/messages/{id} 可查到挂起态与 digest 元数据。
	resp, got := h.do(t, "GET", "/v1/messages/"+msgID, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("查消息 = %d %v", resp.StatusCode, got)
	}
	if got["status"] != digest.StatusWaiting {
		t.Fatalf("消息状态 = %v, want waiting", got["status"])
	}
	meta, _ := got["metadata"].(map[string]any)
	if meta[digest.MetaKey] != "CPU" || meta[digest.MetaDeadline] == "" {
		t.Fatalf("digest 元数据 = %v", meta)
	}
}

// —— digest 设置键：默认值、校验、0=禁用、窗口上限 ——

func TestSettings_Digest设置键(t *testing.T) {
	h := newM3Harness(t)
	if resp, _ := h.do(t, "POST", "/v1/admin/channels", map[string]any{
		"id": "ch-d", "provider_id": "webhook-test", "name": "D",
		"config": map[string]any{"endpoint": "http://example.invalid"},
	}); resp.StatusCode != http.StatusCreated {
		t.Fatal("建渠道")
	}
	if resp, _ := h.do(t, "POST", "/v1/admin/routes", map[string]any{
		"id": "r-d", "name": "摘要路由", "channel_ids": []string{"ch-d"},
	}); resp.StatusCode != http.StatusCreated {
		t.Fatal("建路由")
	}

	settings := func() map[string]string {
		resp, out := h.do(t, "GET", "/v1/admin/settings", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("查设置 = %d", resp.StatusCode)
		}
		got := map[string]string{}
		for _, e := range out["settings"].([]any) {
			m := e.(map[string]any)
			got[m["key"].(string)] = m["value"].(string)
		}
		return got
	}
	put := func(kv map[string]string) (int, map[string]any) {
		entries := []any{}
		for k, v := range kv {
			entries = append(entries, map[string]any{"key": k, "value": v})
		}
		resp, out := h.do(t, "PUT", "/v1/admin/settings", map[string]any{"settings": entries})
		return resp.StatusCode, out
	}
	notifyWithWindow := func(window string) (int, map[string]any) {
		return notifyDigest(t, h, map[string]any{
			"route_id": "r-d", "payload": map[string]any{"title": "x"},
			"digest": map[string]any{"window": window},
		})
	}

	// 默认值。
	got := settings()
	if got[digest.SettingMaxWindowMinutes] != "60" || got[digest.SettingFlushIntervalSeconds] != "30" {
		t.Fatalf("digest 默认设置 = %v", got)
	}

	// 校验：flush 周期须正整数；窗口上限非负整数。
	if code, _ := put(map[string]string{digest.SettingFlushIntervalSeconds: "0"}); code != http.StatusBadRequest {
		t.Fatalf("flush=0 应 400")
	}
	if code, _ := put(map[string]string{digest.SettingMaxWindowMinutes: "-1"}); code != http.StatusBadRequest {
		t.Fatalf("max=-1 应 400")
	}

	// 0=禁用 digest 功能 → 带 digest 的请求 400。
	if code, _ := put(map[string]string{digest.SettingMaxWindowMinutes: "0"}); code != http.StatusOK {
		t.Fatalf("设 0 应 200")
	}
	code, out := notifyWithWindow("5m")
	if code != http.StatusBadRequest || !strings.Contains(fmtSprint(out), "已禁用") {
		t.Fatalf("禁用后应 400 已禁用: %d %v", code, out)
	}

	// 窗口超上限 → 400；上限内 → 202。
	if code, _ := put(map[string]string{digest.SettingMaxWindowMinutes: "1"}); code != http.StatusOK {
		t.Fatalf("设 1 应 200")
	}
	code, out = notifyWithWindow("30m")
	if code != http.StatusBadRequest || !strings.Contains(fmtSprint(out), "超过上限") {
		t.Fatalf("超上限应 400: %d %v", code, out)
	}
	if code, _ := notifyWithWindow("30s"); code != http.StatusAccepted {
		t.Fatalf("30s 在上限内应 202: %d", code)
	}
}

// fmtSprint 是错误地图的可读化（断言子串用）。
func fmtSprint(out map[string]any) string {
	b, _ := json.Marshal(out)
	return string(b)
}
