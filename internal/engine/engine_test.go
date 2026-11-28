package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/state"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// fakeProvider 是测试用协议适配器：按预置函数返回结果。
type fakeProvider struct {
	id      string
	version string
	fn      func(msg *core.Message, cfg json.RawMessage) (*core.SendResult, error)
}

func (f *fakeProvider) ID() string      { return f.id }
func (f *fakeProvider) Version() string { return f.version }
func (f *fakeProvider) Mode() core.Mode { return core.ModeOutbound }
func (f *fakeProvider) Capabilities() core.Caps {
	return core.Caps{Modes: []core.Mode{core.ModeOutbound}}
}
func (f *fakeProvider) Validate(json.RawMessage) error { return nil }
func (f *fakeProvider) Send(_ context.Context, msg *core.Message, cfg json.RawMessage) (*core.SendResult, error) {
	return f.fn(msg, cfg)
}

func testPolicy() engine.RetryPolicy {
	return engine.RetryPolicy{MaxAttempts: 3, BaseBackoff: time.Millisecond, MaxBackoff: 10 * time.Millisecond}
}

// setup 构造：内存存储 + 注册假插件 + 渠道 ch-main（config 含 "endpoint":"ok"）+ 路由 r-main。
func setup(t *testing.T, fn func(*core.Message, json.RawMessage) (*core.SendResult, error)) (*memstore.MemStore, *plugin.Registry, *engine.Enqueuer) {
	t.Helper()
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(&fakeProvider{id: "webhook-test", version: "1.0.0", fn: fn}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.CreateChannel(context.Background(), store.ChannelRecord{
		ID: "ch-main", ProviderID: "webhook-test", Name: "主渠道",
		Config: json.RawMessage(`{"endpoint":"ok"}`), Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRoute(context.Background(), store.RouteRecord{
		ID: "r-main", Name: "主路由", StrategyJSON: json.RawMessage(`{"type":"fanout"}`),
		ChannelIDs: []string{"ch-main"}, Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	return st, reg, &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3}
}

func detail(t *testing.T, st store.Store, msgID string) *store.MessageDetail {
	t.Helper()
	d, err := st.GetMessage(context.Background(), msgID)
	if err != nil {
		t.Fatalf("GetMessage(%s): %v", msgID, err)
	}
	return d
}

func waitStatus(t *testing.T, st store.Store, msgID, want string, timeout time.Duration) *store.MessageDetail {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		d := detail(t, st, msgID)
		if d.Message.Status == want {
			return d
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("消息状态超时：当前 %q，希望 %q", detail(t, st, msgID).Message.Status, want)
	return nil
}

func runWorker(t *testing.T, st store.Store, reg *plugin.Registry) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := &engine.Worker{
		Store: st, Plugins: reg, Policy: testPolicy(),
		Workers: 2, Poll: 5 * time.Millisecond,
		Lease: 2 * time.Second, Timeout: time.Second,
	}
	go func() { _ = w.Run(ctx) }()
}

func TestEnqueue_展开渠道与配置快照(t *testing.T) {
	st, _, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})
	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{
		RouteID: "r-main", Payload: map[string]any{"title": "hi"},
	})
	if err != nil || !res.Created {
		t.Fatalf("Enqueue = %+v, %v", res, err)
	}
	d := detail(t, st, res.MessageID)
	if len(d.Deliveries) != 1 {
		t.Fatalf("应有 1 个投递任务，得到 %d", len(d.Deliveries))
	}
	o := d.Deliveries[0]
	if o.ProviderID != "webhook-test" || o.PluginVersion != "1.0.0" {
		t.Fatalf("快照字段错误: %+v", o)
	}
	if string(o.ConfigSnapshot) != `{"endpoint":"ok"}` {
		t.Fatalf("配置快照错误: %s", o.ConfigSnapshot)
	}
	if o.Status != core.OutboxStatusPending || o.MaxAttempts != 3 {
		t.Fatalf("任务状态错误: %+v", o)
	}
}

func TestEnqueue_幂等键不重复投递(t *testing.T) {
	st, _, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})
	req := engine.EnqueueRequest{RouteID: "r-main", IdempotencyKey: "order-1", Payload: map[string]any{"n": 1}}
	r1, err := enq.Enqueue(context.Background(), req)
	if err != nil || !r1.Created {
		t.Fatalf("第一次: %+v, %v", r1, err)
	}
	r2, err := enq.Enqueue(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Created || r2.MessageID != r1.MessageID {
		t.Fatalf("第二次应返回同一消息: %+v vs %+v", r2, r1)
	}
	if got := len(detail(t, st, r1.MessageID).Deliveries); got != 1 {
		t.Fatalf("幂等命中不应追加投递任务，当前 %d 个", got)
	}
}

