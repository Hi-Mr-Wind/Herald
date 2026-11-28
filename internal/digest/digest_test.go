package digest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/digest"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// —— 测试替身 ——

// fakeSender 记录发出的摘要消息，可注入失败。
type fakeSender struct {
	mu   sync.Mutex
	outs []digest.Outbound
	fail bool
}

func (f *fakeSender) SendDigest(_ context.Context, out digest.Outbound) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return "", errors.New("发送失败")
	}
	f.outs = append(f.outs, out)
	return fmt.Sprintf("msg-digest-%d", len(f.outs)), nil
}

func (f *fakeSender) all() []digest.Outbound {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]digest.Outbound(nil), f.outs...)
}

// fakeClock 可推进的时钟。
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

var baseTime = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

// seedHeld 造一条挂起消息（waiting + digest 元数据 + waiting 投递行）入库，
// 模拟引擎挂起落库后的形态。
func seedHeld(t *testing.T, st *memstore.MemStore, id, group string, deadline time.Time, payload map[string]any) map[string]string {
	t.Helper()
	meta := map[string]string{
		digest.MetaKey:      group,
		digest.MetaWindow:   "1m",
		digest.MetaDeadline: fmt.Sprintf("%d", deadline.UnixMilli()),
	}
	now := baseTime
	msg := store.MessageRecord{
		ID: id, AppID: "_", RouteID: "r-main", Payload: payload, Metadata: meta,
		Status: digest.StatusWaiting, CreatedAt: now, UpdatedAt: now,
	}
	outs := []store.OutboxRecord{{
		ID: id + "-ob", MessageID: id, ChannelID: "ch-main", ProviderID: "webhook-test",
		Status: core.OutboxStatusWaiting, MaxAttempts: 3,
		NextAttemptAt: deadline, CreatedAt: now, UpdatedAt: now,
	}}
	if _, err := st.Enqueue(context.Background(), msg, outs); err != nil {
		t.Fatal(err)
	}
	return meta
}

func mustDetail(t *testing.T, st store.Store, id string) *store.MessageDetail {
	t.Helper()
	d, err := st.GetMessage(context.Background(), id)
	if err != nil {
		t.Fatalf("GetMessage(%s): %v", id, err)
	}
	return d
}

// —— ParseConfig 校验 ——

func TestParseConfig(t *testing.T) {
	ok := func(req digest.Request, max time.Duration, want time.Duration) {
		t.Helper()
		cfg, err := digest.ParseConfig(req, max)
		if err != nil {
			t.Fatalf("ParseConfig(%+v) = %v, want ok", req, err)
		}
		if cfg.Window != want {
			t.Fatalf("window = %s, want %s", cfg.Window, want)
		}
	}
	bad := func(req digest.Request, max time.Duration, wantSub string) {
		t.Helper()
		_, err := digest.ParseConfig(req, max)
		if err == nil || !strings.Contains(err.Error(), wantSub) {
			t.Fatalf("ParseConfig(%+v) 错误 = %v, want 含 %q", req, err, wantSub)
		}
	}

	ok(digest.Request{}, time.Hour, 5*time.Minute) // 缺省 5m
	ok(digest.Request{Window: "30s"}, time.Hour, 30*time.Second)
	ok(digest.Request{Window: "1h"}, time.Hour, time.Hour) // 边界：恰等上限
	bad(digest.Request{Window: "abc"}, time.Hour, "Go duration")
	bad(digest.Request{Window: "0s"}, time.Hour, "正时长")
	bad(digest.Request{Window: "-5m"}, time.Hour, "正时长")
	bad(digest.Request{Window: "2h"}, time.Hour, "硬上限")
	bad(digest.Request{Window: "45m"}, 30*time.Minute, "超过上限")
	bad(digest.Request{Window: "5m"}, 0, "已禁用") // digest_max_window_minutes=0
	bad(digest.Request{Key: "payload.["}, time.Hour, "key 表达式编译失败")
	bad(digest.Request{Template: "{{.bad"}, time.Hour, "模板语法错误")
}

// —— 分组键与摘要行 ——

