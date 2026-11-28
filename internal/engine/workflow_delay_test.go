package engine_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// 工作流路由的 delay/quiet_hours/schedule_at 统一生效：
// 运行以 waiting + WakeAt 挂起，到期由 ClaimRuns 唤醒（enqueue 重构回归）。
func TestEnqueue_工作流路由延迟唤醒(t *testing.T) {
	ctx := context.Background()
	st := memstore.New()
	now := time.Now()
	if err := st.CreateChannel(ctx, store.ChannelRecord{
		ID: "ch-w", ProviderID: "webhook-test", Name: "W",
		Config: json.RawMessage(`{}`), Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	wf := json.RawMessage(`{"apiVersion":"herald/v1alpha1","kind":"Pipeline","spec":{"trigger":{"type":"api"},"nodes":[{"id":"s1","type":"send","with":{"channel":"ch-w"}}],"edges":[]}}`)
	if err := st.CreateRoute(ctx, store.RouteRecord{
		ID: "r-w", Name: "工作流延迟",
		StrategyJSON: json.RawMessage(`{"type":"fanout","delay":"1h"}`),
		Workflow:     wf,
		ChannelIDs:   []string{"ch-w"}, Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	enq := &engine.Enqueuer{Store: st, Plugins: plugin.NewRegistry(), MaxAttempts: 3}
	res, err := enq.Enqueue(ctx, engine.EnqueueRequest{RouteID: "r-w", Payload: map[string]any{"a": 1}})
	if err != nil {
		t.Fatal(err)
	}

	runs, err := st.ListRuns(ctx, "r-w", 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("应有 1 个运行: %v %v", runs, err)
	}
	run := runs[0]
	if run.MessageID != res.MessageID {
		t.Fatalf("运行应锚定消息: %+v", run)
	}
	if run.Status != core.RunStatusWaiting {
		t.Fatalf("延迟运行应 waiting: %s", run.Status)
	}
	if run.WakeAt == nil {
		t.Fatal("应有唤醒时间")
	}
	if diff := run.WakeAt.Sub(now); diff < 55*time.Minute || diff > 65*time.Minute {
		t.Fatalf("唤醒时间应 ≈ now+1h，实际偏移 %v", diff)
	}

	// 未到期不被认领；到期后可认领（唤醒语义）。
	claimed, err := st.ClaimRuns(ctx, "w1", now.Add(30*time.Minute), time.Minute, 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("未到期不应认领: %v %v", claimed, err)
	}
	claimed, err = st.ClaimRuns(ctx, "w1", now.Add(61*time.Minute), time.Minute, 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("到期应认领 1 个: %v %v", claimed, err)
	}
}
