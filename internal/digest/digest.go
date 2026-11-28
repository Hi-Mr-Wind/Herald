// Package digest 实现消息级聚合摘要（trailing digest）：窗口内同组合消息合并为
// 一条摘要发送，降噪（docs/specs/policy-spec.md「聚合摘要（digest）」节）。
//
// 机制（消息级 opt-in）：
//  1. 窗口内第一条同 key 消息照常入队投递（不延迟实时性）；
//  2. 后续同 key 消息挂起不投递：消息置 waiting（记录在库、可查询，语义同
//     quiet_hours 挂起），由 Manager 在窗口结束时处理；
//  3. 窗口结束：挂起的 N 条合并为一条 digest 消息经 Enqueuer 发到同路由
//     （payload={title, content, count}、variables.digest=true），
//     被合并的原消息置 suppressed（last_error="已并入摘要 <digest_msg_id>"）；
//  4. 进程重启丢失内存桶 → 兜底扫描（默认每 60s）处理 waiting 且超窗的挂起消息。
package digest

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

const (
	// DefaultWindow 请求缺省聚合窗口。
	DefaultWindow = 5 * time.Minute
	// MaxWindow 窗口硬上限（与设置 digest_max_window_minutes 取较严者）。
	MaxWindow = time.Hour
	// DefaultTemplate 缺省摘要文案模板（与示例一致）。
	DefaultTemplate = "「{{.key}}」窗口内 {{.count}} 条：{{.summary}}"
	// SummaryJoin 是 {{.summary}} 中各摘要行的拼接符（title 内联展示；
	// digest 消息的 content 字段用换行拼接）。
	SummaryJoin = "；"
	// VariableDigest 是摘要消息的来源标记（variables.digest=true）。
	VariableDigest = "digest"

	// 消息级状态（digest 对 core 状态机的扩展，见 policy-spec「聚合摘要」节）：
	// waiting=挂起未投递（等窗口结束合并，记录在库、可查询）；
	// suppressed=已并入摘要（策略性归并，不算失败）。
	StatusWaiting    = "waiting"
	StatusSuppressed = "suppressed"

	// 设置键（api/metrics.go 注册默认值；Manager/Enqueuer 按此读取）。
	// SettingMaxWindowMinutes 摘要窗口上限（分钟，缺省 60，0=禁用 digest 功能）。
	SettingMaxWindowMinutes = "digest_max_window_minutes"
	// SettingFlushIntervalSeconds 摘要合并与兜底扫描周期（秒，缺省 30）。
	SettingFlushIntervalSeconds = "digest_flush_interval_seconds"

	// 挂起消息的 digest 元数据键（Message.Metadata，兜底扫描依赖）。
	MetaKey      = "digest.key"      // 分组键值
	MetaWindow   = "digest.window"   // 窗口（如 "5m"）
	MetaDeadline = "digest.deadline" // 窗口结束时刻（Unix 毫秒）
	MetaExpr     = "digest.key_expr" // 分组键表达式（诊断用，可空）
	MetaTemplate = "digest.template" // 自定义摘要模板（可空=缺省）
)

// defaultTmpl 是内置摘要文案模板（DefaultTemplate）。
var defaultTmpl = template.Must(template.New("digest").Parse(DefaultTemplate))

// Request 是 notify 请求的 digest 字段（原始形态，向前兼容的可选字段）。
type Request struct {
	// Window：Go duration（如 "5m"），缺省 5m，>0 且 ≤1h/设置上限。
	Window string `json:"window,omitempty"`
	// Key：expr 分组表达式（同 key 合并；空=全部同组合）。环境同策略表达式：
	// payload / variables / priority / target。
	Key string `json:"key,omitempty"`
	// Template：摘要文案模板（text/template，可选，缺省内置）。
	Template string `json:"template,omitempty"`
}

// Config 是校验后的 digest 配置。
type Config struct {
	Window   time.Duration
	Key      string // expr 源码（空=同路由同组）
	Template string // 模板源码（空=DefaultTemplate）

	keyProg *vm.Program
	tmpl    *template.Template
}

// ParseConfig 校验请求级 digest 配置：
//   - window 为 Go duration（缺省 5m）：非法/非正/超过 1h 或 max → 错误；
//     max=0 表示 digest 功能已禁用（digest_max_window_minutes=0）；
//   - key 为 expr 表达式：编译失败 → 错误；
//   - template 为 text/template：语法错误 → 错误。
func ParseConfig(req Request, max time.Duration) (*Config, error) {
	cfg := &Config{Window: DefaultWindow, Key: req.Key, Template: req.Template}

	if req.Window != "" {
		d, err := time.ParseDuration(req.Window)
		if err != nil {
			return nil, fmt.Errorf("window %q 不是合法的 Go duration（如 5m、30s）", req.Window)
		}
		cfg.Window = d
	}
	if max <= 0 {
		return nil, fmt.Errorf("digest 功能已禁用（%s=0）", SettingMaxWindowMinutes)
	}
	if cfg.Window <= 0 {
		return nil, fmt.Errorf("window 必须为正时长，得到 %s", cfg.Window)
	}
	if cfg.Window > MaxWindow {
		return nil, fmt.Errorf("window %s 超过硬上限 %s", cfg.Window, MaxWindow)
	}
	if cfg.Window > max {
		return nil, fmt.Errorf("window %s 超过上限 %s（%s）", cfg.Window, max, SettingMaxWindowMinutes)
	}

	if cfg.Key != "" {
		env := map[string]any{
			"payload":   map[string]any{},
			"variables": map[string]string{},
			"priority":  "",
			"target":    []core.Target{},
		}
		prog, err := expr.Compile(cfg.Key, expr.Env(env))
		if err != nil {
			return nil, fmt.Errorf("key 表达式编译失败: %w", err)
		}
		cfg.keyProg = prog
	}

	if cfg.Template != "" {
		t, err := template.New("digest").Parse(cfg.Template)
		if err != nil {
			return nil, fmt.Errorf("template 模板语法错误: %w", err)
		}
		cfg.tmpl = t
	}
	return cfg, nil
}