func TestGroupKey(t *testing.T) {
	cfg, err := digest.ParseConfig(digest.Request{Key: "payload.alert_name"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	key, err := cfg.GroupKey(map[string]any{"alert_name": "CPU"}, nil, core.PriorityNormal, nil, "r1")
	if err != nil || key != "CPU" {
		t.Fatalf("key = %q, %v, want CPU", key, err)
	}
	// 求值为 nil（字段缺失）→ 空串一组。
	key, err = cfg.GroupKey(map[string]any{}, nil, core.PriorityNormal, nil, "r1")
	if err != nil || key != "" {
		t.Fatalf("缺字段 key = %q, %v, want 空", key, err)
	}
	// 标量按 %v 转字符串。
	cfgN, _ := digest.ParseConfig(digest.Request{Key: "payload.n"}, time.Hour)
	key, err = cfgN.GroupKey(map[string]any{"n": 42}, nil, core.PriorityNormal, nil, "r1")
	if err != nil || key != "42" {
		t.Fatalf("标量 key = %q, %v, want 42", key, err)
	}
	// 空表达式 → route_id（同路由同组）。
	cfgEmpty, _ := digest.ParseConfig(digest.Request{}, time.Hour)
	key, err = cfgEmpty.GroupKey(map[string]any{"x": 1}, nil, core.PriorityNormal, nil, "r-main")
	if err != nil || key != "r-main" {
		t.Fatalf("空 key = %q, %v, want r-main", key, err)
	}
}

func TestSummaryLine(t *testing.T) {
	if got := digest.SummaryLine(map[string]any{"title": "CPU 告警", "n": 1}); got != "CPU 告警" {
		t.Fatalf("title 摘要行 = %q", got)
	}
	if got := digest.SummaryLine(map[string]any{"n": 1}); got != `{"n":1}` {
		t.Fatalf("JSON 摘要行 = %q", got)
	}
}

// —— Accumulate：首条放行、后续挂起 ——

func TestAccumulate_首条放行后续挂起(t *testing.T) {
	clk := &fakeClock{now: baseTime}
	mgr := digest.NewManager(digest.Options{Store: memstore.New(), Sender: &fakeSender{}, Now: clk.Now})
	cfg, err := digest.ParseConfig(digest.Request{Window: "1m", Key: "payload.alert_name"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	item := func(id, group string) digest.Item {
		return digest.Item{
			Config: *cfg, AppID: "_", RouteID: "r-main", MessageID: id, CreatedAt: clk.Now(),
			Payload: map[string]any{"alert_name": group, "title": "t-" + id},
		}
	}

	d1, err := mgr.Accumulate(context.Background(), item("m1", "CPU"))
	if err != nil || d1.Suspend {
		t.Fatalf("首条应放行: %+v, %v", d1, err)
	}
	d2, err := mgr.Accumulate(context.Background(), item("m2", "CPU"))
	if err != nil || !d2.Suspend {
		t.Fatalf("第二条应挂起: %+v, %v", d2, err)
	}
	d3, _ := mgr.Accumulate(context.Background(), item("m3", "CPU"))
	if !d3.Suspend || !d3.Deadline.Equal(d2.Deadline) {
		t.Fatalf("第三条应挂起且同窗: %+v", d3)
	}
	if d1.Deadline != baseTime.Add(time.Minute) {
		t.Fatalf("窗口自首条开启: %s", d1.Deadline)
	}
	// 异 key：各自开窗、首条放行。
	d4, _ := mgr.Accumulate(context.Background(), item("m4", "MEM"))
	if d4.Suspend || d4.KeyValue != "MEM" {
		t.Fatalf("异 key 应放行开新窗: %+v", d4)
	}
}

// —— FlushDue：同 key 合、异 key 分；suppressed 落库；模板渲染 ——

func TestFlushDue_分组合并与模板(t *testing.T) {
	st := memstore.New()
	sender := &fakeSender{}
	clk := &fakeClock{now: baseTime}
	mgr := digest.NewManager(digest.Options{Store: st, Sender: sender, Now: clk.Now})
	cfg, err := digest.ParseConfig(digest.Request{
		Window:   "1m",
		Key:      "payload.alert_name",
		Template: "「{{.key}}」窗口内 {{.count}} 条：{{.summary}}",
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// CPU 组：首条 m1 放行，m2/m3 挂起；MEM 组：首条 m4 放行，m5 挂起。
	for _, it := range []struct{ id, group, title string }{
		{"m1", "CPU", "cpu-1"}, {"m2", "CPU", "cpu-2"}, {"m3", "CPU", "cpu-3"},
		{"m4", "MEM", "mem-1"}, {"m5", "MEM", "mem-2"},
	} {
		d, aerr := mgr.Accumulate(context.Background(), digest.Item{
			Config: *cfg, AppID: "_", RouteID: "r-main", MessageID: it.id, CreatedAt: clk.Now(),
			Payload: map[string]any{"alert_name": it.group, "title": it.title},
		})
		if aerr != nil {
			t.Fatal(aerr)
		}
		if d.Suspend {
			seedHeld(t, st, it.id, it.group, d.Deadline, map[string]any{"alert_name": it.group, "title": it.title})
		}
	}

	// 首条（照常投递，未挂起）在库为 queued/pending 形态。
	if _, err := st.Enqueue(context.Background(), store.MessageRecord{
		ID: "m1", AppID: "_", RouteID: "r-main", Payload: map[string]any{"alert_name": "CPU", "title": "cpu-1"},
		Status: core.MessageStatusQueued, CreatedAt: baseTime, UpdatedAt: baseTime,
	}, []store.OutboxRecord{{
		ID: "m1-ob", MessageID: "m1", ChannelID: "ch-main", ProviderID: "webhook-test",
		Status: core.OutboxStatusPending, MaxAttempts: 3, NextAttemptAt: baseTime, CreatedAt: baseTime, UpdatedAt: baseTime,
	}}); err != nil {
		t.Fatal(err)
	}

	clk.Advance(30 * time.Second)
	if n, err := mgr.FlushDue(context.Background()); n != 0 || err != nil {
		t.Fatalf("未到期不应合并: n=%d err=%v", n, err)
	}
	clk.Advance(31 * time.Second)
	n, err := mgr.FlushDue(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("FlushDue = %d, %v, want 2 组", n, err)
	}

	outs := sender.all()
	if len(outs) != 2 {
		t.Fatalf("摘要消息数 = %d, want 2", len(outs))
	}
	cpu := outs[0]
	if !strings.Contains(cpu.Payload["title"].(string), "「CPU」窗口内 2 条") {
		t.Fatalf("CPU 摘要 title = %v", cpu.Payload["title"])
	}
	if cpu.Payload["count"] != 2 || cpu.Payload["content"] != "cpu-2\ncpu-3" {
		t.Fatalf("CPU 摘要 payload = %+v", cpu.Payload)
	}
	if cpu.Variables[digest.VariableDigest] != "true" || cpu.RouteID != "r-main" {
		t.Fatalf("CPU 摘要信封 = %+v", cpu)
	}
	if cpu.IdempotencyKey == "" {
		t.Fatal("摘要消息应带幂等键")
	}
	mem := outs[1]
	if !strings.Contains(mem.Payload["title"].(string), "「MEM」窗口内 1 条") {
		t.Fatalf("MEM 摘要 title = %v", mem.Payload["title"])
	}

	// suppressed 原消息与 last_error 落库断言。
	for id, wantID := range map[string]string{"m2": "msg-digest-1", "m3": "msg-digest-1", "m5": "msg-digest-2"} {
		d := mustDetail(t, st, id)
		if d.Message.Status != digest.StatusSuppressed {
			t.Fatalf("%s 消息状态 = %s, want suppressed", id, d.Message.Status)
		}
		for _, ob := range d.Deliveries {
			if ob.Status != core.OutboxStatusSuppressed {
				t.Fatalf("%s 投递行状态 = %s, want suppressed", id, ob.Status)
			}
			if want := digest.MergedNote(wantID); ob.LastError != want {
				t.Fatalf("%s last_error = %q, want %q", id, ob.LastError, want)
			}
		}
	}
	// 首条不动。
	if d := mustDetail(t, st, "m1"); d.Message.Status != core.MessageStatusQueued {
		t.Fatalf("首条不应被合并: %s", d.Message.Status)
	}
}

// —— 兜底扫描：重启恢复（选择直接合并）——

func TestScanOrphans_重启兜底合并(t *testing.T) {
	st := memstore.New()
	sender := &fakeSender{}
	now := baseTime
	// 模拟重启前落库的挂起消息（窗口已过）：超窗 2 条同组 + 未超窗 1 条 + 非 digest 1 条。
	past := now.Add(-time.Minute)
	seedHeld(t, st, "o1", "CPU", past, map[string]any{"alert_name": "CPU", "title": "o1"})
	seedHeld(t, st, "o2", "CPU", past, map[string]any{"alert_name": "CPU", "title": "o2"})
	seedHeld(t, st, "o3", "CPU", now.Add(time.Hour), map[string]any{"alert_name": "CPU", "title": "o3"})
	// o4：waiting 但无 digest 元数据（非 digest 挂起），兜底扫描不碰。
	if _, err := st.Enqueue(context.Background(), store.MessageRecord{
		ID: "o4", AppID: "_", RouteID: "r-main", Payload: map[string]any{"title": "o4"},
		Status: digest.StatusWaiting, CreatedAt: now, UpdatedAt: now,
	}, []store.OutboxRecord{{
		ID: "o4-ob", MessageID: "o4", ChannelID: "ch-main", ProviderID: "webhook-test",
		Status: core.OutboxStatusWaiting, MaxAttempts: 3, NextAttemptAt: past, CreatedAt: now, UpdatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}

	// 重启：全新管理器（内存桶为空）。
	clk := &fakeClock{now: now}
	mgr := digest.NewManager(digest.Options{Store: st, Sender: sender, Now: clk.Now})
	n, err := mgr.ScanOrphans(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("ScanOrphans = %d, %v, want 1 组", n, err)
	}
	outs := sender.all()
	if len(outs) != 1 {
		t.Fatalf("摘要消息数 = %d, want 1", len(outs))
	}
	if outs[0].Payload["count"] != 2 || outs[0].Payload["content"] != "o1\no2" {
		t.Fatalf("兜底摘要 = %+v", outs[0].Payload)
	}
	d := mustDetail(t, st, "o1")
	if d.Message.Status != digest.StatusSuppressed || d.Deliveries[0].LastError != "已并入摘要 msg-digest-1" {
		t.Fatalf("o1 归并落库异常: status=%s last_error=%q", d.Message.Status, d.Deliveries[0].LastError)
	}
	// 未超窗的不动。
	if d := mustDetail(t, st, "o3"); d.Message.Status != digest.StatusWaiting {
		t.Fatalf("未超窗不应合并: %s", d.Message.Status)
	}
	// 非 digest 挂起的不动。
	if d := mustDetail(t, st, "o4"); d.Message.Status != digest.StatusWaiting {
		t.Fatalf("非 digest 挂起不应合并: %s", d.Message.Status)
	}
	// 再扫：无超窗挂起 → 0。
	if n, err := mgr.ScanOrphans(context.Background()); n != 0 || err != nil {
		t.Fatalf("重复扫描 = %d, %v, want 0", n, err)
	}
}

// —— 到期未冲刷换代 + Run 定时器路径 ——

func TestAccumulate_过期桶换代(t *testing.T) {
	st := memstore.New()
	sender := &fakeSender{}
	clk := &fakeClock{now: baseTime}
	mgr := digest.NewManager(digest.Options{Store: st, Sender: sender, Now: clk.Now})
	cfg, _ := digest.ParseConfig(digest.Request{Window: "1m", Key: "payload.alert_name"}, time.Hour)
	item := func(id string) digest.Item {
		return digest.Item{Config: *cfg, AppID: "_", RouteID: "r-main", MessageID: id, CreatedAt: clk.Now(),
			Payload: map[string]any{"alert_name": "CPU", "title": id}}
	}
	if d, err := mgr.Accumulate(context.Background(), item("m1")); err != nil || d.Suspend {
		t.Fatal("首条应放行")
	}
	d2, _ := mgr.Accumulate(context.Background(), item("m2"))
	if !d2.Suspend {
		t.Fatal("m2 应挂起")
	}
	seedHeld(t, st, "m2", "CPU", d2.Deadline, map[string]any{"alert_name": "CPU", "title": "m2"})

	// 超窗后新消息：旧桶移入待冲刷，本条成为新窗首条（放行）。
	clk.Advance(2 * time.Minute)
	d3, _ := mgr.Accumulate(context.Background(), item("m3"))
	if d3.Suspend {
		t.Fatalf("超窗后应开新窗放行: %+v", d3)
	}
	n, err := mgr.FlushDue(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("FlushDue 应冲刷旧桶: n=%d err=%v", n, err)
	}
	if len(sender.all()) != 1 {
		t.Fatal("旧桶应产生一条摘要")
	}
}

func TestRun_定时冲刷(t *testing.T) {
	st := memstore.New()
	sender := &fakeSender{}
	mgr := digest.NewManager(digest.Options{
		Store: st, Sender: sender, FlushInterval: 10 * time.Millisecond, OrphanInterval: time.Hour,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mgr.Run(ctx)

	cfg, _ := digest.ParseConfig(digest.Request{Window: "30ms", Key: "payload.alert_name"}, time.Hour)
	d1, _ := mgr.Accumulate(ctx, digest.Item{Config: *cfg, AppID: "_", RouteID: "r-main", MessageID: "m1",
		Payload: map[string]any{"alert_name": "A", "title": "m1"}})
	if d1.Suspend {
		t.Fatal("首条应放行")
	}
	d2, _ := mgr.Accumulate(ctx, digest.Item{Config: *cfg, AppID: "_", RouteID: "r-main", MessageID: "m2",
		Payload: map[string]any{"alert_name": "A", "title": "m2"}})
	if !d2.Suspend {
		t.Fatal("m2 应挂起")
	}
	seedHeld(t, st, "m2", "A", d2.Deadline, map[string]any{"alert_name": "A", "title": "m2"})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(sender.all()) == 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("Run 定时器未在期限内冲刷")
}

// —— 合并失败重试：摘要消息幂等键保证不重复 ——

func TestFlushDue_失败重试不重复(t *testing.T) {
	st := memstore.New()
	sender := &fakeSender{fail: true}
	clk := &fakeClock{now: baseTime}
	mgr := digest.NewManager(digest.Options{Store: st, Sender: sender, Now: clk.Now})
	cfg, _ := digest.ParseConfig(digest.Request{Window: "1m", Key: "payload.alert_name"}, time.Hour)
	d1, _ := mgr.Accumulate(context.Background(), digest.Item{Config: *cfg, AppID: "_", RouteID: "r-main", MessageID: "m1",
		Payload: map[string]any{"alert_name": "A", "title": "m1"}})
	_ = d1
	d2, _ := mgr.Accumulate(context.Background(), digest.Item{Config: *cfg, AppID: "_", RouteID: "r-main", MessageID: "m2",
		Payload: map[string]any{"alert_name": "A", "title": "m2"}})
	seedHeld(t, st, "m2", "A", d2.Deadline, map[string]any{"alert_name": "A", "title": "m2"})

	clk.Advance(2 * time.Minute)
	if n, err := mgr.FlushDue(context.Background()); n != 0 || err == nil {
		t.Fatalf("发送失败应报错且不计数: n=%d err=%v", n, err)
	}
	// 重试成功：桶保留 → 再次冲刷合并一次。
	sender.fail = false
	if n, err := mgr.FlushDue(context.Background()); n != 1 || err != nil {
		t.Fatalf("重试冲刷 = %d, %v, want 1", n, err)
	}
	outs := sender.all()
	if len(outs) != 1 {
		t.Fatalf("重试不应产生第二条摘要: %d", len(outs))
	}
}