func TestEnqueue_校验错误(t *testing.T) {
	_, _, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})
	for i, req := range []engine.EnqueueRequest{
		{RouteID: "r-不存在"},
		{RouteID: ""},
	} {
		if _, err := enq.Enqueue(context.Background(), req); err == nil {
			t.Fatalf("case %d 应报错", i)
		}
	}
}

func TestWorker_成功路径落账(t *testing.T) {
	st, reg, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true, ExternalID: "ext-1"}, nil
	})
	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-main", Payload: map[string]any{"title": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	runWorker(t, st, reg)
	d := waitStatus(t, st, res.MessageID, core.MessageStatusSent, 2*time.Second)
	if d.Deliveries[0].ExternalID != "ext-1" {
		t.Fatalf("external_id 未落账: %+v", d.Deliveries[0])
	}
	if logs := d.Attempts[d.Deliveries[0].ID]; len(logs) != 1 || !logs[0].OK {
		t.Fatalf("尝试审计缺失: %+v", d.Attempts)
	}
}

func TestWorker_可重试失败进死信(t *testing.T) {
	calls := 0
	st, reg, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		calls++
		return &core.SendResult{OK: false, Retryable: true, Error: "HTTP 503"}, nil
	})
	res, _ := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-main", Payload: map[string]any{}})
	runWorker(t, st, reg)
	d := waitStatus(t, st, res.MessageID, core.MessageStatusFailed, 3*time.Second)
	o := d.Deliveries[0]
	if o.Status != core.OutboxStatusDead {
		t.Fatalf("应进死信: %+v", o)
	}
	if calls != 3 {
		t.Fatalf("应恰好尝试 3 次（max_attempts），得到 %d", calls)
	}
	if logs := d.Attempts[o.ID]; len(logs) != 3 {
		t.Fatalf("审计应有 3 条，得到 %d", len(logs))
	}
}

func TestWorker_不可重试立即死信(t *testing.T) {
	st, reg, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: false, Retryable: false, Error: "HTTP 400"}, nil
	})
	res, _ := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-main", Payload: map[string]any{}})
	runWorker(t, st, reg)
	d := waitStatus(t, st, res.MessageID, core.MessageStatusFailed, 2*time.Second)
	if d.Deliveries[0].Attempts != 1 || d.Deliveries[0].Status != core.OutboxStatusDead {
		t.Fatalf("应 1 次即死信: %+v", d.Deliveries[0])
	}
}

