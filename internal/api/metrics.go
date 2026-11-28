package api

import (
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/digest"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/store"
)

// 指标汇总（首页图表数据）与全局设置（熔断/限流/日志级别）。
//
// 指标时序由 obs.Series（内存时间桶环）维护，引擎每次投递落账喂入；
// 服务重启后从零累计（DB 级历史后续接）。全局设置落库（store.Setting）
// 且 PUT 后经 ApplySettings 回调热生效。

// —— 全局设置键（web/types.ts SettingEntry）——
const (
	// SettingBreakerFailures 连续失败开路阈值（缺省 5）。
	SettingBreakerFailures = "breaker_failure_threshold"
	// SettingBreakerCooldown 开路冷却秒数（缺省 30）。
	SettingBreakerCooldown = "breaker_cooldown_s"
	// SettingRateBurstDefault 限流缺省突发容量（缺省 100）。
	SettingRateBurstDefault = "rate_burst_default"
	// SettingLogLevel 日志级别 debug|info|warn|error（缺省 info）。
	SettingLogLevel = "log_level"
	// SettingMCPEnabled 内置 MCP HTTP 端点开关 true|false（缺省 true）。
	// false 时 /mcp 返回 503；每次请求读取，PUT 热生效无需重启。
	SettingMCPEnabled = "mcp_enabled"
	// —— 告警联动（b-alerts）——
	SettingAlertEnabled         = "alert_enabled"                // true|false
	SettingAlertRouteID         = "alert_route_id"               // 告警走的路由 ID
	SettingAlertDeadThreshold   = "alert_dead_letter_threshold"  // 窗口内死信数阈值（0=关）
	SettingAlertFailureRate     = "alert_failure_rate_threshold" // 窗口失败率百分比阈值（0=关）
	SettingAlertWindowMinutes   = "alert_window_minutes"         // 统计窗口（分钟）
	SettingAlertCooldownMinutes = "alert_cooldown_minutes"       // 告警抑制（分钟）
	// —— 数据保留（b-retention）——
	SettingRetentionAction   = "retention_action"           // delete|archive|upload
	SettingRetentionDays     = "retention_keep_days"        // 按时间保留天数（0=关）
	SettingRetentionCount    = "retention_keep_count"       // 按条数保留最新 N（0=关）
	SettingRetentionTarget   = "retention_target"           // archive=目录；upload=URL
	SettingRetentionInterval = "retention_interval_minutes" // 检查周期（分钟）
	// —— 聚合摘要（digest，policy-spec「聚合摘要」节）——
	// SettingDigestMaxWindowMinutes 摘要窗口上限（分钟，缺省 60，0=禁用 digest 功能）。
	// 键值同 digest.SettingMaxWindowMinutes（digest 包按此键读取）。
	SettingDigestMaxWindowMinutes = digest.SettingMaxWindowMinutes
	// SettingDigestFlushIntervalSeconds 摘要合并与兜底扫描周期（秒，缺省 30）。
	// 键值同 digest.SettingFlushIntervalSeconds。
	SettingDigestFlushIntervalSeconds = digest.SettingFlushIntervalSeconds
	// —— LLM 生成后端（工作流 AI 生成，internal/gen）——
	// SettingLLMBaseURL OpenAI 兼容 API 基地址（空=未配置；如 https://api.openai.com/v1）。
	SettingLLMBaseURL = "llm_base_url"
	// SettingLLMAPIKey API Key（空=未配置；GET/PUT 响应打码显示，见 maskSecret）。
	SettingLLMAPIKey = "llm_api_key"
	// SettingLLMModel 模型名（如 gpt-4o-mini）。
	SettingLLMModel = "llm_model"
	// SettingLLMTimeoutSeconds LLM 生成回路总预算（秒，缺省 300，0=用内置缺省）。
	SettingLLMTimeoutSeconds = "llm_timeout_seconds"
)

// zeroSeries 是未装配 Series 时的零汇总兜底（保证响应契约形状完整）。
var zeroSeries = obs.NewSeries(nil)

// settingEntry 是 GET/PUT /v1/admin/settings 的键值项。
type settingEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// SettingsValues 是全局设置的强类型视图（启动装载与热生效共用）。
type SettingsValues struct {
	BreakerFailures  int           // breaker_failure_threshold
	BreakerCooldown  time.Duration // breaker_cooldown_s
	RateBurstDefault int           // rate_burst_default
	LogLevel         slog.Level    // log_level
}

