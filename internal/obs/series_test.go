package obs

import (
	"math"
	"reflect"
	"testing"
	"time"
)

// fixedClock 让 Series 的时间可控（包内测试注入 s.now）。
func fixedClock(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

// 汇总结构断言助手：对浮点做容差比较。
func almostEqual(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestSeriesSummaryEmptyWindow(t *testing.T) {
	s := NewSeries(nil)
	s.now = fixedClock(time.Unix(1_700_000_000, 0))

	for _, tc := range []struct{ in, want string }{
		{"1h", "1h"}, {"24h", "24h"}, {"7d", "7d"}, {"", "24h"},
	} {
		got, err := s.Summary(tc.in)
		if err != nil {
			t.Fatalf("Summary(%q): %v", tc.in, err)
		}
		if got.Window != tc.want {
			t.Errorf("Summary(%q).Window = %q, want %q", tc.in, got.Window, tc.want)
		}
		if got.Totals != (SummaryTotals{}) {
			t.Errorf("Summary(%q).Totals = %+v, want 全零", tc.in, got.Totals)
		}
		if got.SuccessRate != 0 || got.AvgLatencyMs != 0 {
			t.Errorf("Summary(%q) 空窗口比率应为 0: rate=%v lat=%v", tc.in, got.SuccessRate, got.AvgLatencyMs)
		}
		if len(got.Buckets) != summaryBuckets {
			t.Fatalf("Summary(%q).Buckets = %d, want %d", tc.in, len(got.Buckets), summaryBuckets)
		}
		for i, b := range got.Buckets {
			if b != (SummaryBucket{T: b.T}) {
				t.Fatalf("Summary(%q).Buckets[%d] = %+v, want 计数全零", tc.in, i, b)
			}
		}
		if len(got.Channels) != 0 {
			t.Errorf("Summary(%q).Channels = %+v, want 空", tc.in, got.Channels)
		}
	}

	if _, err := s.Summary("6h"); err == nil {
		t.Error("Summary(\"6h\") 应报错（仅支持 1h/24h/7d）")
	}
}

func TestSeriesTotalsChannelsLatency(t *testing.T) {
	s := NewSeries(nil)
	now := time.Unix(1_700_000_060, 0) // 分钟对齐，桶起点可预测
	s.now = fixedClock(now)

	s.DeliveryAttempt("ch1", "p1", OutcomeOK, 100*time.Millisecond)
	s.DeliveryAttempt("ch1", "p1", OutcomeOK, 200*time.Millisecond)
	s.DeliveryAttempt("ch1", "p1", OutcomeDead, 50*time.Millisecond)
	s.DeliveryAttempt("ch2", "p2", OutcomeRetry, 10*time.Millisecond)
	s.DeliveryAttempt("ch2", "p2", OutcomeSuppressed, 5*time.Millisecond)
	s.StrategySuppressed("r1", "dedup") // 入队期抑制不计入时序

	got, err := s.Summary("1h")
	if err != nil {
		t.Fatal(err)
	}
	want := SummaryTotals{Sent: 2, Retried: 1, Dead: 1, Suppressed: 1}
	if got.Totals != want {
		t.Errorf("Totals = %+v, want %+v", got.Totals, want)
	}
	if !almostEqual(got.SuccessRate, 2.0/3.0) {
		t.Errorf("SuccessRate = %v, want %v", got.SuccessRate, 2.0/3.0)
	}
	// (100+200+50+10+5)/5 = 73ms
	if !almostEqual(got.AvgLatencyMs, 73.0) {
		t.Errorf("AvgLatencyMs = %v, want 73", got.AvgLatencyMs)
	}

	if len(got.Channels) != 2 {
		t.Fatalf("Channels = %+v, want 2 行", got.Channels)
	}
	c1, c2 := got.Channels[0], got.Channels[1] // sent 降序：ch1 在前
	if c1.ChannelID != "ch1" || c2.ChannelID != "ch2" {
		t.Errorf("渠道排序错误: %+v", got.Channels)
	}
	if c1.Sent != 2 || c1.Dead != 1 || !almostEqual(c1.SuccessRate, 2.0/3.0) {
		t.Errorf("ch1 行 = %+v", c1)
	}
	if !almostEqual(c1.AvgLatencyMs, 350.0/3.0) {
		t.Errorf("ch1 AvgLatencyMs = %v, want %v", c1.AvgLatencyMs, 350.0/3.0)
	}
	if c2.Sent != 0 || c2.Dead != 0 || c2.SuccessRate != 0 || !almostEqual(c2.AvgLatencyMs, 7.5) {
		t.Errorf("ch2 行 = %+v", c2)
	}

	// 桶级：全部事件落在当前分钟桶
	cur := now.Unix() / seriesBucketSec * seriesBucketSec
	var sum SummaryBucket
	for _, b := range got.Buckets {
		sum.Sent += b.Sent
		sum.Retried += b.Retried
		sum.Dead += b.Dead
		if b.T == cur && (b.Sent != 2 || b.Retried != 1 || b.Dead != 1) {
			t.Errorf("当前分钟桶 = %+v, want sent=2 retried=1 dead=1", b)
		}
	}
	if sum.Sent != 2 || sum.Retried != 1 || sum.Dead != 1 {
		t.Errorf("桶合计 = %+v, want sent=2 retried=1 dead=1", sum)
	}
	if got.Buckets[summaryBuckets-1].T != cur {
		t.Errorf("末桶 T = %d, want %d（窗口以当前分钟收尾）", got.Buckets[summaryBuckets-1].T, cur)
	}
}

func TestSeriesCrossBucketResample(t *testing.T) {
	s := NewSeries(nil)
	// 24h 窗口 → 输出桶宽 1440s；取时刻落在 slot 1000 内 300s 处。
	base := time.Unix(1440*1000+300, 0)

	s.now = fixedClock(base)
	s.DeliveryAttempt("c", "p", OutcomeOK, time.Millisecond) // slot 1000
	s.now = fixedClock(base.Add(-60 * time.Second))
	s.DeliveryAttempt("c", "p", OutcomeOK, time.Millisecond) // slot 1000（另一原始分钟桶）
	s.now = fixedClock(base.Add(-120 * time.Second))
	s.DeliveryAttempt("c", "p", OutcomeOK, time.Millisecond) // slot 1000
	s.now = fixedClock(base.Add(-2000 * time.Second))
	s.DeliveryAttempt("c", "p", OutcomeDead, time.Millisecond) // slot 998
	s.now = fixedClock(base)                                   // 回到观测时刻汇总

	got, err := s.Summary("24h")
	if err != nil {
		t.Fatal(err)
	}
	if got.Totals.Sent != 3 || got.Totals.Dead != 1 {
		t.Fatalf("Totals = %+v, want sent=3 dead=1", got.Totals)
	}
	byT := map[int64]SummaryBucket{}
	for _, b := range got.Buckets {
		byT[b.T] = b
	}
	if b := byT[1440*1000]; b.Sent != 3 || b.Dead != 0 {
		t.Errorf("slot 1000 桶 = %+v, want sent=3（3 个原始分钟聚合）", b)
	}
	if b := byT[1440*998]; b.Sent != 0 || b.Dead != 1 {
		t.Errorf("slot 998 桶 = %+v, want dead=1", b)
	}
}

func TestSeriesRetentionEviction(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)

	t.Run("窗口淘汰 7 天外事件", func(t *testing.T) {
		s := NewSeries(nil)
		s.now = fixedClock(t0.Add(-8 * 24 * time.Hour))
		s.DeliveryAttempt("c", "p", OutcomeOK, time.Millisecond) // 8 天前
		s.now = fixedClock(t0.Add(-2 * 24 * time.Hour))
		s.DeliveryAttempt("c", "p", OutcomeOK, time.Millisecond) // 2 天前
		s.now = fixedClock(t0)

		got, err := s.Summary("7d")
		if err != nil {
			t.Fatal(err)
		}
		if got.Totals.Sent != 1 {
			t.Errorf("Totals.Sent = %d, want 1（8 天前事件被 7d 窗口淘汰）", got.Totals.Sent)
		}
	})

	t.Run("环槽复用淘汰旧数据", func(t *testing.T) {
		s := NewSeries(nil)
		s.now = fixedClock(t0)
		for i := 0; i < 3; i++ {
			s.DeliveryAttempt("c", "p", OutcomeOK, time.Millisecond)
		}
		// 整 7 天后同一环槽被复用：旧的 3 条必须整桶重置。
		s.now = fixedClock(t0.Add(7 * 24 * time.Hour))
		s.DeliveryAttempt("c", "p", OutcomeOK, time.Millisecond)

		got, err := s.Summary("7d")
		if err != nil {
			t.Fatal(err)
		}
		if got.Totals.Sent != 1 {
			t.Errorf("Totals.Sent = %d, want 1（环槽复用后旧桶应重置）", got.Totals.Sent)
		}
	})
}

// recMetrics 记录透传调用。
type recMetrics struct{ calls []string }

func (r *recMetrics) NotifyReceived(string) { r.calls = append(r.calls, "notify") }
func (r *recMetrics) DeliveryAttempt(string, string, DeliveryOutcome, time.Duration) {
	r.calls = append(r.calls, "attempt")
}
func (r *recMetrics) RateLimited(string)                       { r.calls = append(r.calls, "limited") }
func (r *recMetrics) BreakerTransition(string, string, string) { r.calls = append(r.calls, "breaker") }
func (r *recMetrics) StrategySuppressed(string, string)        { r.calls = append(r.calls, "suppressed") }

func TestSeriesPassthrough(t *testing.T) {
	rec := &recMetrics{}
	s := NewSeries(rec)
	s.now = fixedClock(time.Unix(1_700_000_000, 0))

	s.NotifyReceived("r")
	s.RateLimited("c")
	s.BreakerTransition("c", "closed", "open")
	s.StrategySuppressed("r", "dedup")
	s.DeliveryAttempt("c", "p", OutcomeOK, time.Millisecond)

	if len(rec.calls) != 5 {
		t.Errorf("透传调用 = %v, want 5 次", rec.calls)
	}
	// 只有 DeliveryAttempt 进时序
	got, _ := s.Summary("1h")
	if got.Totals.Sent != 1 || got.Totals.Retried != 0 {
		t.Errorf("Totals = %+v, want 仅 sent=1", got.Totals)
	}
}

// TestSeriesThroughputAndPerfFields 验证性能指标新字段：
// throughput_per_min = 窗口内发送数 / 窗口分钟数；队列字段由 API 层装配（Series 默认 0）；
// JSON 形状只增字段（queue_depth / oldest_pending_seconds / throughput_per_min）。
func TestSeriesThroughputAndPerfFields(t *testing.T) {
	s := NewSeries(nil)
	s.now = fixedClock(time.Unix(1_700_000_060, 0))

	for i := 0; i < 4; i++ {
		s.DeliveryAttempt("ch1", "p1", OutcomeOK, time.Millisecond)
	}

	// 1h = 60 分钟 → 4/60；24h = 1440 分钟 → 4/1440。
	got, err := s.Summary("1h")
	if err != nil {
		t.Fatal(err)
	}
	if !almostEqual(got.ThroughputPerMin, 4.0/60.0) {
		t.Errorf("ThroughputPerMin(1h) = %v, want %v", got.ThroughputPerMin, 4.0/60.0)
	}
	got24, err := s.Summary("24h")
	if err != nil {
		t.Fatal(err)
	}
	if !almostEqual(got24.ThroughputPerMin, 4.0/1440.0) {
		t.Errorf("ThroughputPerMin(24h) = %v, want %v", got24.ThroughputPerMin, 4.0/1440.0)
	}

	// 队列字段 Series 不查库 → 零值（API 层经 store.QueueDepth 装配）。
	if got.QueueDepth != 0 || got.OldestPendingSeconds != 0 {
		t.Errorf("队列字段应为零值, got depth=%d age=%d", got.QueueDepth, got.OldestPendingSeconds)
	}

	// 空窗口吞吐为 0。
	empty := NewSeries(nil)
	empty.now = fixedClock(time.Unix(1_700_000_060, 0))
	got0, _ := empty.Summary("1h")
	if got0.ThroughputPerMin != 0 {
		t.Errorf("空窗口 ThroughputPerMin = %v, want 0", got0.ThroughputPerMin)
	}
}

// —— Rehydrate（重启回填）——

// rehydrateScenario 是一组构造一致的回填数据与等价 live 落账事件
// （渠道聚合 = 各桶事件的窗口合计；耗时全部为整毫秒）：
//
//	m1（2 分钟前）：ch1 ok 100ms、ch1 ok 200ms、ch2 dead 50ms
//	m2（1 分钟前）：ch2 retry 10ms、ch2 suppressed 0ms
func rehydrateScenario(now time.Time) (
	buckets []RehydrateBucket, chans []RehydrateChannel, events []struct {
		at      time.Time
		ch      string
		prov    string
		outcome DeliveryOutcome
		dur     time.Duration
	},
) {
	m1, m2 := now.Add(-2*time.Minute), now.Add(-time.Minute)
	buckets = []RehydrateBucket{
		{T: m1.Unix(), Sent: 2, Dead: 1, LatSumMs: 350},
		{T: m2.Unix(), Retried: 1, Suppressed: 1, LatSumMs: 10},
	}
	chans = []RehydrateChannel{
		{ChannelID: "ch1", ProviderID: "p1", Sent: 2, LatSumMs: 300},
		{ChannelID: "ch2", ProviderID: "p2", Retried: 1, Dead: 1, Suppressed: 1, LatSumMs: 60},
	}
	ev := []struct {
		at      time.Time
		ch      string
		prov    string
		outcome DeliveryOutcome
		dur     time.Duration
	}{
		{m1.Add(30 * time.Second), "ch1", "p1", OutcomeOK, 100 * time.Millisecond},
		{m1.Add(31 * time.Second), "ch1", "p1", OutcomeOK, 200 * time.Millisecond},
		{m1.Add(32 * time.Second), "ch2", "p2", OutcomeDead, 50 * time.Millisecond},
		{m2.Add(30 * time.Second), "ch2", "p2", OutcomeRetry, 10 * time.Millisecond},
		{m2.Add(31 * time.Second), "ch2", "p2", OutcomeSuppressed, 0},
	}
	return buckets, chans, ev
}

// TestSeriesRehydrateSummary 回填后 Summary("1h") totals/buckets/channels 与构造一致。
func TestSeriesRehydrateSummary(t *testing.T) {
	s := NewSeries(nil)
	now := time.Unix(1_700_000_040, 0) // 分钟对齐基准（m1/m2 亦对齐）
	s.now = fixedClock(now)
	m1, m2 := now.Add(-2*time.Minute), now.Add(-time.Minute)

	buckets, chans, _ := rehydrateScenario(now)
	s.Rehydrate(buckets, chans)

	got, err := s.Summary("1h")
	if err != nil {
		t.Fatal(err)
	}
	if want := (SummaryTotals{Sent: 2, Retried: 1, Dead: 1, Suppressed: 1}); got.Totals != want {
		t.Errorf("Totals = %+v, want %+v", got.Totals, want)
	}
	if !almostEqual(got.SuccessRate, 2.0/3.0) {
		t.Errorf("SuccessRate = %v, want %v", got.SuccessRate, 2.0/3.0)
	}
	if !almostEqual(got.AvgLatencyMs, 360.0/5.0) { // (350+10)/5 事件
		t.Errorf("AvgLatencyMs = %v, want %v", got.AvgLatencyMs, 360.0/5.0)
	}

	byT := map[int64]SummaryBucket{}
	var sum SummaryBucket
	for _, b := range got.Buckets {
		byT[b.T] = b
		sum.Sent += b.Sent
		sum.Retried += b.Retried
		sum.Dead += b.Dead
	}
	if b := byT[m1.Unix()]; b != (SummaryBucket{T: m1.Unix(), Sent: 2, Dead: 1}) {
		t.Errorf("m1 桶 = %+v, want sent=2 dead=1", b)
	}
	if b := byT[m2.Unix()]; b != (SummaryBucket{T: m2.Unix(), Retried: 1}) {
		t.Errorf("m2 桶 = %+v, want retried=1", b)
	}
	if sum != (SummaryBucket{Sent: 2, Retried: 1, Dead: 1}) {
		t.Errorf("桶合计 = %+v, want 与 Totals 一致", sum)
	}

	// 渠道行与构造一致（sent 降序：ch1 在前）。
	wantCh := []SummaryChannel{
		{ChannelID: "ch1", Sent: 2, SuccessRate: 1, AvgLatencyMs: 150},
		{ChannelID: "ch2", Dead: 1, AvgLatencyMs: 20},
	}
	if len(got.Channels) != 2 || got.Channels[0] != wantCh[0] || got.Channels[1] != wantCh[1] {
		t.Errorf("Channels = %+v, want %+v", got.Channels, wantCh)
	}
}

// TestSeriesRehydrateMatchesLiveRecord 同一事件两种来源计数相同：
// live record 逐事件落账 与 Rehydrate(同口径桶+渠道聚合) 的 Summary("1h") 全等。
func TestSeriesRehydrateMatchesLiveRecord(t *testing.T) {
	now := time.Unix(1_700_000_040, 0)
	buckets, chans, events := rehydrateScenario(now)

	live := NewSeries(nil)
	for _, e := range events {
		live.now = fixedClock(e.at)
		live.DeliveryAttempt(e.ch, e.prov, e.outcome, e.dur)
	}

	rehy := NewSeries(nil)
	rehy.Rehydrate(buckets, chans)

	live.now = fixedClock(now)
	rehy.now = fixedClock(now)
	g1, err := live.Summary("1h")
	if err != nil {
		t.Fatal(err)
	}
	g2, err := rehy.Summary("1h")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g1, g2) {
		t.Errorf("live 与回填 Summary 不一致:\nlive=%+v\nrehy=%+v", g1, g2)
	}
}