func TestWorker_部分成功为partially_sent(t *testing.T) {
	// fake 按 config 分流：endpoint=ok 成功，endpoint=bad 不可重试失败。
	st, reg, enq := setup(t, func(_ *core.Message, cfg json.RawMessage) (*core.SendResult, error) {
		if string(cfg) == `{"endpoint":"bad"}` {
			return &core.SendResult{OK: false, Retryable: false, Error: "x"}, nil
		}
		return &core.SendResult{OK: true}, nil
	})
	now := time.Now()
	if err := st.CreateChannel(context.Background(), store.ChannelRecord{
		ID: "ch-bad", ProviderID: "webhook-test", Name: "坏渠道",
		Config: json.RawMessage(`{"endpoint":"bad"}`), Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRoute(context.Background(), store.RouteRecord{
		ID: "r-main", Name: "主路由", StrategyJSON: json.RawMessage(`{"type":"fanout"}`),
		ChannelIDs: []string{"ch-main", "ch-bad"}, Enabled: true, Version: 2, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	res, _ := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-main", Payload: map[string]any{}})
	runWorker(t, st, reg)
	d := waitStatus(t, st, res.MessageID, core.MessageStatusPartiallySent, 2*time.Second)
	if len(d.Deliveries) != 2 {
		t.Fatalf("应有 2 个投递任务: %+v", d.Deliveries)
	}
}

func TestWorker_Provider返回错误按不可重试处理(t *testing.T) {
	errBoom := errors.New("boom")
	st, reg, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return nil, errBoom
	})
	res, _ := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-main", Payload: map[string]any{}})
	runWorker(t, st, reg)
	d := waitStatus(t, st, res.MessageID, core.MessageStatusFailed, 2*time.Second)
	o := d.Deliveries[0]
	if o.Status != core.OutboxStatusDead || o.Attempts != 1 {
		t.Fatalf("error 应不可重试并立即死信: %+v", o)
	}
}

// ---------------------------------------------------------------------------
// 策略运行时（M3）：假 Gate / 假 Dedup / 假 Metrics 与策略测试
// ---------------------------------------------------------------------------

var (
	_ engine.ChannelGate = (*fakeGate)(nil)
	_ state.DedupStore   = (*fakeDedup)(nil)
	_ obs.Metrics        = (*fakeMetrics)(nil)
)

// fakeGate 是测试用渠道闸：Allow 结果可预置，记录 Configure/Allow/Record 调用。
type fakeGate struct {
	mu         sync.Mutex
	allowFn    func(ch string) bool
	blocked    []string
	configured map[string][2]float64
	breakers   map[string][2]float64 // ConfigureBreaker 记录（failures, cooldown 秒）
	allowCalls []string
	records    []gateRecord
}

type gateRecord struct {
	ch string
	ok bool
}

func newFakeGate() *fakeGate {
	return &fakeGate{
		allowFn:    func(string) bool { return true },
		configured: map[string][2]float64{},
		breakers:   map[string][2]float64{},
	}
}

func (g *fakeGate) Configure(ch string, rate float64, burst int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.configured[ch] = [2]float64{rate, float64(burst)}
}

func (g *fakeGate) ConfigureBreaker(ch string, failures int, cooldown time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.breakers[ch] = [2]float64{float64(failures), cooldown.Seconds()}
}

func (g *fakeGate) Blocked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.blocked...)
}

func (g *fakeGate) Allow(ch string) bool {
	g.mu.Lock()
	g.allowCalls = append(g.allowCalls, ch)
	fn := g.allowFn
	g.mu.Unlock()
	return fn(ch)
}

func (g *fakeGate) Record(ch string, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.records = append(g.records, gateRecord{ch: ch, ok: ok})
}

// fakeDedup 是测试用窗口去重：同键窗口内只放行首条。
type fakeDedup struct {
	mu      sync.Mutex
	entries map[string]dedupEntry
}

type dedupEntry struct {
	msgID string
	until time.Time
}

func newFakeDedup() *fakeDedup {
	return &fakeDedup{entries: map[string]dedupEntry{}}
}

func (d *fakeDedup) ShouldPass(_ context.Context, key string, window time.Duration, messageID string) (bool, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	if e, ok := d.entries[key]; ok && now.Before(e.until) {
		return false, e.msgID, nil
	}
	d.entries[key] = dedupEntry{msgID: messageID, until: now.Add(window)}
	return true, "", nil
}

func (d *fakeDedup) Cleanup(context.Context) error { return nil }

// fakeMetrics 记录指标调用供断言。
type fakeMetrics struct {
	mu         sync.Mutex
	received   []string
	attempts   []metricAttempt
	suppressed [][2]string
	limited    []string
}

type metricAttempt struct {
	ch, prov string
	outcome  obs.DeliveryOutcome
	dur      time.Duration
}

func newFakeMetrics() *fakeMetrics { return &fakeMetrics{} }

func (m *fakeMetrics) NotifyReceived(route string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.received = append(m.received, route)
}

func (m *fakeMetrics) DeliveryAttempt(ch, prov string, outcome obs.DeliveryOutcome, dur time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts = append(m.attempts, metricAttempt{ch: ch, prov: prov, outcome: outcome, dur: dur})
}

func (m *fakeMetrics) RateLimited(ch string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.limited = append(m.limited, ch)
}

func (m *fakeMetrics) BreakerTransition(string, string, string) {}

func (m *fakeMetrics) StrategySuppressed(route, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.suppressed = append(m.suppressed, [2]string{route, reason})
}

// okFn 是恒成功的假发送函数。
func okFn(string, *core.Message, json.RawMessage) (*core.SendResult, error) {
	return &core.SendResult{OK: true}, nil
}

// failFn 是恒不可重试失败的假发送函数。
func failFn(string, *core.Message, json.RawMessage) (*core.SendResult, error) {
	return &core.SendResult{OK: false, Retryable: false, Error: "拒收"}, nil
}

