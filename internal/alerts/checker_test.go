package alerts

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

const (
	testAlertRoute   = "r-alert"
	testAlertChannel = "ch-alert"
)

// fakeProvider 是测试用协议适配器（engine_test 的模式）：注册进 Registry 供
// Enqueuer 展开 outbox 时校验 ProviderID 存在；本包测试不跑 worker，Send 不会被调。
type fakeProvider struct {
	id      string
	version string
}

func (f *fakeProvider) ID() string      { return f.id }
func (f *fakeProvider) Version() string { return f.version }
func (f *fakeProvider) Mode() core.Mode { return core.ModeOutbound }
func (f *fakeProvider) Capabilities() core.Caps {
	return core.Caps{Modes: []core.Mode{core.ModeOutbound}}
}
func (f *fakeProvider) Validate(json.RawMessage) error { return nil }
func (f *fakeProvider) Send(_ context.Context, _ *core.Message, _ json.RawMessage) (*core.SendResult, error) {
	return &core.SendResult{OK: true}, nil
}

// setup 构造：memstore + 假插件 + 渠道 ch-alert + 告警路由 r-alert + 真 Enqueuer + Checker。
// 告警消息经真 Enqueuer 落库，断言时查 memstore.ListMessages。
func setup(t *testing.T) (*memstore.MemStore, *Checker) {
	t.Helper()
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(&fakeProvider{id: "webhook-test", version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.CreateChannel(context.Background(), store.ChannelRecord{
		ID: testAlertChannel, ProviderID: "webhook-test", Name: "告警渠道",
		Config: json.RawMessage(`{"endpoint":"ok"}`), Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRoute(context.Background(), store.RouteRecord{
		ID: testAlertRoute, Name: "告警路由", StrategyJSON: json.RawMessage(`{"type":"fanout"}`),
		ChannelIDs: []string{testAlertChannel}, Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	enq := &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return st, New(st, enq, log)
}

func setSetting(t *testing.T, st store.Store, key, value string) {
	t.Helper()
	if err := st.SetSetting(context.Background(), store.Setting{Key: key, Value: value}); err != nil {
		t.Fatal(err)
	}
}

// enableAlerts 打开告警并显式设定全部阈值/窗口/冷却（测试确定性，不依赖缺省值）。
func enableAlerts(t *testing.T, st store.Store, deadTh, rateTh, windowMin, cooldownMin int) {
	t.Helper()
	setSetting(t, st, "alert_enabled", "true")
	setSetting(t, st, "alert_route_id", testAlertRoute)
	setSetting(t, st, "alert_dead_letter_threshold", strconv.Itoa(deadTh))
	setSetting(t, st, "alert_failure_rate_threshold", strconv.Itoa(rateTh))
	setSetting(t, st, "alert_window_minutes", strconv.Itoa(windowMin))
	setSetting(t, st, "alert_cooldown_minutes", strconv.Itoa(cooldownMin))
}

// seedDeliveries 直接写入 total 条终态投递行（dead 条死信、其余成功），UpdatedAt=at，
// 用于驱动 DeliveryStatsSince 的窗口统计。
func seedDeliveries(t *testing.T, st store.Store, total, dead int, at time.Time) {
	t.Helper()
	msg := store.MessageRecord{
		ID: core.NewID("msg"), AppID: "_", RouteID: "r-seed", Format: "text",
		Payload: map[string]any{"title": "seed"}, Status: core.MessageStatusQueued,
		CreatedAt: at, UpdatedAt: at,
	}
	outs := make([]store.OutboxRecord, 0, total)
	for i := 0; i < total; i++ {
		status := core.OutboxStatusSucceeded
		if i < dead {
			status = core.OutboxStatusDead
		}
		outs = append(outs, store.OutboxRecord{
			ID: core.NewID("out"), ChannelID: testAlertChannel, ProviderID: "webhook-test",
			Status: status, MaxAttempts: 3, CreatedAt: at, UpdatedAt: at,
		})
	}
	if _, err := st.Enqueue(context.Background(), msg, outs); err != nil {
		t.Fatal(err)
	}
}

// alertMessages 返回落到告警路由上的消息（新→旧）。
func alertMessages(t *testing.T, st store.Store) []store.MessageRecord {
	t.Helper()
	msgs, err := st.ListMessages(context.Background(), store.MessageFilter{RouteID: testAlertRoute})
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

func TestEvaluate_未启用不发(t *testing.T) {
	st, c := setup(t)
	setSetting(t, st, "alert_enabled", "false")
	setSetting(t, st, "alert_route_id", testAlertRoute)
	setSetting(t, st, "alert_dead_letter_threshold", "1")
	seedDeliveries(t, st, 5, 5, time.Now()) // 统计远超阈值，但未启用

	if err := c.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 0 {
		t.Fatalf("未启用不应发告警，落库 %d 条", got)
	}
}

func TestEvaluate_无路由不发(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 1, 0, 10, 30)
	setSetting(t, st, "alert_route_id", "") // 空=不发
	seedDeliveries(t, st, 5, 5, time.Now())

	if err := c.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 0 {
		t.Fatalf("无路由不应发告警，落库 %d 条", got)
	}
}

func TestEvaluate_死信阈值触发(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 3, 0, 10, 30) // dead>=3 触发；失败率关
	seedDeliveries(t, st, 5, 5, time.Now())

	if err := c.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	msgs := alertMessages(t, st)
	if len(msgs) != 1 {
		t.Fatalf("应发 1 条告警，落库 %d 条", len(msgs))
	}
	m := msgs[0]
	if m.RouteID != testAlertRoute {
		t.Fatalf("告警路由 = %q，want %q", m.RouteID, testAlertRoute)
	}
	if m.Variables["alert_kind"] != kindDead {
		t.Fatalf("alert_kind = %q，want %q", m.Variables["alert_kind"], kindDead)
	}
	if got := m.Payload["title"]; got != "【herald 告警】死信堆积" {
		t.Fatalf("title = %v", got)
	}
	content, _ := m.Payload["content"].(string)
	if !strings.Contains(content, "窗口 10 分钟：投递 5 条、死信 5 条、失败率 100%") {
		t.Fatalf("content 缺统计摘要: %q", content)
	}
	if !strings.Contains(content, "死信数已达阈值（3 条）") {
		t.Fatalf("content 缺阈值说明: %q", content)
	}
}

func TestEvaluate_失败率触发(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 0, 30, 10, 30) // dead 阈值关；失败率 >=30% 触发
	seedDeliveries(t, st, 10, 3, time.Now())

	if err := c.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	msgs := alertMessages(t, st)
	if len(msgs) != 1 {
		t.Fatalf("应发 1 条告警，落库 %d 条", len(msgs))
	}
	m := msgs[0]
	if m.Variables["alert_kind"] != kindRate {
		t.Fatalf("alert_kind = %q，want %q", m.Variables["alert_kind"], kindRate)
	}
	if got := m.Payload["title"]; got != "【herald 告警】失败率超阈值" {
		t.Fatalf("title = %v", got)
	}
	content, _ := m.Payload["content"].(string)
	if !strings.Contains(content, "投递 10 条、死信 3 条、失败率 30%") {
		t.Fatalf("content 缺统计摘要: %q", content)
	}
	if !strings.Contains(content, "失败率已达阈值（30%）") {
		t.Fatalf("content 缺阈值说明: %q", content)
	}
}

func TestEvaluate_两条件都不满足不发(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 5, 30, 10, 30)
	seedDeliveries(t, st, 100, 2, time.Now()) // dead 2<5，失败率 2%<30%

	if err := c.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 0 {
		t.Fatalf("条件不满足不应发告警，落库 %d 条", got)
	}
}

func TestEvaluate_冷却期内不重发期满重发(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 1, 0, 10, 30)
	seedDeliveries(t, st, 2, 2, time.Now())

	ctx := context.Background()
	if err := c.Evaluate(ctx); err != nil {
		t.Fatalf("Evaluate #1: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 1 {
		t.Fatalf("首轮应发 1 条，got %d", got)
	}

	// 冷却期内：条件依旧满足但不再发。
	if err := c.Evaluate(ctx); err != nil {
		t.Fatalf("Evaluate #2: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 1 {
		t.Fatalf("冷却期内不应重发，got %d 条", got)
	}

	// 冷却期满（把上次发送时刻拨回 31 分钟前，冷却 30 分钟）：恢复发送。
	c.mu.Lock()
	c.cooldown[kindDead] = time.Now().Add(-31 * time.Minute)
	c.mu.Unlock()
	if err := c.Evaluate(ctx); err != nil {
		t.Fatalf("Evaluate #3: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 2 {
		t.Fatalf("冷却期满应重发，got %d 条", got)
	}
}

func TestEvaluate_窗口外死信不计(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 1, 0, 10, 30)                         // 窗口 10 分钟；死信 >=1 触发
	seedDeliveries(t, st, 5, 5, time.Now().Add(-2*time.Hour)) // 窗口外

	if err := c.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 0 {
		t.Fatalf("窗口外死信不应计入，落库 %d 条", got)
	}
}

func TestEvaluate_改阈值即时生效(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 5, 0, 10, 30)
	seedDeliveries(t, st, 4, 4, time.Now()) // dead 4 < 5

	ctx := context.Background()
	if err := c.Evaluate(ctx); err != nil {
		t.Fatalf("Evaluate #1: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 0 {
		t.Fatalf("低于阈值不应发，got %d 条", got)
	}

	setSetting(t, st, "alert_dead_letter_threshold", "3") // 无需重启，下一轮即生效
	if err := c.Evaluate(ctx); err != nil {
		t.Fatalf("Evaluate #2: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 1 {
		t.Fatalf("降阈值后应触发，got %d 条", got)
	}
}

func TestEvaluate_两条件同时触发各发一条(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 5, 30, 10, 30)
	seedDeliveries(t, st, 10, 5, time.Now()) // dead 5>=5 且失败率 50%>=30

	if err := c.Evaluate(context.Background()); err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	msgs := alertMessages(t, st)
	if len(msgs) != 2 {
		t.Fatalf("两个触发原因各发一条，want 2，got %d", len(msgs))
	}
	kinds := map[string]bool{}
	for _, m := range msgs {
		kinds[m.Variables["alert_kind"]] = true
	}
	if !kinds[kindDead] || !kinds[kindRate] {
		t.Fatalf("触发原因应为 dead+rate，got %v", kinds)
	}
}

// panicStore 在指定方法上 panic，用于验证 Evaluate 的 panic 隔离。
type panicStore struct {
	store.Store
	on string // "GetSetting" | "DeliveryStatsSince"
}

func (p *panicStore) GetSetting(ctx context.Context, key string) (*store.Setting, error) {
	if p.on == "GetSetting" {
		panic("boom: GetSetting")
	}
	return p.Store.GetSetting(ctx, key)
}

func (p *panicStore) DeliveryStatsSince(ctx context.Context, since time.Time) (int, int, int, error) {
	if p.on == "DeliveryStatsSince" {
		panic("boom: DeliveryStatsSince")
	}
	return p.Store.DeliveryStatsSince(ctx, since)
}

func TestEvaluate_Panic不逃逸(t *testing.T) {
	for _, on := range []string{"GetSetting", "DeliveryStatsSince"} {
		t.Run(on, func(t *testing.T) {
			st, c := setup(t)
			enableAlerts(t, st, 1, 0, 10, 30)
			seedDeliveries(t, st, 5, 5, time.Now())
			c.st = &panicStore{Store: st, on: on}

			// panic 若逃逸，测试进程直接崩掉。
			err := c.Evaluate(context.Background())
			if err == nil || !strings.Contains(err.Error(), "panic") {
				t.Fatalf("panic 应转为错误返回，got %v", err)
			}
			if got := len(alertMessages(t, st)); got != 0 {
				t.Fatalf("panic 轮不应发告警，got %d 条", got)
			}
		})
	}
}

func TestEvaluate_发送失败不计冷却下轮重试(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 1, 0, 10, 30)
	setSetting(t, st, "alert_route_id", "r-missing") // 告警路由不存在 → Enqueue 失败
	seedDeliveries(t, st, 2, 2, time.Now())

	ctx := context.Background()
	if err := c.Evaluate(ctx); err == nil {
		t.Fatal("发送失败应返回错误")
	}
	if got := len(alertMessages(t, st)); got != 0 {
		t.Fatalf("发送失败不应落库，got %d 条", got)
	}
	c.mu.Lock()
	_, cooled := c.cooldown[kindDead]
	c.mu.Unlock()
	if cooled {
		t.Fatal("发送失败不应计冷却（否则下轮重试被抑制）")
	}

	// 修好路由 → 下一轮立刻补发。
	setSetting(t, st, "alert_route_id", testAlertRoute)
	if err := c.Evaluate(ctx); err != nil {
		t.Fatalf("重试: %v", err)
	}
	if got := len(alertMessages(t, st)); got != 1 {
		t.Fatalf("下一轮应补发，got %d 条", got)
	}
}

func TestRun_启动即评估取消即退出(t *testing.T) {
	st, c := setup(t)
	enableAlerts(t, st, 1, 0, 10, 30)
	seedDeliveries(t, st, 2, 2, time.Now())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(alertMessages(t, st)) >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := len(alertMessages(t, st)); got != 1 {
		t.Fatalf("Run 启动即应评估一轮，got %d 条", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后 Run 应返回")
	}
}
