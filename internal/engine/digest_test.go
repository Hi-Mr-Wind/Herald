package engine_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/digest"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/store"
)

// quietLog 是测试用静默日志。
func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// digestReq 构造带 digest 配置的入队请求（同 key 分组）。
func digestReq(group, title string, window string) engine.EnqueueRequest {
	return engine.EnqueueRequest{
		RouteID: "r-main",
		Payload: map[string]any{"alert_name": group, "title": title},
		Digest:  &digest.Request{Window: window, Key: "payload.alert_name"},
	}
}

// findDigestMsg 找到 store 里的摘要消息（variables.digest=true）。
func findDigestMsg(t *testing.T, st store.Store) []store.MessageRecord {
	t.Helper()
	list, err := st.ListMessages(context.Background(), store.MessageFilter{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	var out []store.MessageRecord
	for _, m := range list {
		if m.Variables[digest.VariableDigest] == "true" {
			out = append(out, m)
		}
	}
	return out
}

// —— 首条即时投递 + 尾条合并摘要 ——

func TestDigest_首条即时尾条摘要(t *testing.T) {
	st, reg, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})
	mgr := digest.NewManager(digest.Options{Store: st, Sender: enq, Log: quietLog()})
	enq.Digest = mgr
	ctx := context.Background()

	// 首条：照常入队投递（queued/pending）。
	res1, err := enq.Enqueue(ctx, digestReq("CPU", "t1", "150ms"))
	if err != nil || !res1.Created {
		t.Fatalf("首条 Enqueue = %+v, %v", res1, err)
	}
	if res1.Status != core.MessageStatusQueued {
		t.Fatalf("首条响应状态 = %s, want queued", res1.Status)
	}

	// 第 2/3 条：挂起（waiting，记录在库、可查询）。
	var held []string
	for _, title := range []string{"t2", "t3"} {
		res, err := enq.Enqueue(ctx, digestReq("CPU", title, "150ms"))
		if err != nil || !res.Created {
			t.Fatalf("Enqueue = %+v, %v", res, err)
		}
		if res.Status != digest.StatusWaiting {
			t.Fatalf("挂起响应状态 = %s, want waiting", res.Status)
		}
		d := detail(t, st, res.MessageID)
		if d.Message.Status != digest.StatusWaiting {
			t.Fatalf("挂起消息状态 = %s, want waiting", d.Message.Status)
		}
		if d.Message.Metadata[digest.MetaKey] != "CPU" || d.Message.Metadata[digest.MetaDeadline] == "" {
			t.Fatalf("挂起消息缺 digest 元数据: %+v", d.Message.Metadata)
		}
		for _, ob := range d.Deliveries {
			if ob.Status != core.OutboxStatusWaiting {
				t.Fatalf("挂起投递行状态 = %s, want waiting", ob.Status)
			}
		}
		held = append(held, res.MessageID)
	}

	// 首条照常由 worker 投递成功（实时性不受影响）。
	runWorker(t, st, reg)
	waitStatus(t, st, res1.MessageID, core.MessageStatusSent, 2*time.Second)

	// 窗口结束：合并为一条摘要。
	time.Sleep(200 * time.Millisecond)
	if n, err := mgr.FlushDue(ctx); err != nil || n != 1 {
		t.Fatalf("FlushDue = %d, %v, want 1", n, err)
	}

	// digest 消息落库断言。
	dms := findDigestMsg(t, st)
	if len(dms) != 1 {
		t.Fatalf("摘要消息数 = %d, want 1", len(dms))
	}
	dm := dms[0]
	if dm.Payload["count"] != 2 {
		t.Fatalf("摘要 count = %v, want 2", dm.Payload["count"])
	}
	if title, _ := dm.Payload["title"].(string); !strings.Contains(title, "「CPU」窗口内 2 条") {
		t.Fatalf("摘要 title = %v", dm.Payload["title"])
	}
	if content, _ := dm.Payload["content"].(string); content != "t2\nt3" {
		t.Fatalf("摘要 content = %v", dm.Payload["content"])
	}
	if dm.Variables[digest.VariableDigest] != "true" || dm.RouteID != "r-main" {
		t.Fatalf("摘要信封 = %+v", dm)
	}

	// suppressed 原消息落库断言（last_error="已并入摘要 <digest_msg_id>"）。
	for _, id := range held {
		d := detail(t, st, id)
		if d.Message.Status != digest.StatusSuppressed {
			t.Fatalf("%s 消息状态 = %s, want suppressed", id, d.Message.Status)
		}
		want := digest.MergedNote(dm.ID)
		for _, ob := range d.Deliveries {
			if ob.Status != core.OutboxStatusSuppressed || ob.LastError != want {
				t.Fatalf("%s 投递行 = %s/%q, want suppressed/%q", id, ob.Status, ob.LastError, want)
			}
		}
	}

	// 摘要消息本身走原链路（outbox、at-least-once）：worker 投递成功。
	waitStatus(t, st, dm.ID, core.MessageStatusSent, 2*time.Second)
}