// DefaultSettings 返回全量默认设置（固定顺序）。
func DefaultSettings() []store.Setting {
	return []store.Setting{
		{Key: SettingBreakerFailures, Value: "5"},
		{Key: SettingBreakerCooldown, Value: "30"},
		{Key: SettingRateBurstDefault, Value: "100"},
		{Key: SettingLogLevel, Value: "info"},
		{Key: SettingMCPEnabled, Value: "true"},
		{Key: SettingAlertEnabled, Value: "false"},
		{Key: SettingAlertRouteID, Value: ""},
		{Key: SettingAlertDeadThreshold, Value: "5"},
		{Key: SettingAlertFailureRate, Value: "30"},
		{Key: SettingAlertWindowMinutes, Value: "10"},
		{Key: SettingAlertCooldownMinutes, Value: "30"},
		{Key: SettingRetentionAction, Value: "delete"},
		{Key: SettingRetentionDays, Value: "30"},
		{Key: SettingRetentionCount, Value: "0"},
		{Key: SettingRetentionTarget, Value: ""},
		{Key: SettingRetentionInterval, Value: "60"},
		{Key: SettingDigestMaxWindowMinutes, Value: "60"},
		{Key: SettingDigestFlushIntervalSeconds, Value: "30"},
		{Key: SettingLLMBaseURL, Value: ""},
		{Key: SettingLLMAPIKey, Value: ""},
		{Key: SettingLLMModel, Value: ""},
		{Key: SettingLLMTimeoutSeconds, Value: "300"},
	}
}

// MergeSettings 用存储值覆盖默认值：全部键恒返回（固定顺序），缺失键给默认值。
func MergeSettings(stored []store.Setting) []store.Setting {
	byKey := make(map[string]string, len(stored))
	for _, s := range stored {
		byKey[s.Key] = s.Value
	}
	merged := DefaultSettings()
	for i := range merged {
		if v, ok := byKey[merged[i].Key]; ok && v != "" {
			merged[i].Value = v
		}
	}
	return merged
}

// ResolveSettings 把设置列表解析为强类型值；非法/缺失值回退默认值（脏数据兜底）。
func ResolveSettings(list []store.Setting) SettingsValues {
	v := SettingsValues{
		BreakerFailures:  5,
		BreakerCooldown:  30 * time.Second,
		RateBurstDefault: 100,
		LogLevel:         slog.LevelInfo,
	}
	for _, s := range list {
		switch s.Key {
		case SettingBreakerFailures:
			if n, err := strconv.Atoi(s.Value); err == nil && n > 0 {
				v.BreakerFailures = n
			}
		case SettingBreakerCooldown:
			if f, err := strconv.ParseFloat(s.Value, 64); err == nil && f > 0 {
				v.BreakerCooldown = time.Duration(f * float64(time.Second))
			}
		case SettingRateBurstDefault:
			if n, err := strconv.Atoi(s.Value); err == nil && n > 0 {
				v.RateBurstDefault = n
			}
		case SettingLogLevel:
			v.LogLevel = parseLogLevel(s.Value, slog.LevelInfo)
		}
	}
	return v
}

// parseLogLevel 解析日志级别字符串；非法回退 def。
func parseLogLevel(value string, def slog.Level) slog.Level {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "debug":
		return slog.LevelDebug
	case "info":
		return slog.LevelInfo
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return def
}

// normalizeSetting 校验并规范化一个设置项（PUT 入口把关）；非法返回错误。
func normalizeSetting(key, value string) (string, error) {
	value = strings.TrimSpace(value)
	switch key {
	case SettingBreakerFailures, SettingRateBurstDefault, SettingDigestFlushIntervalSeconds:
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return "", fmt.Errorf("设置 %s 需为正整数", key)
		}
		return strconv.Itoa(n), nil
	case SettingBreakerCooldown:
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || f <= 0 {
			return "", fmt.Errorf("设置 %s 需为正数（秒）", key)
		}
		if f == math.Floor(f) {
			return strconv.FormatInt(int64(f), 10), nil
		}
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	case SettingLogLevel:
		lvl := strings.ToLower(value)
		switch lvl {
		case "debug", "info", "warn", "error":
			return lvl, nil
		}
		return "", fmt.Errorf("设置 %s 需为 debug|info|warn|error", key)
	case SettingMCPEnabled, SettingAlertEnabled:
		b := strings.ToLower(value)
		switch b {
		case "true", "false":
			return b, nil
		}
		return "", fmt.Errorf("设置 %s 需为 true|false", key)
	case SettingAlertRouteID, SettingRetentionTarget:
		return value, nil // 可为空
	case SettingAlertDeadThreshold, SettingAlertWindowMinutes, SettingAlertCooldownMinutes,
		SettingRetentionDays, SettingRetentionCount, SettingRetentionInterval,
		SettingDigestMaxWindowMinutes:
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return "", fmt.Errorf("设置 %s 需为非负整数", key)
		}
		return strconv.Itoa(n), nil
	case SettingAlertFailureRate:
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 || n > 100 {
			return "", fmt.Errorf("设置 %s 需为 0-100 的整数", key)
		}
		return strconv.Itoa(n), nil
	case SettingRetentionAction:
		a := strings.ToLower(value)
		switch a {
		case "delete", "archive", "upload":
			return a, nil
		}
		return "", fmt.Errorf("设置 %s 需为 delete|archive|upload", key)
	case SettingLLMBaseURL:
		if value == "" {
			return "", nil // 空=清除配置
		}
		u, err := url.Parse(value)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", fmt.Errorf("设置 %s 需为 http(s) URL", key)
		}
		return value, nil
	case SettingLLMAPIKey, SettingLLMModel:
		return value, nil // 可为空（清除配置）
	case SettingLLMTimeoutSeconds:
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return "", fmt.Errorf("设置 %s 需为非负整数（0=用内置缺省 300 秒）", key)
		}
		return strconv.Itoa(n), nil
	}
	return "", fmt.Errorf("未知设置键 %q", key)
}