// TestSeriesRehydrateAccumulate 回填按时间序填充/累加：同分钟叠加而非覆盖；
// 渠道聚合分摊后窗口行与构造一致。
func TestSeriesRehydrateAccumulate(t *testing.T) {
	s := NewSeries(nil)
	now := time.Unix(1_700_000_040, 0)
	m1 := now.Add(-2 * time.Minute)
	s.now = fixedClock(now)

	// 同一分钟两次回填：累加（1 sent + 2 sent/1 dead）。
	s.Rehydrate([]RehydrateBucket{{T: m1.Unix(), Sent: 1, LatSumMs: 10}}, nil)
	s.Rehydrate([]RehydrateBucket{{T: m1.Unix(), Sent: 2, Dead: 1, LatSumMs: 30}}, nil)
	// 多渠道窗口聚合分摊进当前桶。
	s.Rehydrate(
		[]RehydrateBucket{{T: now.Unix(), Retried: 2, Suppressed: 1, LatSumMs: 5}},
		[]RehydrateChannel{
			{ChannelID: "xa", ProviderID: "p", Retried: 1, LatSumMs: 4},
			{ChannelID: "xb", ProviderID: "p", Retried: 1, Suppressed: 1, LatSumMs: 1},
		},
	)

	got, err := s.Summary("1h")
	if err != nil {
		t.Fatal(err)
	}
	if want := (SummaryTotals{Sent: 3, Retried: 2, Dead: 1, Suppressed: 1}); got.Totals != want {
		t.Errorf("Totals = %+v, want %+v", got.Totals, want)
	}
	if !almostEqual(got.AvgLatencyMs, 45.0/7.0) {
		t.Errorf("AvgLatencyMs = %v, want %v", got.AvgLatencyMs, 45.0/7.0)
	}
	byT := map[int64]SummaryBucket{}
	for _, b := range got.Buckets {
		byT[b.T] = b
	}
	if b := byT[m1.Unix()]; b != (SummaryBucket{T: m1.Unix(), Sent: 3, Dead: 1}) {
		t.Errorf("m1 桶 = %+v, want 累加 sent=3 dead=1", b)
	}
	// 渠道行 = 构造的窗口聚合（同 sent=0 按 channel_id 升序）。
	wantCh := []SummaryChannel{
		{ChannelID: "xa", AvgLatencyMs: 4},
		{ChannelID: "xb", AvgLatencyMs: 0.5},
	}
	if len(got.Channels) != 2 || got.Channels[0] != wantCh[0] || got.Channels[1] != wantCh[1] {
		t.Errorf("Channels = %+v, want %+v", got.Channels, wantCh)
	}
}