// GroupKey 求值分组键：key 表达式按 payload/variables/priority/target 求值
// （标量按 %v 转字符串；nil/缺失 → 空串）；key 为空时取 routeID（同路由同组）。
func (c *Config) GroupKey(payload map[string]any, variables map[string]string, priority core.Priority, targets []core.Target, routeID string) (string, error) {
	if c.Key == "" {
		return routeID, nil
	}
	env := map[string]any{
		"payload":   payload,
		"variables": variables,
		"priority":  string(priority),
		"target":    targets,
	}
	out, err := expr.Run(c.keyProg, env)
	if err != nil {
		return "", fmt.Errorf("求值 key 表达式 %q: %w", c.Key, err)
	}
	if out == nil {
		return "", nil
	}
	if s, ok := out.(string); ok {
		return s, nil
	}
	return fmt.Sprintf("%v", out), nil
}

// Render 渲染摘要文案（模板变量：key/count/summary/lines/route/window）。
func (c *Config) Render(data map[string]any) (string, error) {
	return render(c.Template, data)
}

// render 用模板渲染；src 空 → 内置模板。
func render(src string, data map[string]any) (string, error) {
	t := defaultTmpl
	if src != "" {
		parsed, err := template.New("digest").Parse(src)
		if err != nil {
			return "", err
		}
		t = parsed
	}
	var buf strings.Builder
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// SummaryLine 生成单条消息的摘要行：payload.title 为非空字符串时取它，
// 否则为 payload 的紧凑 JSON（键排序，确定性）。
func SummaryLine(payload map[string]any) string {
	if t, ok := payload["title"].(string); ok && t != "" {
		return t
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Sprintf("%v", payload)
	}
	return string(b)
}

// MergedNote 是被合并原消息的 last_error 文案（"已并入摘要 <digest_msg_id>"）。
func MergedNote(digestMsgID string) string {
	return "已并入摘要 " + digestMsgID
}

// IdempotencyKey 是摘要消息的幂等键：同 (app, route, 分组键, 窗口结束时刻)
// 只产生一条摘要消息（合并部分失败重试时经原链路幂等防重发）。
func IdempotencyKey(appID, routeID, keyValue string, deadline time.Time) string {
	return fmt.Sprintf("digest:%s:%s:%s:%d", appID, routeID, keyValue, deadline.UnixMilli())
}

// WithMeta 把 digest 元数据写入消息 Metadata 的副本（digest.* 前缀，不进业务渲染）。
// 兜底扫描（Manager.ScanOrphans）依赖这些键重建分组。
func WithMeta(meta map[string]string, cfg Config, d Decision) map[string]string {
	out := make(map[string]string, len(meta)+5)
	for k, v := range meta {
		out[k] = v
	}
	out[MetaKey] = d.KeyValue
	out[MetaWindow] = cfg.Window.String()
	out[MetaDeadline] = strconv.FormatInt(d.Deadline.UnixMilli(), 10)
	if cfg.Key != "" {
		out[MetaExpr] = cfg.Key
	}
	if cfg.Template != "" {
		out[MetaTemplate] = cfg.Template
	}
	return out
}

// EffectiveMaxWindow 读取 digest_max_window_minutes（缺省 60，0=禁用），
// 并夹到 1h 硬上限；设置非法/缺失回退 60 分钟。
func EffectiveMaxWindow(ctx context.Context, st store.Store) time.Duration {
	minutes := 60
	if st != nil {
		if s, err := st.GetSetting(ctx, SettingMaxWindowMinutes); err == nil && s != nil && s.Value != "" {
			if n, err := strconv.Atoi(s.Value); err == nil && n >= 0 {
				minutes = n
			}
		}
	}
	if minutes == 0 {
		return 0
	}
	d := time.Duration(minutes) * time.Minute
	if d > MaxWindow {
		return MaxWindow
	}
	return d
}

// EffectiveFlushInterval 读取 digest_flush_interval_seconds（缺省 30s；
// 非法/≤0 回退 30s）。
func EffectiveFlushInterval(ctx context.Context, st store.Store) time.Duration {
	seconds := 30
	if st != nil {
		if s, err := st.GetSetting(ctx, SettingFlushIntervalSeconds); err == nil && s != nil && s.Value != "" {
			if n, err := strconv.Atoi(s.Value); err == nil && n > 0 {
				seconds = n
			}
		}
	}
	return time.Duration(seconds) * time.Second
}
