package memstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

func newTestStore() *MemStore {
	return New()
}

func mkMsg(id, routeID, idemKey string, status string) store.MessageRecord {
	now := time.Now()
	return store.MessageRecord{
		ID:             id,
		RouteID:        routeID,
		IdempotencyKey: idemKey,
		Targets:        []core.Target{{Kind: "user", ID: "u1"}},
		Payload:        map[string]any{"title": "hello"},
		Variables:      map[string]string{"env": "test"},
		Priority:       core.PriorityNormal,
		TTL:            time.Hour,
		Status:         status,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
}

func mkOutbox(id, msgID, channelID string, status string) store.OutboxRecord {
	now := time.Now()
	return store.OutboxRecord{
		ID:             id,
		MessageID:      msgID,
		ChannelID:      channelID,
		ProviderID:     "test-provider",
		PluginVersion:  "1.0.0",
		ConfigSnapshot: json.RawMessage(`{"key":"val"}`),
		Target:         "user:u1",
		Status:         status,
		MaxAttempts:    3,
		NextAttemptAt:  now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
}

// ---------------------------------------------------------------------------
// 幂等入队
// ---------------------------------------------------------------------------

func TestEnqueueIdempotent(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	msg1 := mkMsg("msg_001", "route_001", "idem-key-1", core.MessageStatusQueued)
	outs1 := []store.OutboxRecord{mkOutbox("ob_001", "msg_001", "ch_001", core.OutboxStatusPending)}

	res1, err := m.Enqueue(ctx, msg1, outs1)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if !res1.Created || res1.MessageID != "msg_001" {
		t.Fatalf("Enqueue 第一次: got %+v", res1)
	}

	// 幂等键重复 → 返回已有 ID，Created=false。
	msg2 := mkMsg("msg_002", "route_001", "idem-key-1", core.MessageStatusQueued)
	outs2 := []store.OutboxRecord{mkOutbox("ob_002", "msg_002", "ch_001", core.OutboxStatusPending)}

	res2, err := m.Enqueue(ctx, msg2, outs2)
	if err != nil {
		t.Fatalf("Enqueue 幂等: %v", err)
	}
	if res2.Created {
		t.Fatal("幂等键重复时 Created 应为 false")
	}
	if res2.MessageID != "msg_001" {
		t.Fatalf("幂等键重复时应返回已有 ID msg_001, got %s", res2.MessageID)
	}

	// 不应写入 msg_002 的 outbox。
	detail, err := m.GetMessage(ctx, "msg_002")
	if err == nil {
		t.Fatalf("msg_002 不应存在, got %+v", detail)
	}
}

// ---------------------------------------------------------------------------
// Claim 认领 / 租约过期回收 / 不重复认领
// ---------------------------------------------------------------------------

func TestClaimBasic(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	msg := mkMsg("msg_001", "route_001", "", core.MessageStatusQueued)
	outs := []store.OutboxRecord{mkOutbox("ob_001", "msg_001", "ch_001", core.OutboxStatusPending)}
	if _, err := m.Enqueue(ctx, msg, outs); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	claimed, err := m.Claim(ctx, "worker-1", now, time.Minute, 10, nil)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("应认领 1 条, got %d", len(claimed))
	}
	if claimed[0].Status != core.OutboxStatusLeased {
		t.Fatalf("认领后状态应为 leased, got %s", claimed[0].Status)
	}
	if claimed[0].Attempts != 1 {
		t.Fatalf("认领后 attempts 应为 1, got %d", claimed[0].Attempts)
	}
	if claimed[0].LeaseOwner != "worker-1" {
		t.Fatalf("lease_owner 应为 worker-1, got %s", claimed[0].LeaseOwner)
	}

	// 再次 Claim 不应重复认领（已 leased 且租约未过期）。
	claimed2, err := m.Claim(ctx, "worker-2", now, time.Minute, 10, nil)
	if err != nil {
		t.Fatalf("Claim 二次: %v", err)
	}
	if len(claimed2) != 0 {
		t.Fatalf("租约未过期时不应重复认领, got %d 条", len(claimed2))
	}
}

func TestClaimLeaseExpiryRecovery(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	msg := mkMsg("msg_001", "route_001", "", core.MessageStatusQueued)
	outs := []store.OutboxRecord{mkOutbox("ob_001", "msg_001", "ch_001", core.OutboxStatusPending)}
	if _, err := m.Enqueue(ctx, msg, outs); err != nil {
		t.Fatal(err)
	}

	// worker-1 认领。
	now := time.Now()
	claimed, err := m.Claim(ctx, "worker-1", now, 50*time.Millisecond, 10, nil)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("应认领 1 条, got %d", len(claimed))
	}

	// 租约过期后 worker-2 可回收。
	later := now.Add(100 * time.Millisecond)
	claimed2, err := m.Claim(ctx, "worker-2", later, time.Minute, 10, nil)
	if err != nil {
		t.Fatalf("Claim 回收: %v", err)
	}
	if len(claimed2) != 1 {
		t.Fatalf("租约过期后应回收 1 条, got %d", len(claimed2))
	}
	if claimed2[0].LeaseOwner != "worker-2" {
		t.Fatalf("回收后 lease_owner 应为 worker-2, got %s", claimed2[0].LeaseOwner)
	}
	if claimed2[0].Attempts != 2 {
		t.Fatalf("回收后 attempts 应为 2, got %d", claimed2[0].Attempts)
	}
}

