package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// newMetricsTestServer 装配 memstore + Series + 记录型 ApplySettings 的 Server。
func newMetricsTestServer() (*Server, *obs.Series, *[]store.Setting) {
	series := obs.NewSeries(obs.Nop())
	applied := &[]store.Setting{}
	s := &Server{
		Store:  memstore.New(),
		Series: series,
		ApplySettings: func(list []store.Setting) {
			*applied = append([]store.Setting(nil), list...)
		},
	}
	return s, series, applied
}

// metricsMux 只挂指标/设置路由（不依赖其他任务的中间件）。
func metricsMux(s *Server) http.Handler {
	mux := http.NewServeMux()
	s.registerMetricsRoutes(mux)
	return mux
}

func doReq(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr
}

func TestMetricsSummaryEndpoint(t *testing.T) {
	s, series, _ := newMetricsTestServer()
	series.DeliveryAttempt("ch1", "p1", obs.OutcomeOK, 100*time.Millisecond)
	series.DeliveryAttempt("ch1", "p1", obs.OutcomeDead, 30*time.Millisecond)
	series.DeliveryAttempt("ch2", "p2", obs.OutcomeRetry, 5*time.Millisecond)
	h := metricsMux(s)

	// 缺省 window = 24h
	rr := doReq(t, h, "GET", "/v1/admin/metrics/summary", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body)
	}
	var got obs.Summary
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("解析响应: %v (%s)", err, rr.Body)
	}
	if got.Window != "24h" {
		t.Errorf("window = %q, want 24h", got.Window)
	}
	if got.Totals.Sent != 1 || got.Totals.Dead != 1 || got.Totals.Retried != 1 {
		t.Errorf("totals = %+v, want sent=1 dead=1 retried=1", got.Totals)
	}
	if len(got.Buckets) != 60 {
		t.Errorf("buckets = %d, want 60", len(got.Buckets))
	}
	if len(got.Channels) != 2 {
		t.Fatalf("channels = %+v, want 2 行", got.Channels)
	}
	if got.Channels[0].ChannelID != "ch1" || got.Channels[0].Sent != 1 || got.Channels[0].Dead != 1 {
		t.Errorf("ch1 行 = %+v", got.Channels[0])
	}

	// window=1h
	rr = doReq(t, h, "GET", "/v1/admin/metrics/summary?window=1h", "")
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Window != "1h" {
		t.Errorf("window = %q, want 1h", got.Window)
	}

	// 非法 window → 400
	rr = doReq(t, h, "GET", "/v1/admin/metrics/summary?window=6h", "")
	if rr.Code != http.StatusBadRequest {
		t.Errorf("window=6h status = %d, want 400", rr.Code)
	}

	// 未装配 Series → 零汇总（契约形状完整）
	s2 := &Server{Store: memstore.New()}
	rr = doReq(t, metricsMux(s2), "GET", "/v1/admin/metrics/summary", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("零汇总 status = %d, want 200", rr.Code)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Totals != (obs.SummaryTotals{}) || len(got.Buckets) != 60 {
		t.Errorf("零汇总 = %+v", got)
	}
}

func TestSettingsEndpoints(t *testing.T) {
	s, _, applied := newMetricsTestServer()
	h := metricsMux(s)

	// GET：全部键恒返回，缺失键给默认值
	rr := doReq(t, h, "GET", "/v1/admin/settings", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET status = %d", rr.Code)
	}
	var env struct {
		Settings []settingEntry `json:"settings"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	want := make([]settingEntry, 0)
	for _, d := range DefaultSettings() {
		want = append(want, settingEntry{Key: d.Key, Value: d.Value})
	}
	if len(env.Settings) != len(want) {
		t.Fatalf("settings = %+v, want %d 键", env.Settings, len(want))
	}
	for i := range want {
		if env.Settings[i] != want[i] {
			t.Errorf("settings[%d] = %+v, want %+v", i, env.Settings[i], want[i])
		}
	}

	// PUT：落库 + 热生效 + 返回合并结果
	rr = doReq(t, h, "PUT", "/v1/admin/settings",
		`{"settings":[{"key":"breaker_failure_threshold","value":"2"},{"key":"log_level","value":"debug"},{"key":"breaker_cooldown_s","value":"45.5"}]}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT status = %d: %s", rr.Code, rr.Body)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range env.Settings {
		got[e.Key] = e.Value
	}
	if got[SettingBreakerFailures] != "2" || got[SettingLogLevel] != "debug" ||
		got[SettingBreakerCooldown] != "45.5" || got[SettingRateBurstDefault] != "100" {
		t.Errorf("合并后设置 = %v", got)
	}

	// 落库
	rec, err := s.Store.GetSetting(context.Background(), SettingBreakerFailures)
	if err != nil || rec == nil || rec.Value != "2" {
		t.Errorf("GetSetting = %+v, err=%v, want value=2", rec, err)
	}

	// 热生效回调收到合并后的完整设置
	if applied == nil || len(*applied) != len(DefaultSettings()) {
		t.Fatalf("ApplySettings 入参 = %+v, want %d 键", applied, len(DefaultSettings()))
	}
	vals := ResolveSettings(*applied)
	if vals.BreakerFailures != 2 || vals.LogLevel.String() != "DEBUG" ||
		vals.BreakerCooldown != 45500*time.Millisecond || vals.RateBurstDefault != 100 {
		t.Errorf("ResolveSettings = %+v", vals)
	}

	// GET 再确认持久化
	rr = doReq(t, h, "GET", "/v1/admin/settings", "")
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	for _, e := range env.Settings {
		if e.Key == SettingBreakerFailures && e.Value != "2" {
			t.Errorf("回读 %s = %q, want 2", e.Key, e.Value)
		}
	}

	// 非法值 → 400
	rr = doReq(t, h, "PUT", "/v1/admin/settings",
		`{"settings":[{"key":"log_level","value":"verbose"}]}`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("非法 log_level status = %d, want 400", rr.Code)
	}
	rr = doReq(t, h, "PUT", "/v1/admin/settings",
		`{"settings":[{"key":"breaker_failure_threshold","value":"0"}]}`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("阈值 0 status = %d, want 400", rr.Code)
	}

	// mcp_enabled：true/false 合法，其余 400。
	rr = doReq(t, h, "PUT", "/v1/admin/settings",
		`{"settings":[{"key":"mcp_enabled","value":"false"}]}`)
	if rr.Code != http.StatusOK {
		t.Errorf("mcp_enabled=false status = %d, want 200: %s", rr.Code, rr.Body)
	}
	rr = doReq(t, h, "PUT", "/v1/admin/settings",
		`{"settings":[{"key":"mcp_enabled","value":"on"}]}`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("mcp_enabled=on status = %d, want 400", rr.Code)
	}

	// 未知键 → 400
	rr = doReq(t, h, "PUT", "/v1/admin/settings",
		`{"settings":[{"key":"nope","value":"1"}]}`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("未知键 status = %d, want 400", rr.Code)
	}

	// 坏请求体 → 400
	rr = doReq(t, h, "PUT", "/v1/admin/settings", `not-json`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("坏请求体 status = %d, want 400", rr.Code)
	}
}