// —— 分组合并：同 key 合、异 key 分 ——

func TestDigest_分组合并同key合异key分(t *testing.T) {
	st, _, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})
	mgr := digest.NewManager(digest.Options{Store: st, Sender: enq, Log: quietLog()})
	enq.Digest = mgr
	ctx := context.Background()

	// CPU 组：首条 cpu-1 + 挂起 cpu-2/cpu-3；MEM 组：首条 mem-1 + 挂起 mem-2。
	for _, r := range []struct{ group, title string }{
		{"CPU", "cpu-1"}, {"CPU", "cpu-2"}, {"CPU", "cpu-3"},
		{"MEM", "mem-1"}, {"MEM", "mem-2"},
	} {
		if _, err := enq.Enqueue(ctx, digestReq(r.group, r.title, "120ms")); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(180 * time.Millisecond)
	if n, err := mgr.FlushDue(ctx); err != nil || n != 2 {
		t.Fatalf("FlushDue = %d, %v, want 2 组", n, err)
	}

	dms := findDigestMsg(t, st)
	if len(dms) != 2 {
		t.Fatalf("摘要消息数 = %d, want 2（异 key 分组）", len(dms))
	}
	got := map[string]store.MessageRecord{}
	for _, dm := range dms {
		title, _ := dm.Payload["title"].(string)
		switch {
		case strings.Contains(title, "「CPU」"):
			got["CPU"] = dm
		case strings.Contains(title, "「MEM」"):
			got["MEM"] = dm
		default:
			t.Fatalf("未知摘要 title = %v", title)
		}
	}
	if dm := got["CPU"]; dm.Payload["count"] != 2 || dm.Payload["content"] != "cpu-2\ncpu-3" {
		t.Fatalf("CPU 摘要 = %+v", dm.Payload)
	}
	if dm := got["MEM"]; dm.Payload["count"] != 1 || dm.Payload["content"] != "mem-2" {
		t.Fatalf("MEM 摘要 = %+v", dm.Payload)
	}
	// 同 key 合并、异 key 各自 suppressed 到各自的摘要。
	for msgTitle, dm := range map[string]store.MessageRecord{"cpu-2": got["CPU"], "mem-2": got["MEM"]} {
		list, err := st.ListMessages(ctx, store.MessageFilter{Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range list {
			if m.Payload["title"] != msgTitle {
				continue
			}
			d := detail(t, st, m.ID)
			want := digest.MergedNote(dm.ID)
			if d.Message.Status != digest.StatusSuppressed || d.Deliveries[0].LastError != want {
				t.Fatalf("%s = %s/%q, want suppressed/%q", msgTitle, d.Message.Status, d.Deliveries[0].LastError, want)
			}
		}
	}
}

// —— 重启兜底扫描：内存桶丢失后由 waiting + digest 元数据恢复（直接合并）——

func TestDigest_重启兜底扫描(t *testing.T) {
	st, reg, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})
	ctx := context.Background()

	// 重启前：mgr1 归组，首条 m1 放行、m2 挂起（窗口 60ms）。
	mgr1 := digest.NewManager(digest.Options{Store: st, Sender: enq, Log: quietLog()})
	enq.Digest = mgr1
	res1, err := enq.Enqueue(ctx, digestReq("CPU", "t1", "60ms"))
	if err != nil {
		t.Fatal(err)
	}
	res2, err := enq.Enqueue(ctx, digestReq("CPU", "t2", "60ms"))
	if err != nil {
		t.Fatal(err)
	}
	if res2.Status != digest.StatusWaiting {
		t.Fatalf("m2 应挂起: %s", res2.Status)
	}

	// 重启：全新管理器（内存桶为空），窗口已过 → 兜底扫描直接合并。
	time.Sleep(100 * time.Millisecond)
	mgr2 := digest.NewManager(digest.Options{Store: st, Sender: enq, Log: quietLog()})
	n, err := mgr2.ScanOrphans(ctx)
	if err != nil || n != 1 {
		t.Fatalf("ScanOrphans = %d, %v, want 1", n, err)
	}

	dms := findDigestMsg(t, st)
	if len(dms) != 1 {
		t.Fatalf("摘要消息数 = %d, want 1", len(dms))
	}
	dm := dms[0]
	if dm.Payload["count"] != 1 || dm.Payload["content"] != "t2" {
		t.Fatalf("兜底摘要 = %+v", dm.Payload)
	}
	d := detail(t, st, res2.MessageID)
	want := digest.MergedNote(dm.ID)
	if d.Message.Status != digest.StatusSuppressed || d.Deliveries[0].LastError != want {
		t.Fatalf("m2 = %s/%q, want suppressed/%q", d.Message.Status, d.Deliveries[0].LastError, want)
	}
	// 首条不受影响。
	if d := detail(t, st, res1.MessageID); d.Message.Status == digest.StatusSuppressed {
		t.Fatal("首条不应被兜底合并")
	}

	// 摘要消息走原链路可投递。
	runWorker(t, st, reg)
	waitStatus(t, st, dm.ID, core.MessageStatusSent, 2*time.Second)
}