func TestClaimConcurrentNoDuplicate(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	msg := mkMsg("msg_001", "route_001", "", core.MessageStatusQueued)
	outs := []store.OutboxRecord{mkOutbox("ob_001", "msg_001", "ch_001", core.OutboxStatusPending)}
	if _, err := m.Enqueue(ctx, msg, outs); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	// 两个 goroutine 并发 Claim 同一行。
	results := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			claimed, err := m.Claim(ctx, "worker", now, time.Minute, 10, nil)
			if err != nil {
				results <- -1
				return
			}
			results <- len(claimed)
		}()
	}
	total := <-results + <-results
	if total != 1 {
		t.Fatalf("并发 Claim 总认领数应为 1, got %d", total)
	}
}

// ---------------------------------------------------------------------------
// Complete / Fail 状态聚合矩阵
// ---------------------------------------------------------------------------

func TestMessageStatusAggregation(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name           string
		outboxStates   []string // 每个 outbox 的最终状态（succeeded/dead/pending）
		completeOrFail []bool   // true=Complete, false=Fail(retry=false)
		wantStatus     string
	}{
		{
			name:           "全部 succeeded → sent",
			outboxStates:   []string{"succeeded", "succeeded"},
			completeOrFail: []bool{true, true},
			wantStatus:     core.MessageStatusSent,
		},
		{
			name:           "一成功一死信 → partially_sent",
			outboxStates:   []string{"succeeded", "dead"},
			completeOrFail: []bool{true, false},
			wantStatus:     core.MessageStatusPartiallySent,
		},
		{
			name:           "全部 dead → failed",
			outboxStates:   []string{"dead", "dead"},
			completeOrFail: []bool{false, false},
			wantStatus:     core.MessageStatusFailed,
		},
		{
			name:           "还有 pending → sending",
			outboxStates:   []string{"succeeded", "pending"},
			completeOrFail: []bool{true, false},
			wantStatus:     core.MessageStatusSending,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newTestStore()
			msg := mkMsg("msg_agg", "route_001", "", core.MessageStatusQueued)
			outs := []store.OutboxRecord{
				mkOutbox("ob_a", "msg_agg", "ch_001", core.OutboxStatusPending),
				mkOutbox("ob_b", "msg_agg", "ch_002", core.OutboxStatusPending),
			}
			if _, err := m.Enqueue(ctx, msg, outs); err != nil {
				t.Fatal(err)
			}

			now := time.Now()
			ids := []string{"ob_a", "ob_b"}
			for i, id := range ids {
				if tt.completeOrFail[i] {
					if err := m.Complete(ctx, id, "ext-"+id, now); err != nil {
						t.Fatalf("Complete %s: %v", id, err)
					}
				} else {
					rec := store.FailRecord{LastError: "test error", Retry: tt.outboxStates[i] == "pending"}
					if rec.Retry {
						rec.NextAttemptAt = now.Add(time.Minute)
					}
					if err := m.Fail(ctx, id, rec, now); err != nil {
						t.Fatalf("Fail %s: %v", id, err)
					}
				}
			}

			detail, err := m.GetMessage(ctx, "msg_agg")
			if err != nil {
				t.Fatal(err)
			}
			if detail.Message.Status != tt.wantStatus {
				t.Fatalf("消息状态应为 %s, got %s", tt.wantStatus, detail.Message.Status)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// ReplayDead
// ---------------------------------------------------------------------------

func TestReplayDead(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	msg := mkMsg("msg_replay", "route_001", "", core.MessageStatusQueued)
	outs := []store.OutboxRecord{
		mkOutbox("ob_r1", "msg_replay", "ch_001", core.OutboxStatusPending),
		mkOutbox("ob_r2", "msg_replay", "ch_002", core.OutboxStatusPending),
	}
	if _, err := m.Enqueue(ctx, msg, outs); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	// ob_r1 成功，ob_r2 死信。
	if err := m.Complete(ctx, "ob_r1", "ext-1", now); err != nil {
		t.Fatal(err)
	}
	if err := m.Fail(ctx, "ob_r2", store.FailRecord{LastError: "err", Retry: false}, now); err != nil {
		t.Fatal(err)
	}

	// 验证 partially_sent。
	detail, _ := m.GetMessage(ctx, "msg_replay")
	if detail.Message.Status != core.MessageStatusPartiallySent {
		t.Fatalf("应为 partially_sent, got %s", detail.Message.Status)
	}

	// ReplayDead 重置死信。
	count, err := m.ReplayDead(ctx, "msg_replay", now)
	if err != nil {
		t.Fatalf("ReplayDead: %v", err)
	}
	if count != 1 {
		t.Fatalf("应重置 1 条, got %d", count)
	}

	// 验证 ob_r2 回到 pending。
	detail, _ = m.GetMessage(ctx, "msg_replay")
	for _, ob := range detail.Deliveries {
		if ob.ID == "ob_r2" {
			if ob.Status != core.OutboxStatusPending {
				t.Fatalf("ob_r2 应为 pending, got %s", ob.Status)
			}
			if ob.Attempts != 0 {
				t.Fatalf("ob_r2 attempts 应为 0, got %d", ob.Attempts)
			}
			if ob.LastError != "" {
				t.Fatalf("ob_r2 last_error 应清空, got %s", ob.LastError)
			}
		}
	}

	// 消息状态应为 sending（还有 pending）。
	if detail.Message.Status != core.MessageStatusSending {
		t.Fatalf("应为 sending, got %s", detail.Message.Status)
	}

	// 消息不存在返回 ErrNotFound。
	_, err = m.ReplayDead(ctx, "msg_nonexist", now)
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("应返回 ErrNotFound, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// 渠道 CRUD 与删除引用保护
// ---------------------------------------------------------------------------

func TestChannelCRUD(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	// Create。
	ch := store.ChannelRecord{
		ID:         "ch_001",
		ProviderID: "provider-a",
		Name:       "测试渠道",
		Config:     json.RawMessage(`{"token":"abc"}`),
		Enabled:    true,
		Version:    1,
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
	}
	if err := m.CreateChannel(ctx, ch); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	// Create 撞 ID → ErrConflict。
	if err := m.CreateChannel(ctx, ch); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("应返回 ErrConflict, got %v", err)
	}

	// Get。
	got, err := m.GetChannel(ctx, "ch_001")
	if err != nil {
		t.Fatalf("GetChannel: %v", err)
	}
	if got.Name != "测试渠道" {
		t.Fatalf("Name 不符: %s", got.Name)
	}

	// List。
	list, err := m.ListChannels(ctx)
	if err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("应有 1 个渠道, got %d", len(list))
	}

	// Update → version+1。
	ch.Name = "更新后"
	ch.UpdatedAt = time.Now()
	if err := m.UpdateChannel(ctx, ch); err != nil {
		t.Fatalf("UpdateChannel: %v", err)
	}
	got, _ = m.GetChannel(ctx, "ch_001")
	if got.Name != "更新后" {
		t.Fatalf("更新后 Name 不符: %s", got.Name)
	}
	if got.Version != 2 {
		t.Fatalf("version 应为 2, got %d", got.Version)
	}

	// Delete（无引用）。
	if err := m.DeleteChannel(ctx, "ch_001"); err != nil {
		t.Fatalf("DeleteChannel: %v", err)
	}

	// Delete 不存在 → ErrNotFound。
	if err := m.DeleteChannel(ctx, "ch_001"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("应返回 ErrNotFound, got %v", err)
	}
}

func TestDeleteChannelReferenceProtection(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	// 创建渠道。
	ch := store.ChannelRecord{ID: "ch_ref", ProviderID: "p", Name: "c", Enabled: true, Version: 1}
	if err := m.CreateChannel(ctx, ch); err != nil {
		t.Fatal(err)
	}

	// 创建引用该渠道的路由。
	route := store.RouteRecord{
		ID:           "route_001",
		Name:         "测试路由",
		StrategyJSON: []byte(`"fanout"`),
		ChannelIDs:   []string{"ch_ref"},
		Enabled:      true,
		Version:      1,
	}
	if err := m.CreateRoute(ctx, route); err != nil {
		t.Fatal(err)
	}

	// DeleteChannel 应返回 ErrConflict。
	if err := m.DeleteChannel(ctx, "ch_ref"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("被引用时应返回 ErrConflict, got %v", err)
	}

	// 删除路由后可删渠道。
	if err := m.DeleteRoute(ctx, "route_001"); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteChannel(ctx, "ch_ref"); err != nil {
		t.Fatalf("删除路由后应可删渠道: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 路由 CRUD
// ---------------------------------------------------------------------------

func TestRouteCRUD(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	route := store.RouteRecord{
		ID:           "route_001",
		Name:         "测试路由",
		StrategyJSON: []byte(`"fanout"`),
		ChannelIDs:   []string{"ch_001", "ch_002"},
		Enabled:      true,
		Version:      1,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}
	if err := m.CreateRoute(ctx, route); err != nil {
		t.Fatalf("CreateRoute: %v", err)
	}

	// Create 撞 ID → ErrConflict。
	if err := m.CreateRoute(ctx, route); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("应返回 ErrConflict, got %v", err)
	}

	// Get。
	got, err := m.GetRoute(ctx, "route_001")
	if err != nil {
		t.Fatalf("GetRoute: %v", err)
	}
	if len(got.ChannelIDs) != 2 {
		t.Fatalf("ChannelIDs 应有 2 个, got %d", len(got.ChannelIDs))
	}

	// Update → version+1。
	route.Name = "更新后"
	route.UpdatedAt = time.Now()
	if err := m.UpdateRoute(ctx, route); err != nil {
		t.Fatalf("UpdateRoute: %v", err)
	}
	got, _ = m.GetRoute(ctx, "route_001")
	if got.Version != 2 {
		t.Fatalf("version 应为 2, got %d", got.Version)
	}

	// Delete。
	if err := m.DeleteRoute(ctx, "route_001"); err != nil {
		t.Fatalf("DeleteRoute: %v", err)
	}
	if err := m.DeleteRoute(ctx, "route_001"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("应返回 ErrNotFound, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// 审计分页 / 死信列表
// ---------------------------------------------------------------------------

// TestListAuditPagination 验证 ListAudit 的分页语义：at 新→旧、
// limit/offset、total 恒为全量、offset 越界空页、limit<=0 缺省 50。
func TestListAuditPagination(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()
	base := time.Now()

	// 5 条审计，at 递增（写入顺序与 at 顺序错开，验证按 at 排序）。
	for i, at := range []time.Time{
		base.Add(-5 * time.Hour), base.Add(-3 * time.Hour), base.Add(-4 * time.Hour),
		base.Add(-1 * time.Hour), base.Add(-2 * time.Hour),
	} {
		if err := m.AppendAudit(ctx, store.AuditRecord{
			ID: fmt.Sprintf("aud_%d", i), At: at, Actor: "admin",
			Action: "channel.create", TargetType: "channel", TargetID: "ch",
		}); err != nil {
			t.Fatalf("AppendAudit %d: %v", i, err)
		}
	}
	// at 新→旧：aud_3(-1h), aud_4(-2h), aud_1(-3h), aud_2(-4h), aud_0(-5h)。
	wantOrder := []string{"aud_3", "aud_4", "aud_1", "aud_2", "aud_0"}

	all, total, err := m.ListAudit(ctx, 0, 0)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if total != 5 || len(all) != 5 {
		t.Fatalf("limit<=0 应缺省 50 全返, total=5 got total=%d len=%d", total, len(all))
	}
	for i, a := range all {
		if a.ID != wantOrder[i] {
			t.Fatalf("审计应按 at desc %v, got %s@%d", wantOrder, a.ID, i)
		}
	}

	// limit/offset 分页，total 恒全量。
	page, total2, err := m.ListAudit(ctx, 2, 2)
	if err != nil || total2 != 5 {
		t.Fatalf("分页 total 应 5, got %d err=%v", total2, err)
	}
	if len(page) != 2 || page[0].ID != "aud_1" || page[1].ID != "aud_2" {
		t.Fatalf("limit=2 offset=2 应 aud_1, aud_2, got %+v", page)
	}

	// offset 越界 → 空页（空切片），total 照常。
	over, total3, err := m.ListAudit(ctx, 2, 99)
	if err != nil || total3 != 5 || len(over) != 0 {
		t.Fatalf("offset 越界应空页 total=5, got %d total=%d err=%v", len(over), total3, err)
	}

	// 负 offset 视为 0；负 limit 取缺省 50。
	neg, total4, err := m.ListAudit(ctx, -1, -5)
	if err != nil || total4 != 5 || len(neg) != 5 {
		t.Fatalf("负 limit/offset 应缺省全返 5 条, got %d total=%d err=%v", len(neg), total4, err)
	}

	// 空表：空页 total=0。
	empty, total0, err := New().ListAudit(ctx, 10, 0)
	if err != nil || total0 != 0 || len(empty) != 0 {
		t.Fatalf("空表应空页 total=0, got %d total=%d err=%v", len(empty), total0, err)
	}
}

// TestListDeadDeliveries 验证死信过滤（status=dead）、updated_at 新→旧、
// 分页与 total；非死信行不出现在列表，ReplayDead 后随消息清空。
func TestListDeadDeliveries(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()
	now := time.Now()

	mustEnq := func(msg store.MessageRecord, outs ...store.OutboxRecord) {
		t.Helper()
		if _, err := m.Enqueue(ctx, msg, outs); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
	}
	mustEnq(mkMsg("msg_dl", "route_dl", "", core.MessageStatusQueued),
		mkOutbox("ob_dl_a", "msg_dl", "ch_a", core.OutboxStatusPending),
		mkOutbox("ob_dl_b", "msg_dl", "ch_b", core.OutboxStatusPending),
		mkOutbox("ob_dl_c", "msg_dl", "ch_c", core.OutboxStatusPending),
	)
	mustEnq(mkMsg("msg_dl2", "route_dl", "", core.MessageStatusQueued),
		mkOutbox("ob_dl_d", "msg_dl2", "ch_a", core.OutboxStatusPending),
	)

	// 两行死信（updated_at 一后一先）、一行成功、一行重试中（pending）。
	if err := m.Fail(ctx, "ob_dl_a", store.FailRecord{LastError: "boom-a", Retry: false}, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("Fail ob_dl_a: %v", err)
	}
	if err := m.Fail(ctx, "ob_dl_b", store.FailRecord{LastError: "boom-b", Retry: false}, now.Add(-1*time.Hour)); err != nil {
		t.Fatalf("Fail ob_dl_b: %v", err)
	}
	if err := m.Complete(ctx, "ob_dl_c", "ext", now); err != nil {
		t.Fatalf("Complete ob_dl_c: %v", err)
	}
	if err := m.Fail(ctx, "ob_dl_d", store.FailRecord{LastError: "retry", Retry: true, NextAttemptAt: now.Add(time.Hour)}, now); err != nil {
		t.Fatalf("Fail ob_dl_d: %v", err)
	}

	// 只列 dead，updated_at 新→旧：ob_dl_b → ob_dl_a。
	list, total, err := m.ListDeadDeliveries(ctx, 0, 0)
	if err != nil {
		t.Fatalf("ListDeadDeliveries: %v", err)
	}
	if total != 2 || len(list) != 2 || list[0].ID != "ob_dl_b" || list[1].ID != "ob_dl_a" {
		t.Fatalf("死信应 ob_dl_b, ob_dl_a total=2, got %+v total=%d", list, total)
	}
	head := list[0]
	if head.MessageID != "msg_dl" || head.ChannelID != "ch_b" || head.ProviderID != "test-provider" ||
		head.Status != core.OutboxStatusDead || head.LastError != "boom-b" ||
		head.MaxAttempts != 3 || head.CreatedAt.IsZero() || head.UpdatedAt.IsZero() {
		t.Fatalf("死信字段回读错误: %+v", head)
	}

	// 分页：limit=1 两页各 1 条，total 恒 2；offset 越界空页。
	p1, t1, err := m.ListDeadDeliveries(ctx, 1, 0)
	if err != nil || t1 != 2 || len(p1) != 1 || p1[0].ID != "ob_dl_b" {
		t.Fatalf("死信第 1 页应 ob_dl_b total=2, got %+v total=%d err=%v", p1, t1, err)
	}
	p2, t2, err := m.ListDeadDeliveries(ctx, 1, 1)
	if err != nil || t2 != 2 || len(p2) != 1 || p2[0].ID != "ob_dl_a" {
		t.Fatalf("死信第 2 页应 ob_dl_a total=2, got %+v total=%d err=%v", p2, t2, err)
	}
	p3, t3, err := m.ListDeadDeliveries(ctx, 1, 2)
	if err != nil || t3 != 2 || len(p3) != 0 {
		t.Fatalf("offset 越界应空页 total=2, got %+v total=%d err=%v", p3, t3, err)
	}

	// ReplayDead 整消息重置后，该消息死信清空（剩 msg_dl2 无死信 → 全空）。
	if _, err := m.ReplayDead(ctx, "msg_dl", now); err != nil {
		t.Fatalf("ReplayDead: %v", err)
	}
	after, tAfter, err := m.ListDeadDeliveries(ctx, 0, 0)
	if err != nil || tAfter != 0 || len(after) != 0 {
		t.Fatalf("重放后死信应为空 total=0, got %+v total=%d err=%v", after, tAfter, err)
	}
}

// TestQueueDepth 验证队列深度快照语义：depth = pending+waiting（不含在飞与终态），
// oldestAgeSeconds = now - MIN(next_attempt_at)（未来调度/空队列钳 0）。
func TestQueueDepth(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()
	mustEnq := func(msg store.MessageRecord, outs ...store.OutboxRecord) {
		t.Helper()
		if _, err := m.Enqueue(ctx, msg, outs); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
	}

	// 空队列 → (0, 0)。
	depth, age, err := m.QueueDepth(ctx)
	if err != nil || depth != 0 || age != 0 {
		t.Fatalf("空队列应 (0, 0), got (%d, %d) err=%v", depth, age, err)
	}

	t0 := time.Now()
	obP := mkOutbox("ob_qd_p", "msg_qd", "ch_p", core.OutboxStatusPending)
	obP.NextAttemptAt = t0.Add(-10 * time.Second)
	obW := mkOutbox("ob_qd_w", "msg_qd", "ch_w", core.OutboxStatusWaiting)
	obW.NextAttemptAt = t0.Add(-2 * time.Second)
	obF := mkOutbox("ob_qd_f", "msg_qd", "ch_f", core.OutboxStatusPending)
	obF.NextAttemptAt = t0.Add(time.Hour)
	obL := mkOutbox("ob_qd_l", "msg_qd", "ch_l", core.OutboxStatusLeased)
	obOK := mkOutbox("ob_qd_ok", "msg_qd", "ch_ok", core.OutboxStatusSucceeded)
	obD := mkOutbox("ob_qd_d", "msg_qd", "ch_d", core.OutboxStatusDead)
	obS := mkOutbox("ob_qd_s", "msg_qd", "ch_s", core.OutboxStatusSuppressed)
	mustEnq(mkMsg("msg_qd", "route_qd", "", core.MessageStatusQueued), obP, obW, obF, obL, obOK, obD, obS)

	depth, age, err = m.QueueDepth(ctx)
	if err != nil {
		t.Fatalf("QueueDepth: %v", err)
	}
	if depth != 3 {
		t.Fatalf("depth 应 3（pending+waiting）, got %d", depth)
	}
	if age < 9 || age > 30 {
		t.Fatalf("oldest age 应≈10s, got %d", age)
	}
}

// TestListMessageSummaries 验证摘要视图：字段与全量一致、过滤/排序/分页同 ListMessages。
func TestListMessageSummaries(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	mustEnq := func(msg store.MessageRecord, outs ...store.OutboxRecord) {
		t.Helper()
		if _, err := m.Enqueue(ctx, msg, outs); err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
	}
	m1 := mkMsg("msg_s1", "route_s", "k1", core.MessageStatusQueued)
	m2 := mkMsg("msg_s2", "route_s", "k2", core.MessageStatusSent)
	m2.CreatedAt = time.Now().Add(time.Minute) // 更新 → 排最前
	m3 := mkMsg("msg_s3", "route_other", "k3", core.MessageStatusQueued)
	mustEnq(m1, mkOutbox("ob_s1", "msg_s1", "ch_a", core.OutboxStatusPending))
	mustEnq(m2, mkOutbox("ob_s2", "msg_s2", "ch_a", core.OutboxStatusSucceeded))
	mustEnq(m3, mkOutbox("ob_s3", "msg_s3", "ch_a", core.OutboxStatusPending))

	// 全量 vs 摘要逐字段一致；created_at 新→旧。
	sums, err := m.ListMessageSummaries(ctx, store.MessageFilter{RouteID: "route_s"})
	if err != nil || len(sums) != 2 {
		t.Fatalf("ListMessageSummaries: %d 条 err=%v", len(sums), err)
	}
	full, err := m.ListMessages(ctx, store.MessageFilter{RouteID: "route_s"})
	if err != nil || len(full) != 2 {
		t.Fatalf("ListMessages: %d 条 err=%v", len(full), err)
	}
	for i := range sums {
		sm, fm := sums[i], full[i]
		if sm.ID != fm.ID || sm.RouteID != fm.RouteID || sm.Status != fm.Status ||
			sm.Priority != fm.Priority || sm.IdempotencyKey != fm.IdempotencyKey ||
			!sm.CreatedAt.Equal(fm.CreatedAt) || !sm.UpdatedAt.Equal(fm.UpdatedAt) {
			t.Fatalf("摘要与全量不一致 [%d]:\n got %+v\nwant %+v", i, sm, fm)
		}
	}
	if sums[0].ID != "msg_s2" || sums[1].ID != "msg_s1" {
		t.Fatalf("摘要应 msg_s2, msg_s1（created_at desc）, got %+v", sums)
	}

	// status 过滤。
	byStatus, err := m.ListMessageSummaries(ctx, store.MessageFilter{Status: core.MessageStatusQueued})
	if err != nil || len(byStatus) != 2 {
		t.Fatalf("status 过滤: %d 条 err=%v", len(byStatus), err)
	}

	// 分页与越界空切片。
	page, err := m.ListMessageSummaries(ctx, store.MessageFilter{RouteID: "route_s", Limit: 1, Offset: 1})
	if err != nil || len(page) != 1 || page[0].ID != "msg_s1" {
		t.Fatalf("分页应 msg_s1, got %+v err=%v", page, err)
	}
	over, err := m.ListMessageSummaries(ctx, store.MessageFilter{RouteID: "route_s", Limit: 10, Offset: 99})
	if err != nil || over == nil || len(over) != 0 {
		t.Fatalf("offset 越界应空切片, got %+v err=%v", over, err)
	}
}

// TestListRunsPage 验证运行分页：total 为路由下总数、created_at 新→旧、分页语义。
func TestListRunsPage(t *testing.T) {
	ctx := context.Background()
	m := newTestStore()

	mkRun := func(id, routeID string, ago time.Duration) store.RunRecord {
		ts := time.Now().Add(-ago)
		return store.RunRecord{
			ID: id, RouteID: routeID, MessageID: "msg_r",
			Status: core.RunStatusSucceeded, CreatedAt: ts, UpdatedAt: ts,
		}
	}
	for _, r := range []store.RunRecord{
		mkRun("run_1", "route_r", 3*time.Minute),
		mkRun("run_2", "route_r", 1*time.Minute),
		mkRun("run_3", "route_other", 2*time.Minute),
	} {
		if err := m.CreateRun(ctx, r); err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
	}

	items, total, err := m.ListRunsPage(ctx, "route_r", 0, 0)
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("ListRunsPage(route_r) = %d 条 total=%d err=%v", len(items), total, err)
	}
	if items[0].ID != "run_2" || items[1].ID != "run_1" {
		t.Fatalf("运行应 run_2, run_1（created_at desc）, got %+v", items)
	}

	p, tp, err := m.ListRunsPage(ctx, "route_r", 1, 1)
	if err != nil || tp != 2 || len(p) != 1 || p[0].ID != "run_1" {
		t.Fatalf("第 2 页应 run_1 total=2, got %+v total=%d err=%v", p, tp, err)
	}
	over, to, err := m.ListRunsPage(ctx, "route_r", 1, 9)
	if err != nil || to != 2 || len(over) != 0 {
		t.Fatalf("offset 越界应空页 total=2, got %+v total=%d err=%v", over, to, err)
	}
	all, ta, err := m.ListRunsPage(ctx, "", 0, 0)
	if err != nil || ta != 3 || len(all) != 3 {
		t.Fatalf("ListRunsPage(全部) = %d 条 total=%d err=%v", len(all), ta, err)
	}
}
