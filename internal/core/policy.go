package core

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Duration 是配置友好的时长：JSON 里接受 "5m"/"30s" 字符串或纳秒数值。
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch x := v.(type) {
	case string:
		parsed, err := time.ParseDuration(x)
		if err != nil {
			return fmt.Errorf("时长 %q 非法: %w", x, err)
		}
		*d = Duration(parsed)
		return nil
	case float64:
		*d = Duration(time.Duration(x))
		return nil
	}
	return fmt.Errorf("时长需要字符串（如 \"5m\"）或纳秒数值")
}

// Std 转标准时长。
func (d Duration) Std() time.Duration { return time.Duration(d) }

// StrategyType 是投递策略类型。策略分两类（docs/specs/policy-spec.md）：
//
//	选择类（入队时决定发给谁）：fanout / weighted / canary / conditional
//	顺序类（运行时决定怎么发）：failover / quorum
type StrategyType string

const (
	StrategyFanout      StrategyType = "fanout"      // 全部渠道并行
	StrategyFailover    StrategyType = "failover"    // 顺序备选，前一个彻底失败才发下一个
	StrategyWeighted    StrategyType = "weighted"    // 按权重随机选一个渠道（跨消息负载分摊）
	StrategyCanary      StrategyType = "canary"      // 按百分比灰度到新渠道
	StrategyQuorum      StrategyType = "quorum"      // 全发，k 个成功即成功
	StrategyConditional StrategyType = "conditional" // 表达式分支选渠道
)

// StrategyCase 是 conditional 的一个分支：When 为 bool 表达式，首个为真者胜出。
type StrategyCase struct {
	When     string   `json:"when"`
	Channels []string `json:"channels"`
}

// QuietHours 是免打扰时段（本地时间窗口，可跨午夜）。
type QuietHours struct {
	// Start/End 形如 "22:00" / "08:00"。
	Start string `json:"start"`
	End   string `json:"end"`
	// Behavior: hold = 窗口内到达的消息推迟到窗口结束放行（M3a 只实现 hold）。
	Behavior string `json:"behavior,omitempty"`
	// TZ 为 IANA 时区名，空则用服务器本地时区。
	TZ string `json:"tz,omitempty"`
}

// Strategy 是路由的投递策略（配置即生效：入队时固化为快照，改策略只影响新消息）。
type Strategy struct {
	Type StrategyType `json:"type"`

	// weighted：channel_id → 权重（>0）。
	Weights map[string]int `json:"weights,omitempty"`
	// canary：Primary 为主渠道，Canary 为灰度渠道，Percent 为灰度百分比 0-100。
	Percent int      `json:"percent,omitempty"`
	Primary string   `json:"primary,omitempty"`
	Canary  []string `json:"canary,omitempty"`
	// quorum：k 个渠道成功即视为成功（0 = 全部）。
	K int `json:"k,omitempty"`
	// conditional：按序求值 When，首个为真者取其 Channels；全假取 DefaultChannels。
	Cases           []StrategyCase `json:"cases,omitempty"`
	DefaultChannels []string       `json:"default_channels,omitempty"`
	// failover：链顺序（缺省用 route.ChannelIDs 顺序）。
	Order []string `json:"order,omitempty"`

	// —— 投递节流（与类型正交）——
	// Delay：所有投递自入队起延迟（如 "5m"）。
	Delay Duration `json:"delay,omitempty"`
	// DedupWindow：同去重键在窗口内只放行首条（键由 DedupKeyExpr 决定，缺省 route_id）。
	DedupWindow  Duration `json:"dedup_window,omitempty"`
	DedupKeyExpr string   `json:"dedup_key_expr,omitempty"`
	// QuietHours：免打扰时段。
	Qw *QuietHours `json:"quiet_hours,omitempty"`
}

// ParseStrategy 解析策略 JSON（兼容旧的字符串形式 "fanout"）。
func ParseStrategy(raw json.RawMessage) (Strategy, error) {
	s := Strategy{Type: StrategyFanout}
	if len(raw) == 0 {
		return s, nil
	}
	trim := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trim, "{") {
		// 旧格式：纯字符串，如 "fanout"。
		s.Type = StrategyType(strings.Trim(trim, `"`))
		if err := s.Validate(); err != nil {
			return s, err
		}
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("解析策略: %w", err)
	}
	if s.Type == "" {
		s.Type = StrategyFanout
	}
	if err := s.Validate(); err != nil {
		return s, err
	}
	return s, nil
}

