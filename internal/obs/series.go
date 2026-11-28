package obs

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// Series —— 指标时序装饰器（内存时间桶环）
// ---------------------------------------------------------------------------

// 时序桶参数：
//   - 原始桶宽 60s，环内保留最近 7 天（10080 分钟桶）；
//   - summary 按窗口重采样成约 60 个输出桶返回。
const (
	seriesBucketSec   = 60
	seriesRingBuckets = 7 * 24 * 60 // 10080 分钟 = 7 天
	summaryBuckets    = 60
)

// seriesChanCounters 是单桶内的单渠道计数。
type seriesChanCounters struct {
	sent       int
	retried    int
	dead       int
	suppressed int
	latSumMs   float64
	latCount   int
}

// seriesBucket 是一个分钟桶：全局计数 + 分渠道计数 + 延迟累计。
type seriesBucket struct {
	minute     int64 // 桶起点（Unix 分钟）；环槽复用时按此判定过期
	sent       int
	retried    int
	dead       int
	suppressed int
	latSumMs   float64
	latCount   int
	channels   map[string]*seriesChanCounters
}

// Series 是 Metrics 的时序装饰器：包装任意 Metrics 实现，同时把投递落账事件
// （DeliveryAttempt，每次投递落账喂一次）计入内存时间桶，供
// GET /v1/admin/metrics/summary 聚合。其余指标方法只透传。
//
// 语义映射（outcome → 计数器）：ok→sent、retry→retried、
// dead/error→dead、suppressed→suppressed；延迟（dur）对全部落账事件累计，
// avg_latency_ms = 窗口内落账事件的平均耗时。
//
// 时序在内存中维护，服务重启后从零累计（DB 级历史后续接）。
// 并发安全。
type Series struct {
	inner Metrics

	mu      sync.Mutex
	buckets [seriesRingBuckets]*seriesBucket
	// now 是测试注入的时钟；nil 表示 time.Now。
	now func() time.Time
}

// NewSeries 返回包装 inner 的时序装饰器；inner 为 nil 时用 Nop()。
func NewSeries(inner Metrics) *Series {
	if inner == nil {
		inner = Nop()
	}
	return &Series{inner: inner}
}

// clock 返回当前时刻（测试可注入 s.now）。
func (s *Series) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// —— Metrics 实现（装饰透传 + 时序落账）——

// NotifyReceived 透传（时序只覆盖投递落账）。
func (s *Series) NotifyReceived(routeID string) {
	s.inner.NotifyReceived(routeID)
}

// DeliveryAttempt 透传并计入时序。
func (s *Series) DeliveryAttempt(channelID, providerID string, outcome DeliveryOutcome, dur time.Duration) {
	s.inner.DeliveryAttempt(channelID, providerID, outcome, dur)
	s.record(channelID, outcome, dur.Seconds()*1000)
}

// RateLimited 透传。
func (s *Series) RateLimited(channelID string) {
	s.inner.RateLimited(channelID)
}

// BreakerTransition 透传。
func (s *Series) BreakerTransition(channelID string, from, to string) {
	s.inner.BreakerTransition(channelID, from, to)
}

// StrategySuppressed 透传（入队期抑制不产生投递落账，不计入时序）。
func (s *Series) StrategySuppressed(routeID, reason string) {
	s.inner.StrategySuppressed(routeID, reason)
}

