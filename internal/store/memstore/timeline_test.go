package memstore

import (
	"context"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// tlSeed 构造 DeliveryTimeline 回填场景（基准分钟起点 m0）：
//   - ob-ok   （ch-a/p1，succeeded，attempts=2）：第 1 次失败重试 + 第 2 次成功；
//   - ob-retry（ch-b/p2，pending，attempts=2）：两次中间失败（仍重试中）；
//   - ob-dead （ch-a/p1，dead，attempts=3）：两次中间失败 + 末次失败死信；
//   - ob-sup  （ch-b/p2，suppressed，attempts=0）：无尝试行，按 updated_at 入桶。
//
// 尝试时间戳故意不落在分钟边界，验证 60s 取整（桶 T = 分钟起点）。
// 耗时（finished-started）分别为：ob-ok 2000+3000、ob-retry 3000+3000、
// ob-dead 1000×3。
func tlSeed(t *testing.T, m *MemStore, m0 time.Time) {
	t.Helper()
	ctx := context.Background()
	mk := func(id, channelID, providerID, status string, attempts int, updatedAt time.Time) store.OutboxRecord {
		return store.OutboxRecord{
			ID: id, MessageID: "msg_tl", ChannelID: channelID, ProviderID: providerID,
			PluginVersion: "1.0.0", ConfigSnapshot: []byte(`{}`), Target: "u:1",
			Status: status, Attempts: attempts, MaxAttempts: 5,
			NextAttemptAt: m0, CreatedAt: m0, UpdatedAt: updatedAt,
		}
	}
	msg := mkMsg("msg_tl", "route_tl", "", core.MessageStatusQueued)
	msg.CreatedAt, msg.UpdatedAt = m0, m0
	outs := []store.OutboxRecord{
		mk("ob-ok", "ch-a", "p1", core.OutboxStatusSucceeded, 2, m0.Add(33*time.Second)),
		mk("ob-retry", "ch-b", "p2", core.OutboxStatusPending, 2, m0.Add(71*time.Second)),
		mk("ob-dead", "ch-a", "p1", core.OutboxStatusDead, 3, m0.Add(90*time.Second)),
		mk("ob-sup", "ch-b", "p2", core.OutboxStatusSuppressed, 0, m0.Add(135*time.Second)),
	}
	if _, err := m.Enqueue(ctx, msg, outs); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	attempts := []store.AttemptRecord{
		// ob-ok：第 1 次失败（重试），第 2 次成功。
		{ID: "att-1", OutboxID: "ob-ok", Attempt: 1, StartedAt: m0.Add(10 * time.Second), FinishedAt: m0.Add(12 * time.Second)},
		{ID: "att-2", OutboxID: "ob-ok", Attempt: 2, StartedAt: m0.Add(30 * time.Second), FinishedAt: m0.Add(33 * time.Second), OK: true},
		// ob-retry：两次中间失败（status 仍 pending → 全部 retried）。
		{ID: "att-3", OutboxID: "ob-retry", Attempt: 1, StartedAt: m0.Add(62 * time.Second), FinishedAt: m0.Add(65 * time.Second)},
		{ID: "att-4", OutboxID: "ob-retry", Attempt: 2, StartedAt: m0.Add(68 * time.Second), FinishedAt: m0.Add(71 * time.Second)},
		// ob-dead：两次中间失败 + 末次失败（attempt=3=attempts → dead）。
		{ID: "att-5", OutboxID: "ob-dead", Attempt: 1, StartedAt: m0.Add(79 * time.Second), FinishedAt: m0.Add(80 * time.Second)},
		{ID: "att-6", OutboxID: "ob-dead", Attempt: 2, StartedAt: m0.Add(84 * time.Second), FinishedAt: m0.Add(85 * time.Second)},
		{ID: "att-7", OutboxID: "ob-dead", Attempt: 3, StartedAt: m0.Add(89 * time.Second), FinishedAt: m0.Add(90 * time.Second)},
	}
	for _, a := range attempts {
		if err := m.InsertAttempt(ctx, a); err != nil {
			t.Fatalf("InsertAttempt(%s): %v", a.ID, err)
		}
	}
}

// tlWantBuckets 是 tlSeed 场景的期望时序桶（T=分钟起点，latSum=毫秒）。
func tlWantBuckets(m0 time.Time) []store.TimelineBucket {
	return []store.TimelineBucket{
		{T: m0.Unix(), Sent: 1, Retried: 1, LatSumMs: 5000},
		{T: m0.Add(time.Minute).Unix(), Retried: 4, Dead: 1, LatSumMs: 9000},
		{T: m0.Add(2 * time.Minute).Unix(), Suppressed: 1},
	}
}

// tlWantChannels 是 tlSeed 场景的期望渠道聚合（channel_id, provider_id 升序）。
func tlWantChannels() []store.TimelineChannel {
	return []store.TimelineChannel{
		{ChannelID: "ch-a", ProviderID: "p1", Sent: 1, Retried: 3, Dead: 1, LatSumMs: 8000},
		{ChannelID: "ch-b", ProviderID: "p2", Retried: 2, Suppressed: 1, LatSumMs: 6000},
	}
}

// tlAssert 逐字段断言两个时序视图一致。
func tlAssert(t *testing.T, gotB, wantB []store.TimelineBucket, gotC, wantC []store.TimelineChannel) {
	t.Helper()
	if len(gotB) != len(wantB) {
		t.Fatalf("桶数 = %d, want %d（got=%+v）", len(gotB), len(wantB), gotB)
	}
	for i := range wantB {
		if gotB[i] != wantB[i] {
			t.Errorf("桶[%d] = %+v, want %+v", i, gotB[i], wantB[i])
		}
	}
	if len(gotC) != len(wantC) {
		t.Fatalf("渠道行数 = %d, want %d（got=%+v）", len(gotC), len(wantC), gotC)
	}
	for i := range wantC {
		if gotC[i] != wantC[i] {
			t.Errorf("渠道[%d] = %+v, want %+v", i, gotC[i], wantC[i])
		}
	}
}

// TestDeliveryTimeline 分类、桶 T 对齐（60s 取整）、latSum、渠道聚合。
func TestDeliveryTimeline(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()
	m0 := time.Unix(1_700_000_040, 0) // 分钟起点基准
	tlSeed(t, m, m0)

	gotB, gotC, err := m.DeliveryTimeline(ctx, m0.Add(-time.Hour))
	if err != nil {
		t.Fatalf("DeliveryTimeline: %v", err)
	}
	tlAssert(t, gotB, tlWantBuckets(m0), gotC, tlWantChannels())

	// 两视图同源：分类计数合计一致。
	var sumB, sumC store.TimelineBucket
	for _, b := range gotB {
		sumB.Sent += b.Sent
		sumB.Retried += b.Retried
		sumB.Dead += b.Dead
		sumB.Suppressed += b.Suppressed
	}
	for _, c := range gotC {
		sumC.Sent += c.Sent
		sumC.Retried += c.Retried
		sumC.Dead += c.Dead
		sumC.Suppressed += c.Suppressed
	}
	if sumB != sumC {
		t.Errorf("桶合计 %+v != 渠道合计 %+v", sumB, sumC)
	}
}

// TestDeliveryTimelineSince 窗口过滤：since 之前的事件不回填。
func TestDeliveryTimelineSince(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()
	m0 := time.Unix(1_700_000_040, 0)
	tlSeed(t, m, m0)

	// since 落在 m0 分钟内：ob-ok 的两次尝试（finished m0+12s / m0+33s）一个出窗一个在窗。
	gotB, gotC, err := m.DeliveryTimeline(ctx, m0.Add(20*time.Second))
	if err != nil {
		t.Fatalf("DeliveryTimeline: %v", err)
	}
	wantB := []store.TimelineBucket{
		{T: m0.Unix(), Sent: 1, LatSumMs: 3000}, // 仅 att-2（成功）
		{T: m0.Add(time.Minute).Unix(), Retried: 4, Dead: 1, LatSumMs: 9000},
		{T: m0.Add(2 * time.Minute).Unix(), Suppressed: 1},
	}
	wantC := []store.TimelineChannel{
		{ChannelID: "ch-a", ProviderID: "p1", Sent: 1, Retried: 2, Dead: 1, LatSumMs: 6000},
		{ChannelID: "ch-b", ProviderID: "p2", Retried: 2, Suppressed: 1, LatSumMs: 6000},
	}
	tlAssert(t, gotB, wantB, gotC, wantC)

	// 空窗口：全量出窗 → 空视图。
	gotB, gotC, err = m.DeliveryTimeline(ctx, m0.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("DeliveryTimeline(未来): %v", err)
	}
	if len(gotB) != 0 || len(gotC) != 0 {
		t.Errorf("未来窗口应为空: buckets=%+v channels=%+v", gotB, gotC)
	}
}