// Validate 校验策略完整性。
func (s Strategy) Validate() error {
	switch s.Type {
	case StrategyFanout, StrategyFailover, StrategyQuorum:
		// 无需额外字段。
	case StrategyWeighted:
		if len(s.Weights) == 0 {
			return fmt.Errorf("strategy: weighted 需要 weights")
		}
		for ch, w := range s.Weights {
			if w <= 0 {
				return fmt.Errorf("strategy: 权重必须 > 0（%s=%d）", ch, w)
			}
		}
	case StrategyCanary:
		if s.Primary == "" {
			return fmt.Errorf("strategy: canary 需要 primary")
		}
		if len(s.Canary) == 0 {
			return fmt.Errorf("strategy: canary 需要 canary 渠道列表")
		}
		if s.Percent < 0 || s.Percent > 100 {
			return fmt.Errorf("strategy: percent 必须在 0-100")
		}
	case StrategyConditional:
		if len(s.Cases) == 0 {
			return fmt.Errorf("strategy: conditional 需要 cases")
		}
		for i, c := range s.Cases {
			if strings.TrimSpace(c.When) == "" {
				return fmt.Errorf("strategy: cases[%d].when 不能为空", i)
			}
			if len(c.Channels) == 0 {
				return fmt.Errorf("strategy: cases[%d].channels 不能为空", i)
			}
		}
	default:
		return fmt.Errorf("strategy: 未知类型 %q", s.Type)
	}
	if s.K < 0 {
		return fmt.Errorf("strategy: k 不能为负")
	}
	if s.Delay < 0 {
		return fmt.Errorf("strategy: delay 不能为负")
	}
	if s.DedupWindow < 0 {
		return fmt.Errorf("strategy: dedup_window 不能为负")
	}
	if s.Qw != nil {
		if _, err := parseHHMM(s.Qw.Start); err != nil {
			return fmt.Errorf("strategy: quiet_hours.start: %w", err)
		}
		if _, err := parseHHMM(s.Qw.End); err != nil {
			return fmt.Errorf("strategy: quiet_hours.end: %w", err)
		}
		if b := s.Qw.Behavior; b != "" && b != "hold" {
			return fmt.Errorf("strategy: quiet_hours.behavior 仅支持 hold")
		}
	}
	return nil
}

// ReferencedChannels 返回策略引用到的渠道（用于校验必须在路由绑定集内）。
func (s Strategy) ReferencedChannels() []string {
	seen := map[string]bool{}
	var add = func(ids ...string) {
		for _, id := range ids {
			if id != "" {
				seen[id] = true
			}
		}
	}
	for ch := range s.Weights {
		add(ch)
	}
	add(s.Primary)
	add(s.Canary...)
	for _, c := range s.Cases {
		add(c.Channels...)
	}
	add(s.DefaultChannels...)
	add(s.Order...)
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	return out
}

// SelectChannels 是选择类策略的入队时渠道选择。
// rnd ∈ [0,100) 由调用方注入以便测试；eval 是 conditional 的表达式求值器
// （由 engine 层注入，core 不依赖 expr）。
//
// 返回选中的渠道子集；顺序类策略（failover/quorum）返回全集，运行时再排。
func (s Strategy) SelectChannels(all []string, rnd int, eval func(expr string) (bool, error)) ([]string, error) {
	switch s.Type {
	case StrategyFanout, StrategyFailover, StrategyQuorum:
		return append([]string(nil), all...), nil
	case StrategyWeighted:
		total := 0
		for _, ch := range all {
			total += s.Weights[ch]
		}
		if total == 0 {
			return nil, fmt.Errorf("strategy: weights 未覆盖路由的任何渠道")
		}
		pick := rnd % 100 * total / 100
		acc := 0
		for _, ch := range all {
			acc += s.Weights[ch]
			if pick < acc {
				return []string{ch}, nil
			}
		}
		return []string{all[len(all)-1]}, nil
	case StrategyCanary:
		if rnd%100 < s.Percent {
			return append([]string(nil), s.Canary...), nil
		}
		return []string{s.Primary}, nil
	case StrategyConditional:
		for _, c := range s.Cases {
			ok, err := eval(c.When)
			if err != nil {
				return nil, fmt.Errorf("strategy: 求值 %q: %w", c.When, err)
			}
			if ok {
				return append([]string(nil), c.Channels...), nil
			}
		}
		return append([]string(nil), s.DefaultChannels...), nil
	default:
		return nil, fmt.Errorf("strategy: 未知类型 %q", s.Type)
	}
}

// parseHHMM 解析 "HH:MM" → 当日分钟数。
func parseHHMM(s string) (int, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, fmt.Errorf("需要 HH:MM 格式，得到 %q", s)
	}
	h, err := strconv.Atoi(parts[0])
	if err != nil || h < 0 || h > 23 {
		return 0, fmt.Errorf("小时无效: %q", parts[0])
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 0 || m > 59 {
		return 0, fmt.Errorf("分钟无效: %q", parts[1])
	}
	return h*60 + m, nil
}

// QuietHoldUntil 返回免打扰窗口的结束时刻（now 之后的最近一次窗口结束）。
// 不在窗口内返回 (nil, nil)。
func (q *QuietHours) QuietHoldUntil(now time.Time) (*time.Time, error) {
	if q == nil {
		return nil, nil
	}
	loc := now.Location()
	if q.TZ != "" {
		l, err := time.LoadLocation(q.TZ)
		if err != nil {
			return nil, fmt.Errorf("时区 %q: %w", q.TZ, err)
		}
		loc = l
	}
	local := now.In(loc)
	start, err1 := parseHHMM(q.Start)
	end, err2 := parseHHMM(q.End)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("quiet_hours 时间格式错误")
	}
	minute := local.Hour()*60 + local.Minute()
	inWindow := false
	if start <= end {
		inWindow = minute >= start && minute < end
	} else {
		// 跨午夜：如 22:00-08:00。
		inWindow = minute >= start || minute < end
	}
	if !inWindow {
		return nil, nil
	}
	// 计算下一个窗口结束时刻。
	y, mo, d := local.Date()
	endAt := time.Date(y, mo, d, end/60, end%60, 0, 0, loc)
	if !endAt.After(local) {
		endAt = endAt.Add(24 * time.Hour)
	}
	return &endAt, nil
}
