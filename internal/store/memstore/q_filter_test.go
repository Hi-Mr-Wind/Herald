package memstore

import (
	"context"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// seedQMessage 直接落一条消息（绕过 Enqueue 的路由展开，聚焦过滤语义）。
// created 固定传入，保证 created_at 排序断言确定（避免同刻并列乱序）。
func seedQMessage(t *testing.T, m *MemStore, id, routeID, status string, payload map[string]any, created time.Time) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages[id] = &store.MessageRecord{
		ID: id, RouteID: routeID, Status: status, Payload: payload,
		CreatedAt: created, UpdatedAt: created,
	}
}

// TestListMessagesQFilter 验证 payload 文本子串检索：
// 大小写不敏感、% 与 _ 按字面量、与 route_id / status 过滤可组合、分页照旧。
func TestListMessagesQFilter(t *testing.T) {
	ctx := context.Background()
	m := New()
	t0 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	seedQMessage(t, m, "m1", "r-a", core.MessageStatusQueued, map[string]any{
		"title": "Deploy Finished", "content": "progress at 100%_done",
	}, t0)
	seedQMessage(t, m, "m2", "r-a", core.MessageStatusSent, map[string]any{
		"title": "Disk Alert", "content": "disk usage 92%",
	}, t0.Add(time.Minute))
	seedQMessage(t, m, "m3", "r-b", core.MessageStatusQueued, map[string]any{
		"title": "deploy plan", "content": "nothing here",
	}, t0.Add(2*time.Minute))

	got := func(f store.MessageFilter) []string {
		t.Helper()
		list, err := m.ListMessages(ctx, f)
		if err != nil {
			t.Fatalf("ListMessages: %v", err)
		}
		ids := make([]string, 0, len(list))
		for _, msg := range list {
			ids = append(ids, msg.ID)
		}
		return ids
	}

	// 大小写不敏感子串（created_at 新→旧：m3 先于 m1）。
	if ids := got(store.MessageFilter{Q: "deploy"}); len(ids) != 2 || ids[0] != "m3" || ids[1] != "m1" {
		t.Fatalf("q=deploy 应命中 [m3 m1], got %v", ids)
	}
	if ids := got(store.MessageFilter{Q: "DEPLOY FIN"}); len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("q=DEPLOY FIN 应只命中 m1, got %v", ids)
	}

	// % 与 _ 按字面量（不是通配符）。
	if ids := got(store.MessageFilter{Q: "100%_done"}); len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("q=100%%_done 应按字面量命中 m1, got %v", ids)
	}
	if ids := got(store.MessageFilter{Q: "100%"}); len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("q=100%% 应命中 m1, got %v", ids)
	}
	// "92%x" 不是任何 payload 的子串 → % 不能当"任意字符"通配。
	if ids := got(store.MessageFilter{Q: "92%x"}); len(ids) != 0 {
		t.Fatalf("q=92%%x 不应命中（%% 非通配符）, got %v", ids)
	}
	// _ 同理："usage 92%_" 不是子串。
	if ids := got(store.MessageFilter{Q: "usage 92%_"}); len(ids) != 0 {
		t.Fatalf("q=usage 92%%_ 不应命中, got %v", ids)
	}

	// 与 route_id / status 组合。
	if ids := got(store.MessageFilter{Q: "deploy", RouteID: "r-a"}); len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("q+route_id 组合过滤失败, got %v", ids)
	}
	if ids := got(store.MessageFilter{Q: "deploy", Status: core.MessageStatusQueued}); len(ids) != 2 {
		t.Fatalf("q+status 组合过滤失败, got %v", ids)
	}

	// 分页语义照旧。
	if ids := got(store.MessageFilter{Q: "deploy", Limit: 1}); len(ids) != 1 || ids[0] != "m3" {
		t.Fatalf("q+limit 分页失败, got %v", ids)
	}
	if ids := got(store.MessageFilter{Q: "deploy", Limit: 1, Offset: 1}); len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("q+limit+offset 分页失败, got %v", ids)
	}

	// 摘要视图过滤语义与全量一致。
	sums, err := m.ListMessageSummaries(ctx, store.MessageFilter{Q: "deploy"})
	if err != nil {
		t.Fatalf("ListMessageSummaries: %v", err)
	}
	if len(sums) != 2 {
		t.Fatalf("摘要 q=deploy 应命中 2 条, got %d", len(sums))
	}
}
