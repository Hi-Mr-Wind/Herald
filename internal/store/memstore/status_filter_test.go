package memstore

import (
	"context"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// status 逗号分隔多状态（积压视图 status=queued,sending 用）。
func TestListMessages_多状态过滤(t *testing.T) {
	ctx := context.Background()
	m := New()
	now := time.Now()
	mk := func(id, status string) {
		msg := store.MessageRecord{
			ID: id, RouteID: "r1", Status: status,
			Payload: map[string]any{}, Priority: core.PriorityNormal,
			CreatedAt: now, UpdatedAt: now,
		}
		if _, err := m.Enqueue(ctx, msg, nil); err != nil {
			t.Fatal(err)
		}
		// Enqueue 落 queued：直接改状态模拟各阶段。
		m.mu.Lock()
		rec := m.messages[id]
		rec.Status = status
		m.messages[id] = rec
		m.mu.Unlock()
	}
	mk("m-q", core.MessageStatusQueued)
	mk("m-s", core.MessageStatusSending)
	mk("m-done", core.MessageStatusSent)

	list, err := m.ListMessages(ctx, store.MessageFilter{Status: "queued,sending"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("queued,sending 应命中 2 条，实际 %d", len(list))
	}
	// 单值过滤不受影响。
	one, err := m.ListMessages(ctx, store.MessageFilter{Status: core.MessageStatusSent})
	if err != nil || len(one) != 1 || one[0].ID != "m-done" {
		t.Fatalf("单状态过滤回归: %v %v", one, err)
	}
}