// setupStrategy 构造策略测试环境：每个渠道 config 为
// {"ch":"<id>","rate_per_sec":5,"rate_burst":10}（fakeProvider 按 ch 分流），
// 路由 r-pol 绑定全部渠道并使用给定策略 JSON。
func setupStrategy(t *testing.T, strategyJSON string, channelIDs []string,
	fn func(ch string, msg *core.Message, cfg json.RawMessage) (*core.SendResult, error),
) (*memstore.MemStore, *plugin.Registry, *engine.Enqueuer) {
	t.Helper()
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(&fakeProvider{id: "webhook-test", version: "1.0.0", fn: func(msg *core.Message, cfg json.RawMessage) (*core.SendResult, error) {
		var m map[string]any
		ch := ""
		if err := json.Unmarshal(cfg, &m); err == nil {
			ch, _ = m["ch"].(string)
		}
		return fn(ch, msg, cfg)
	}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, cid := range channelIDs {
		cfg := json.RawMessage(fmt.Sprintf(`{"ch":%q,"rate_per_sec":5,"rate_burst":10}`, cid))
		if err := st.CreateChannel(context.Background(), store.ChannelRecord{
			ID: cid, ProviderID: "webhook-test", Name: cid,
			Config: cfg, Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateRoute(context.Background(), store.RouteRecord{
		ID: "r-pol", Name: "策略路由", StrategyJSON: json.RawMessage(strategyJSON),
		ChannelIDs: channelIDs, Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	return st, reg, &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3}
}

// runWorkerFull 启动带 Gate/Metrics 的 worker 池（并发数可调）。
func runWorkerFull(t *testing.T, st store.Store, reg *plugin.Registry, workers int, gate engine.ChannelGate, m obs.Metrics) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := &engine.Worker{
		Store: st, Plugins: reg, Policy: testPolicy(),
		Workers: workers, Poll: 5 * time.Millisecond,
		Lease: 2 * time.Second, Timeout: time.Second,
		Gate: gate, Metrics: m,
	}
	go func() { _ = w.Run(ctx) }()
}

// deliveryOf 按渠道取投递行。
func deliveryOf(d *store.MessageDetail, ch string) *store.OutboxRecord {
	for i := range d.Deliveries {
		if d.Deliveries[i].ChannelID == ch {
			return &d.Deliveries[i]
		}
	}
	return nil
}

// ① failover：order 成链，seq0 彻底失败 → seq1 激活并成功 → 其余 suppressed，消息 sent。
func TestFailover_Order成链_前序失败激活后续_成功抑制其余(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	st, reg, enq := setupStrategy(t,
		`{"type":"failover","order":["ch-b","ch-a","ch-c"]}`,
		[]string{"ch-a", "ch-b", "ch-c"},
		func(ch string, _ *core.Message, _ json.RawMessage) (*core.SendResult, error) {
			mu.Lock()
			calls[ch]++
			mu.Unlock()
			if ch == "ch-b" { // 链首彻底失败
				return &core.SendResult{OK: false, Retryable: false, Error: "主渠道拒收"}, nil
			}
			return &core.SendResult{OK: true, ExternalID: "ext-" + ch}, nil
		})
	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{"k": 1}})
	if err != nil {
		t.Fatal(err)
	}
	// 入队：按 order 成链，仅 seq=0 pending，其余 waiting。
	d := detail(t, st, res.MessageID)
	for _, want := range []struct {
		ch   string
		seq  int
		stat string
	}{
		{"ch-b", 0, core.OutboxStatusPending},
		{"ch-a", 1, core.OutboxStatusWaiting},
		{"ch-c", 2, core.OutboxStatusWaiting},
	} {
		o := deliveryOf(d, want.ch)
		if o == nil || o.Seq != want.seq || o.Status != want.stat {
			t.Fatalf("渠道 %s 应为 seq=%d/%s，得到 %+v", want.ch, want.seq, want.stat, o)
		}
	}
	runWorkerFull(t, st, reg, 2, nil, nil)
	d = waitStatus(t, st, res.MessageID, core.MessageStatusSent, 3*time.Second)
	if o := deliveryOf(d, "ch-b"); o == nil || o.Status != core.OutboxStatusDead || o.Attempts != 1 {
		t.Fatalf("ch-b 应 1 次死信: %+v", o)
	}
	if o := deliveryOf(d, "ch-a"); o == nil || o.Status != core.OutboxStatusSucceeded || o.ExternalID != "ext-ch-a" {
		t.Fatalf("ch-a 应被激活并成功: %+v", o)
	}
	if o := deliveryOf(d, "ch-c"); o == nil || o.Status != core.OutboxStatusSuppressed || o.Attempts != 0 {
		t.Fatalf("ch-c 应被抑制且未尝试: %+v", o)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls["ch-c"] != 0 {
		t.Fatalf("ch-c 不应被调用，调用次数 %d", calls["ch-c"])
	}
}

// ② failover：链耗尽且全败 → 消息 failed（缺省顺序 = 路由绑定顺序）。
func TestFailover_全链失败消息failed(t *testing.T) {
	st, reg, enq := setupStrategy(t, `{"type":"failover"}`, []string{"ch-a", "ch-b", "ch-c"}, failFn)
	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	runWorkerFull(t, st, reg, 2, nil, nil)
	d := waitStatus(t, st, res.MessageID, core.MessageStatusFailed, 3*time.Second)
	for i, ch := range []string{"ch-a", "ch-b", "ch-c"} {
		o := deliveryOf(d, ch)
		if o == nil || o.Seq != i || o.Status != core.OutboxStatusDead {
			t.Fatalf("渠道 %s 应为 seq=%d 死信，得到 %+v", ch, i, o)
		}
	}
}

// ③ quorum：k=2 三渠道两成 → 第三被 suppressed，消息 sent。
func TestQuorum_达标后剩余抑制消息sent(t *testing.T) {
	// ch-c 的失败必须发生在「库里已有 2 条成功（quorum 达标）」之后：
	// 引擎失败路径以 CountSucceeded 为准，测试同步点必须是库状态而非
	// Provider 返回次数（后者先于落库，-race 下时序不保）。
	var stRef store.Store
	st, reg, enq := setupStrategy(t, `{"type":"quorum","k":2}`, []string{"ch-a", "ch-b", "ch-c"},
		func(ch string, msg *core.Message, _ json.RawMessage) (*core.SendResult, error) {
			if ch == "ch-c" {
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					if n, err := stRef.CountSucceeded(context.Background(), msg.ID); err == nil && n >= 2 {
						break
					}
					time.Sleep(2 * time.Millisecond)
				}
				return &core.SendResult{OK: false, Retryable: false, Error: "late fail"}, nil
			}
			return &core.SendResult{OK: true, ExternalID: "ext-" + ch}, nil
		})
	stRef = st
	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	runWorkerFull(t, st, reg, 3, nil, nil)
	d := waitStatus(t, st, res.MessageID, core.MessageStatusSent, 3*time.Second)
	for _, ch := range []string{"ch-a", "ch-b"} {
		if o := deliveryOf(d, ch); o == nil || o.Status != core.OutboxStatusSucceeded {
			t.Fatalf("%s 应成功: %+v", ch, o)
		}
	}
	if o := deliveryOf(d, "ch-c"); o == nil || o.Status != core.OutboxStatusSuppressed {
		t.Fatalf("ch-c 应被抑制（quorum 已达标）: %+v", o)
	}
}

// ④ quorum 未达标：全败 → failed；有成有死但 < k → partially_sent。
func TestQuorum_未达标failed与partially_sent(t *testing.T) {
	t.Run("全败failed", func(t *testing.T) {
		st, reg, enq := setupStrategy(t, `{"type":"quorum","k":2}`, []string{"ch-a", "ch-b"}, failFn)
		res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		runWorkerFull(t, st, reg, 2, nil, nil)
		d := waitStatus(t, st, res.MessageID, core.MessageStatusFailed, 3*time.Second)
		for _, ch := range []string{"ch-a", "ch-b"} {
			if o := deliveryOf(d, ch); o == nil || o.Status != core.OutboxStatusDead {
				t.Fatalf("%s 应死信: %+v", ch, o)
			}
		}
	})
	t.Run("一成两败partially_sent", func(t *testing.T) {
		st, reg, enq := setupStrategy(t, `{"type":"quorum","k":2}`, []string{"ch-a", "ch-b", "ch-c"},
			func(ch string, _ *core.Message, _ json.RawMessage) (*core.SendResult, error) {
				if ch == "ch-a" {
					return &core.SendResult{OK: true}, nil
				}
				return &core.SendResult{OK: false, Retryable: false, Error: "拒收"}, nil
			})
		res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		runWorkerFull(t, st, reg, 3, nil, nil)
		d := waitStatus(t, st, res.MessageID, core.MessageStatusPartiallySent, 3*time.Second)
		if o := deliveryOf(d, "ch-a"); o == nil || o.Status != core.OutboxStatusSucceeded {
			t.Fatalf("ch-a 应成功: %+v", o)
		}
		for _, ch := range []string{"ch-b", "ch-c"} {
			// k=2 未达标：失败行应死信而不是策略性抑制。
			if o := deliveryOf(d, ch); o == nil || o.Status != core.OutboxStatusDead {
				t.Fatalf("%s 应死信: %+v", ch, o)
			}
		}
	})
}

// ⑤ weighted：注入 Rand=0/50/99 做边界断言（权重 50/50）。
func TestWeighted_注入随机值边界选择(t *testing.T) {
	st, _, enq := setupStrategy(t,
		`{"type":"weighted","weights":{"ch-a":50,"ch-b":50}}`,
		[]string{"ch-a", "ch-b"}, okFn)
	for _, tc := range []struct {
		rnd  int
		want string
	}{
		{0, "ch-a"}, {50, "ch-b"}, {99, "ch-b"},
	} {
		rnd := tc.rnd
		enq.Rand = func() int { return rnd }
		res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{"n": rnd}})
		if err != nil {
			t.Fatal(err)
		}
		d := detail(t, st, res.MessageID)
		if len(d.Deliveries) != 1 {
			t.Fatalf("weighted 应只选 1 个渠道（rnd=%d），得到 %d", rnd, len(d.Deliveries))
		}
		o := d.Deliveries[0]
		if o.ChannelID != tc.want {
			t.Fatalf("rnd=%d 应选 %s，得到 %s", rnd, tc.want, o.ChannelID)
		}
		if o.Seq != 0 || o.Status != core.OutboxStatusPending {
			t.Fatalf("weighted 单渠道应 Seq=0/pending: %+v", o)
		}
		// 策略快照固化到消息上。
		var snap core.Strategy
		if err := json.Unmarshal(d.Message.Policy, &snap); err != nil || snap.Type != core.StrategyWeighted {
			t.Fatalf("策略快照错误: %s (%v)", d.Message.Policy, err)
		}
	}
}

// ⑥ canary：percent=30 的百分比边界（29 走灰度、30 走主渠道）。
func TestCanary_百分比边界(t *testing.T) {
	st, _, enq := setupStrategy(t,
		`{"type":"canary","primary":"ch-a","canary":["ch-b"],"percent":30}`,
		[]string{"ch-a", "ch-b"}, okFn)
	for _, tc := range []struct {
		rnd  int
		want string
	}{
		{0, "ch-b"}, {29, "ch-b"}, {30, "ch-a"}, {99, "ch-a"},
	} {
		rnd := tc.rnd
		enq.Rand = func() int { return rnd }
		res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{"n": rnd}})
		if err != nil {
			t.Fatal(err)
		}
		d := detail(t, st, res.MessageID)
		if len(d.Deliveries) != 1 || d.Deliveries[0].ChannelID != tc.want {
			t.Fatalf("rnd=%d 应选 %s，得到 %+v", rnd, tc.want, d.Deliveries)
		}
	}
}