// —— 校验错误（API 层映射 400）——

func TestDigest_校验错误(t *testing.T) {
	st, _, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})
	mgr := digest.NewManager(digest.Options{Store: st, Sender: enq, Log: quietLog()})
	enq.Digest = mgr
	ctx := context.Background()

	cases := []struct {
		name string
		req  digest.Request
		want string
	}{
		{"window 非法", digest.Request{Window: "abc"}, "Go duration"},
		{"window 非正", digest.Request{Window: "0s"}, "正时长"},
		{"window 超限", digest.Request{Window: "2h"}, "上限"},
		{"key 编译失败", digest.Request{Key: "payload.["}, "key 表达式编译失败"},
		{"template 语法错误", digest.Request{Template: "{{.bad"}, "模板语法错误"},
	}
	for _, c := range cases {
		req := engine.EnqueueRequest{RouteID: "r-main", Payload: map[string]any{"title": "x"}, Digest: &c.req}
		_, err := enq.Enqueue(ctx, req)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：错误 = %v, want 含 %q", c.name, err, c.want)
		}
	}

	// 窗口超上限设置：digest_max_window_minutes=1 → 5m 超限。
	if err := st.SetSetting(ctx, store.Setting{Key: digest.SettingMaxWindowMinutes, Value: "1", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	req := engine.EnqueueRequest{RouteID: "r-main", Payload: map[string]any{"title": "x"},
		Digest: &digest.Request{Window: "5m"}}
	if _, err := enq.Enqueue(ctx, req); err == nil || !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("超限错误 = %v", err)
	}
	// digest_max_window_minutes=0 → 功能禁用。
	if err := st.SetSetting(ctx, store.Setting{Key: digest.SettingMaxWindowMinutes, Value: "0", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := enq.Enqueue(ctx, req); err == nil || !strings.Contains(err.Error(), "已禁用") {
		t.Fatalf("禁用错误 = %v", err)
	}
}

// —— 工作流路由不支持 digest；管理器未装配降级为普通投递 ——

func TestDigest_工作流路由与降级(t *testing.T) {
	st, _, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})
	ctx := context.Background()
	now := time.Now()
	if err := st.CreateRoute(ctx, store.RouteRecord{
		ID: "r-wf", Name: "工作流路由", StrategyJSON: json.RawMessage(`{"type":"fanout"}`),
		Workflow:   json.RawMessage(`{"nodes":[],"edges":[]}`),
		ChannelIDs: []string{"ch-main"}, Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// 工作流路由 + digest → 请求错误。
	req := engine.EnqueueRequest{RouteID: "r-wf", Payload: map[string]any{"title": "x"},
		Digest: &digest.Request{Window: "5m"}}
	if _, err := enq.Enqueue(ctx, req); err == nil || !strings.Contains(err.Error(), "工作流") {
		t.Fatalf("工作流路由错误 = %v", err)
	}

	// 管理器未装配：降级为普通投递（不报错、不挂起）。
	req = engine.EnqueueRequest{RouteID: "r-main", Payload: map[string]any{"title": "x"},
		Digest: &digest.Request{Window: "5m"}}
	res, err := enq.Enqueue(ctx, req)
	if err != nil || !res.Created {
		t.Fatalf("降级 Enqueue = %+v, %v", res, err)
	}
	if res.Status != core.MessageStatusQueued {
		t.Fatalf("降级状态 = %s, want queued", res.Status)
	}
}