// record 把一次投递落账写入当前分钟桶（过期环槽懒重置 = 7 天保留淘汰）。
func (s *Series) record(channelID string, outcome DeliveryOutcome, latencyMs float64) {
	minute := s.clock().Unix() / seriesBucketSec
	slot := minute % seriesRingBuckets
	if slot < 0 {
		slot += seriesRingBuckets
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	b := s.buckets[slot]
	if b == nil {
		b = &seriesBucket{minute: minute}
		s.buckets[slot] = b
	}
	if b.minute != minute {
		*b = seriesBucket{minute: minute} // 环槽被更晚的分钟复用 → 整桶重置
	}

	applyOutcome := func(c *seriesChanCounters) {
		switch outcome {
		case OutcomeOK:
			c.sent++
			c.latSumMs += latencyMs
			c.latCount++
		case OutcomeRetry:
			c.retried++
			c.latSumMs += latencyMs
			c.latCount++
		case OutcomeSuppressed:
			c.suppressed++
			c.latSumMs += latencyMs
			c.latCount++
		default: // OutcomeDead / OutcomeError：落账进死信
			c.dead++
			c.latSumMs += latencyMs
			c.latCount++
		}
	}

	switch outcome {
	case OutcomeOK:
		b.sent++
	case OutcomeRetry:
		b.retried++
	case OutcomeSuppressed:
		b.suppressed++
	default:
		b.dead++
	}
	b.latSumMs += latencyMs
	b.latCount++

	if channelID == "" {
		return
	}
	c := b.channels[channelID]
	if c == nil {
		c = &seriesChanCounters{}
		if b.channels == nil {
			b.channels = make(map[string]*seriesChanCounters)
		}
		b.channels[channelID] = c
	}
	applyOutcome(c)
}

// —— 汇总视图（GET /v1/admin/metrics/summary 的 JSON 契约，见 web/types.ts）——

// SummaryTotals 是窗口内累计计数。
type SummaryTotals struct {
	Sent       int `json:"sent"`
	Retried    int `json:"retried"`
	Dead       int `json:"dead"`
	Suppressed int `json:"suppressed"`
}

// SummaryBucket 是重采样后的时间桶（t = 桶起点 Unix 秒）。
type SummaryBucket struct {
	T       int64 `json:"t"`
	Sent    int   `json:"sent"`
	Retried int   `json:"retried"`
	Dead    int   `json:"dead"`
}

// SummaryChannel 是窗口内的渠道汇总行。
type SummaryChannel struct {
	ChannelID    string  `json:"channel_id"`
	Sent         int     `json:"sent"`
	Dead         int     `json:"dead"`
	SuccessRate  float64 `json:"success_rate"`
	AvgLatencyMs float64 `json:"avg_latency_ms"`
}

// Summary 是指标汇总响应。
//
//   - success_rate = sent / (sent + dead)（无终态事件为 0；suppressed 不算失败不进分母）；
//   - avg_latency_ms = 窗口内全部落账事件的平均耗时；
//   - throughput_per_min = 窗口内发送数 / 窗口分钟数（Totals.Sent / 窗口分钟）；
//   - buckets 恒为 60 个（零值补齐，图表 x 轴连续）；
//   - channels 只含窗口内有事件的渠道，按 sent 降序（同分按 channel_id 升序）；
//   - queue_depth / oldest_pending_seconds 是队列积压快照（数据来自存储层
//     store.QueueDepth，由 API 层装配进来；Series 自身不查库，零值为 0）。
type Summary struct {
	Window       string           `json:"window"`
	Totals       SummaryTotals    `json:"totals"`
	SuccessRate  float64          `json:"success_rate"`
	AvgLatencyMs float64          `json:"avg_latency_ms"`
	Buckets      []SummaryBucket  `json:"buckets"`
	Channels     []SummaryChannel `json:"channels"`
	// —— 性能指标（首页监控，向前兼容新增字段）——
	QueueDepth           int64   `json:"queue_depth"`
	OldestPendingSeconds int64   `json:"oldest_pending_seconds"`
	ThroughputPerMin     float64 `json:"throughput_per_min"`
	// —— 系统资源（SysSampler 采样装配；无采样器时为零值/空历史）——
	Sys        SysMetrics  `json:"sys"`
	SysHistory []SysSample `json:"sys_history"`
}

// Summary 聚合指定窗口的时序。window 取 "1h" / "24h" / "7d"，空串缺省 "24h"；
// 其余值返回错误（API 层映射为 400）。
func (s *Series) Summary(window string) (Summary, error) {
	dur, label, err := parseWindow(window)
	if err != nil {
		return Summary{}, err
	}
	outSec := int64(dur/time.Second) / summaryBuckets
	nowSec := s.clock().Unix()
	curSlot := nowSec / outSec
	firstSlot := curSlot - summaryBuckets + 1

	out := Summary{
		Window:   label,
		Buckets:  make([]SummaryBucket, summaryBuckets),
		Channels: []SummaryChannel{},
	}
	for k := range out.Buckets {
		out.Buckets[k].T = (firstSlot + int64(k)) * outSec
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	chanTotals := map[string]*seriesChanCounters{}
	var latSumMs float64
	var latCount int

	for _, b := range s.buckets {
		if b == nil {
			continue
		}
		ts := b.minute * seriesBucketSec
		idx := ts/outSec - firstSlot
		if idx < 0 || idx >= summaryBuckets {
			continue // 窗口外（含过期未覆盖的旧槽与未来时钟偏移）
		}
		out.Buckets[idx].Sent += b.sent
		out.Buckets[idx].Retried += b.retried
		out.Buckets[idx].Dead += b.dead
		out.Totals.Sent += b.sent
		out.Totals.Retried += b.retried
		out.Totals.Dead += b.dead
		out.Totals.Suppressed += b.suppressed
		latSumMs += b.latSumMs
		latCount += b.latCount
		for ch, c := range b.channels {
			t := chanTotals[ch]
			if t == nil {
				t = &seriesChanCounters{}
				chanTotals[ch] = t
			}
			t.sent += c.sent
			t.retried += c.retried
			t.dead += c.dead
			t.suppressed += c.suppressed
			t.latSumMs += c.latSumMs
			t.latCount += c.latCount
		}
	}

	if d := out.Totals.Sent + out.Totals.Dead; d > 0 {
		out.SuccessRate = float64(out.Totals.Sent) / float64(d)
	}
	if latCount > 0 {
		out.AvgLatencyMs = latSumMs / float64(latCount)
	}
	// throughput_per_min = 窗口内发送数 / 窗口分钟数（窗口 = 60 个输出桶）。
	if mins := dur.Minutes(); mins > 0 {
		out.ThroughputPerMin = float64(out.Totals.Sent) / mins
	}

	for ch, c := range chanTotals {
		row := SummaryChannel{ChannelID: ch, Sent: c.sent, Dead: c.dead}
		if d := c.sent + c.dead; d > 0 {
			row.SuccessRate = float64(c.sent) / float64(d)
		}
		if c.latCount > 0 {
			row.AvgLatencyMs = c.latSumMs / float64(c.latCount)
		}
		out.Channels = append(out.Channels, row)
	}
	sort.Slice(out.Channels, func(i, j int) bool {
		if out.Channels[i].Sent != out.Channels[j].Sent {
			return out.Channels[i].Sent > out.Channels[j].Sent
		}
		return out.Channels[i].ChannelID < out.Channels[j].ChannelID
	})
	return out, nil
}

// parseWindow 解析窗口参数："" → 24h（缺省），"1h"/"24h"/"7d" 精确匹配。
func parseWindow(window string) (time.Duration, string, error) {
	switch window {
	case "":
		return 24 * time.Hour, "24h", nil
	case "30m":
		return 30 * time.Minute, "30m", nil
	case "1h":
		return time.Hour, "1h", nil
	case "24h":
		return 24 * time.Hour, "24h", nil
	case "7d":
		return 7 * 24 * time.Hour, "7d", nil
	}
	return 0, "", fmt.Errorf("obs: 非法 window %q（可选 1h/24h/7d）", window)
}

// ---------------------------------------------------------------------------
// 重启回填（Rehydrate）
// ---------------------------------------------------------------------------

// RehydrateBucket 是回填的一个 60s 时间桶（T = 桶起点 Unix 秒），
// 与 store.TimelineBucket 逐字段对应（由 main 侧转换拷贝）。
type RehydrateBucket struct {
	T                               int64
	Sent, Retried, Dead, Suppressed int
	LatSumMs                        float64
}

// RehydrateChannel 是回填窗口内的渠道聚合行，与 store.TimelineChannel 逐字段对应。
// 无时间戳：渠道维度是回填窗口级聚合（GROUP BY channel_id, provider_id）。
type RehydrateChannel struct {
	ChannelID, ProviderID           string
	Sent, Retried, Dead, Suppressed int
	LatSumMs                        float64
}

// Rehydrate 在启动时把持久化投递记录回填进时序环（重启归零的逆操作），
// 数据源是 store.DeliveryTimeline（近似口径见其契约注释）。合并语义：
//
//   - buckets 按 T 升序归入 60s 桶：同分钟累加；环槽被更晚分钟复用时整桶重置
//     （与 record() 的环复用规则一致）。每个事件计一次 latCount
//     （Sent+Retried+Dead+Suppressed），avg_latency_ms 保持"总耗时/事件数"口径；
//     suppressed 行耗时不可还原，LatSumMs 记 0（会略拉低平均耗时）。
//
//   - chans 是窗口级聚合（无 T），无法直接还原到分钟桶：按 (channel_id,
//     provider_id) 稳定排序后逐桶分摊 —— 每类计数（sent/retried/dead/suppressed）
//     共享桶容量（Σ渠道 == 桶计数，任意汇总窗口内与 live 落账同口径）；
//     单渠道时分摊与逐事件落账完全一致，多渠道时仅"事件在时间上的先后"是近似。
//     LatSumMs 按分摊事件数占比切分（窗口合计精确）。容量之外的溢出丢弃
//     （正常数据两视图同源不会溢出）。渠道键与 record() 一致只用 channel_id。
//
//   - 空 channel_id 不计渠道维度（与 record() 一致）。
//
// 调用方应在启动早期、无并发落账（DeliveryAttempt）时调一次；与 live 落账
// 并发交错会破坏环槽复用判定。并发安全（内部加锁）。
func (s *Series) Rehydrate(buckets []RehydrateBucket, chans []RehydrateChannel) {
	if len(buckets) == 0 && len(chans) == 0 {
		return
	}

	// 时间序填充（同槽同分钟累加，更晚分钟整桶重置）。
	bs := append([]RehydrateBucket(nil), buckets...)
	sort.Slice(bs, func(i, j int) bool { return bs[i].T < bs[j].T })

	s.mu.Lock()
	defer s.mu.Unlock()

	// dst 是回填桶在环上的落点：cap 为桶容量（=桶计数），placed 为渠道已分摊数。
	type dst struct {
		b      *seriesBucket
		minute int64
		cap    [4]int // sent/retried/dead/suppressed
		placed [4]int
	}
	var slots []*dst
	for _, rb := range bs {
		minute := rb.T / seriesBucketSec
		slot := minute % seriesRingBuckets
		if slot < 0 {
			slot += seriesRingBuckets
		}
		b := s.buckets[slot]
		if b == nil {
			b = &seriesBucket{minute: minute}
			s.buckets[slot] = b
		}
		if b.minute != minute {
			*b = seriesBucket{minute: minute} // 环槽被更晚的分钟复用 → 整桶重置
		}
		b.sent += rb.Sent
		b.retried += rb.Retried
		b.dead += rb.Dead
		b.suppressed += rb.Suppressed
		b.latSumMs += rb.LatSumMs
		b.latCount += rb.Sent + rb.Retried + rb.Dead + rb.Suppressed
		slots = append(slots, &dst{
			b:      b,
			minute: minute,
			cap:    [4]int{rb.Sent, rb.Retried, rb.Dead, rb.Suppressed},
		})
	}

	if len(chans) == 0 {
		return
	}
	cs := append([]RehydrateChannel(nil), chans...)
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].ChannelID != cs[j].ChannelID {
			return cs[i].ChannelID < cs[j].ChannelID
		}
		return cs[i].ProviderID < cs[j].ProviderID
	})

	chanCounter := func(b *seriesBucket, channelID string) *seriesChanCounters {
		if b.channels == nil {
			b.channels = make(map[string]*seriesChanCounters)
		}
		c := b.channels[channelID]
		if c == nil {
			c = &seriesChanCounters{}
			b.channels[channelID] = c
		}
		return c
	}

	for _, rc := range cs {
		if rc.ChannelID == "" {
			continue // 与 record() 一致：空渠道不计渠道维度
		}
		mine := make([]int, len(slots)) // 本渠道在各桶的分摊事件数（latSumMs 切分权重）
		for k, n := range [4]int{rc.Sent, rc.Retried, rc.Dead, rc.Suppressed} {
			for i, sl := range slots {
				if n == 0 {
					break
				}
				if sl.b.minute != sl.minute {
					continue // 桶被更晚分钟复用重置，容量作废
				}
				room := sl.cap[k] - sl.placed[k]
				if room <= 0 {
					continue
				}
				take := n
				if take > room {
					take = room
				}
				sl.placed[k] += take
				n -= take
				mine[i] += take
				c := chanCounter(sl.b, rc.ChannelID)
				switch k {
				case 0:
					c.sent += take
				case 1:
					c.retried += take
				case 2:
					c.dead += take
				default:
					c.suppressed += take
				}
				c.latCount += take
			}
		}
		// LatSumMs 按本渠道分摊事件数占比切分（窗口合计精确；浮点余数并给最后一个桶）。
		if rc.LatSumMs != 0 {
			total := 0
			for _, n := range mine {
				total += n
			}
			if total > 0 {
				last, acc := -1, 0.0
				for i, sl := range slots {
					if mine[i] == 0 {
						continue
					}
					last = i
					part := rc.LatSumMs * float64(mine[i]) / float64(total)
					acc += part
					chanCounter(sl.b, rc.ChannelID).latSumMs += part
				}
				if last >= 0 {
					chanCounter(slots[last].b, rc.ChannelID).latSumMs += rc.LatSumMs - acc
				}
			}
		}
	}
}