// maskSecret 把敏感设置值打码为可显示形态：保留末 4 位，空值原样返回。
// GET / PUT 响应都走打码；PUT 回传的打码值不会覆盖真实值（见 handlePutSettings）。
func maskSecret(v string) string {
	if v == "" {
		return ""
	}
	if len(v) <= 4 {
		return "****"
	}
	return "****" + v[len(v)-4:]
}

// registerMetricsRoutes 挂指标汇总与全局设置路由。
func (s *Server) registerMetricsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/admin/metrics/summary", s.handleMetricsSummary)
	mux.HandleFunc("GET /v1/admin/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /v1/admin/settings", s.handlePutSettings)
}

// handleMetricsSummary 返回窗口内指标汇总。
// query：window=1h|24h|7d（缺省 24h）。响应形状见 web/types.ts MetricsSummary。
// 队列积压快照（queue_depth / oldest_pending_seconds）来自 store.QueueDepth，
// best-effort 装配：查失败只打日志，字段保持 0，不影响汇总主体。
func (s *Server) handleMetricsSummary(w http.ResponseWriter, r *http.Request) {
	series := s.Series
	if series == nil {
		series = zeroSeries
	}
	summ, err := series.Summary(r.URL.Query().Get("window"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "window 参数需为 1h/24h/7d")
		return
	}
	if s.Store != nil {
		depth, oldest, qerr := s.Store.QueueDepth(r.Context())
		if qerr != nil {
			if s.Log != nil {
				s.Log.Warn("读队列深度失败", "err", qerr)
			}
		} else {
			summ.QueueDepth = int64(depth)
			summ.OldestPendingSeconds = oldest
		}
	}
	// 系统资源：每次请求采样（内部防抖 ≥10s 落环）。
	if s.Sys != nil {
		summ.Sys = s.Sys.Sample()
		summ.SysHistory = s.Sys.History()
	} else {
		summ.SysHistory = []obs.SysSample{}
	}
	writeJSON(w, http.StatusOK, summ)
}

// handleGetSettings 返回全部设置（缺失键给默认值）。
func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	stored, err := s.Store.ListSettings(r.Context())
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": toSettingEntries(MergeSettings(stored))})
}

// handlePutSettings 落库并热生效（经 s.ApplySettings 回调应用熔断/限流/日志级别）。
// body：{"settings":[{"key":"…","value":"…"}]}；返回合并默认值后的完整设置。
func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Settings []settingEntry `json:"settings"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, `请求体非法（需 {"settings":[{"key":"…","value":"…"}]}）`)
		return
	}
	entries := body.Settings
	for i := range entries {
		v, err := normalizeSetting(entries[i].Key, entries[i].Value)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		entries[i].Value = v
	}
	// llm_api_key 打码回传保护：GET 打码显示后被前端原样保存时，不覆盖真实值。
	current := map[string]string{}
	if storedNow, err := s.Store.ListSettings(r.Context()); err == nil {
		for _, it := range storedNow {
			current[it.Key] = it.Value
		}
	}
	writes := make([]settingEntry, 0, len(entries))
	for _, e := range entries {
		if e.Key == SettingLLMAPIKey && current[e.Key] != "" && e.Value == maskSecret(current[e.Key]) {
			continue
		}
		writes = append(writes, e)
	}
	now := time.Now()
	for _, e := range writes {
		if err := s.Store.SetSetting(r.Context(), store.Setting{Key: e.Key, Value: e.Value, UpdatedAt: now}); err != nil {
			mapStoreErr(w, err)
			return
		}
	}

	stored, err := s.Store.ListSettings(r.Context())
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	merged := MergeSettings(stored)
	if s.ApplySettings != nil {
		s.ApplySettings(merged) // 热生效：熔断阈值/冷却、限流缺省突发、日志级别
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": toSettingEntries(merged)})
}

// toSettingEntries 转换为响应键值项（llm_api_key 打码显示）。
func toSettingEntries(list []store.Setting) []settingEntry {
	out := make([]settingEntry, 0, len(list))
	for _, s := range list {
		v := s.Value
		if s.Key == SettingLLMAPIKey {
			v = maskSecret(v)
		}
		out = append(out, settingEntry{Key: s.Key, Value: v})
	}
	return out
}