// ⑦ conditional：按 priority 分流，表达式非法时报错。
func TestConditional_按优先级分流与表达式错误(t *testing.T) {
	st, _, enq := setupStrategy(t,
		`{"type":"conditional","cases":[{"when":"priority == 'urgent'","channels":["ch-a"]},{"when":"payload.severity == 'P1'","channels":["ch-b"]}],"default_channels":["ch-c"]}`,
		[]string{"ch-a", "ch-b", "ch-c"}, okFn)
	for _, tc := range []struct {
		name string
		req  engine.EnqueueRequest
		want string
	}{
		{"urgent走ch-a", engine.EnqueueRequest{RouteID: "r-pol", Priority: core.PriorityUrgent}, "ch-a"},
		{"P1走ch-b", engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{"severity": "P1"}}, "ch-b"},
		{"缺省走ch-c", engine.EnqueueRequest{RouteID: "r-pol"}, "ch-c"},
	} {
		res, err := enq.Enqueue(context.Background(), tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		d := detail(t, st, res.MessageID)
		if len(d.Deliveries) != 1 || d.Deliveries[0].ChannelID != tc.want {
			t.Fatalf("%s 应选 %s，得到 %+v", tc.name, tc.want, d.Deliveries)
		}
	}
	// 表达式语法错误 → 报错（不静默吞掉）。
	_, _, bad := setupStrategy(t,
		`{"type":"conditional","cases":[{"when":"priority ==","channels":["ch-a"]}],"default_channels":["ch-b"]}`,
		[]string{"ch-a", "ch-b"}, okFn)
	if _, err := bad.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol"}); err == nil {
		t.Fatal("非法表达式应报错")
	}
}

// ⑧ dedup：窗口内同键命中返回 Deduped=true、首条 ID 且不新增投递。
func TestDedup_窗口命中返回首条ID不新增投递(t *testing.T) {
	st, _, enq := setupStrategy(t,
		`{"type":"fanout","dedup_window":"5m","dedup_key_expr":"payload.alert_id"}`,
		[]string{"ch-a"}, okFn)
	den := newFakeDedup()
	fm := newFakeMetrics()
	enq.Dedup = den
	enq.Metrics = fm

	r1, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{"alert_id": "A1"}})
	if err != nil || !r1.Created {
		t.Fatalf("首条应创建: %+v, %v", r1, err)
	}
	r2, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{"alert_id": "A1"}})
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Deduped || r2.Created || r2.MessageID != r1.MessageID {
		t.Fatalf("窗口内重复应返回首条 ID 且 Deduped=true: %+v", r2)
	}
	if got := len(detail(t, st, r1.MessageID).Deliveries); got != 1 {
		t.Fatalf("去重命中不应新增投递，当前 %d 个", got)
	}
	// 缺省去重键 = route_id：不同 payload 同路由同样命中。
	now := time.Now()
	if err := st.CreateRoute(context.Background(), store.RouteRecord{
		ID: "r-def", Name: "缺省键路由", StrategyJSON: json.RawMessage(`{"type":"fanout","dedup_window":"5m"}`),
		ChannelIDs: []string{"ch-a"}, Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	r3, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-def", Payload: map[string]any{"n": 1}})
	if err != nil || !r3.Created {
		t.Fatalf("r-def 首条应创建: %+v, %v", r3, err)
	}
	r4, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-def", Payload: map[string]any{"n": 2}})
	if err != nil || !r4.Deduped || r4.MessageID != r3.MessageID {
		t.Fatalf("缺省键（route_id）应命中去重: %+v, %v", r4, err)
	}

	fm.mu.Lock()
	defer fm.mu.Unlock()
	if len(fm.received) == 0 {
		t.Fatalf("NotifyReceived 缺失: %+v", fm.received)
	}
	sup := false
	for _, s := range fm.suppressed {
		if s[0] == "r-pol" && s[1] == "dedup" {
			sup = true
		}
	}
	if !sup {
		t.Fatalf("应记录 StrategySuppressed(dedup): %+v", fm.suppressed)
	}
}

// ⑨ quiet_hours：窗口内入队的投递推迟到窗口结束放行（hold）。
func TestQuietHold_窗口内入队推迟到窗口结束(t *testing.T) {
	now := time.Now()
	start := now.Add(-time.Minute).Format("15:04")
	end := now.Add(time.Hour).Format("15:04")
	st, _, enq := setupStrategy(t,
		fmt.Sprintf(`{"type":"fanout","quiet_hours":{"start":%q,"end":%q,"behavior":"hold"}}`, start, end),
		[]string{"ch-a"}, okFn)
	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	d := detail(t, st, res.MessageID)
	qw := &core.QuietHours{Start: start, End: end}
	until, err := qw.QuietHoldUntil(time.Now())
	if err != nil || until == nil {
		t.Fatalf("测试窗口应覆盖当前时刻: %v, %v", until, err)
	}
	at := d.Deliveries[0].NextAttemptAt
	if at.Sub(*until) > time.Minute || until.Sub(at) > time.Minute {
		t.Fatalf("NextAttemptAt=%v 应≈窗口结束 %v", at, *until)
	}
	if !at.After(now) {
		t.Fatalf("窗口内入队应被推迟: %v", at)
	}
}

// ⑩ delay：全部投递延迟 N；与请求级 schedule_at 取较晚者。
func TestDelay_与ScheduleAt取较晚者(t *testing.T) {
	st, _, enq := setupStrategy(t, `{"type":"fanout","delay":"2m"}`, []string{"ch-a"}, okFn)
	ctx := context.Background()
	t0 := time.Now()

	res1, err := enq.Enqueue(ctx, engine.EnqueueRequest{RouteID: "r-pol"})
	if err != nil {
		t.Fatal(err)
	}
	at1 := detail(t, st, res1.MessageID).Deliveries[0].NextAttemptAt
	if diff := at1.Sub(t0.Add(2 * time.Minute)); diff < -5*time.Second || diff > 5*time.Second {
		t.Fatalf("delay 未生效: %v（期望 ≈%v）", at1, t0.Add(2*time.Minute))
	}

	// schedule_at 更晚 → 取 schedule_at。
	later := t0.Add(time.Hour)
	res2, err := enq.Enqueue(ctx, engine.EnqueueRequest{RouteID: "r-pol", ScheduleAt: &later})
	if err != nil {
		t.Fatal(err)
	}
	at2 := detail(t, st, res2.MessageID).Deliveries[0].NextAttemptAt
	if diff := at2.Sub(later); diff < -5*time.Second || diff > 5*time.Second {
		t.Fatalf("应取较晚的 schedule_at: %v（期望 ≈%v）", at2, later)
	}

	// schedule_at 早于 delay → 取 delay。
	early := t0.Add(30 * time.Second)
	res3, err := enq.Enqueue(ctx, engine.EnqueueRequest{RouteID: "r-pol", ScheduleAt: &early})
	if err != nil {
		t.Fatal(err)
	}
	at3 := detail(t, st, res3.MessageID).Deliveries[0].NextAttemptAt
	if diff := at3.Sub(t0.Add(2 * time.Minute)); diff < -5*time.Second || diff > 5*time.Second {
		t.Fatalf("schedule_at 更早时应取 delay: %v（期望 ≈%v）", at3, t0.Add(2*time.Minute))
	}
}

// ⑪ Gate：Allow=false → RefundAttempt 不烧尝试次数、退避 1s 重排，发送不发生。
func TestGate_拦截后退避重排不烧尝试次数(t *testing.T) {
	var sends atomic.Int64
	st, reg, enq := setupStrategy(t, `{"type":"fanout"}`, []string{"ch-a"},
		func(string, *core.Message, json.RawMessage) (*core.SendResult, error) {
			sends.Add(1)
			return &core.SendResult{OK: true}, nil
		})
	gate := newFakeGate()
	gate.allowFn = func(string) bool { return false }
	fm := newFakeMetrics()
	enq.Gate = gate // 入队时注册限流参数
	enq.Metrics = fm
	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{RouteID: "r-pol", Payload: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	runWorkerFull(t, st, reg, 1, gate, fm)

	// 等到第一次被拦截落账（LastError 写入即已 settle，1s 内不会被重新认领）。
	var d *store.MessageDetail
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d = detail(t, st, res.MessageID)
		if o := deliveryOf(d, "ch-a"); o != nil && o.LastError == "渠道限流/熔断拦截" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	o := deliveryOf(d, "ch-a")
	if o == nil || o.LastError != "渠道限流/熔断拦截" {
		t.Fatalf("应被渠道闸拦截: %+v", o)
	}
	// RefundAttempt：attempts 不增长（认领 +1 已回退），任务退避约 1s 重排。
	if o.Attempts != 0 {
		t.Fatalf("拦截不应烧尝试次数: %+v", o)
	}
	if o.Status != core.OutboxStatusPending {
		t.Fatalf("拦截后应重新排队: %+v", o)
	}
	if o.NextAttemptAt.Before(time.Now()) || time.Until(o.NextAttemptAt) > 1500*time.Millisecond {
		t.Fatalf("应退避约 1s 重排: NextAttemptAt=%v", o.NextAttemptAt)
	}
	if sends.Load() != 0 {
		t.Fatalf("被拦截时不应调用 Provider，实际 %d 次", sends.Load())
	}
	// 审计取舍：写一条 attempt{Error:"gated"} 便于追踪，RefundAttempt 保证不烧额度。
	if logs := d.Attempts[o.ID]; len(logs) != 1 || logs[0].Error != "gated" || logs[0].OK {
		t.Fatalf("应有一条 gated 审计: %+v", d.Attempts[o.ID])
	}
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if len(gate.allowCalls) == 0 {
		t.Fatal("Gate.Allow 未被调用")
	}
	if got := gate.configured["ch-a"]; got != [2]float64{5, 10} {
		t.Fatalf("入队应注册限流参数 rate=5/burst=10，得到 %v", got)
	}
	if len(gate.records) != 0 {
		t.Fatalf("未发送不应 Record 熔断结果: %+v", gate.records)
	}
}
