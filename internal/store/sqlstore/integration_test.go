package sqlstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// 环境变量门控：为空则跳过。
func skipIfNoDSN(t *testing.T, envKey string) string {
	t.Helper()
	dsn := os.Getenv(envKey)
	if dsn == "" {
		t.Skipf("环境变量 %s 为空，跳过集成测试", envKey)
	}
	// 安全护栏：集成测试会清空所连库的全部表（cleanupTables），严禁指向
	// 生产/演示库 —— DSN 必须显式指向名字含 "test" 的专用测试库；
	// 明确要拿非 test 库当测试库时，必须同时设 HERALD_TEST_ALLOW_WIPE=1
	// 显式豁免（日志大声警告；被清空勿怨）。
	if !strings.Contains(strings.ToLower(dsn), "test") {
		if os.Getenv("HERALD_TEST_ALLOW_WIPE") != "1" {
			t.Fatalf("拒绝执行：%s 指向的库名不含 \"test\"，集成测试会清空全部表数据。"+
				"请使用专用测试库（如 herald_test/herald_test），或显式设 HERALD_TEST_ALLOW_WIPE=1 豁免。DSN=%s", envKey, dsn)
		}
		t.Logf("⚠️ HERALD_TEST_ALLOW_WIPE=1：即将清空非 test 库的全部表 —— %s=%s", envKey, dsn)
	}
	return dsn
}

// openTestStore 打开并迁移测试库。
func openTestStore(t *testing.T, driver, dsn string) store.Store {
	t.Helper()
	s, err := Open(driver, dsn)
	if err != nil {
		t.Fatalf("Open(%s): %v", driver, err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return s
}

// TestRebind 单测方言重绑：? → $n、反引号标识符 → postgres 双引号（无需 DSN）。
func TestRebind(t *testing.T) {
	got := rebind("SELECT `key`, `value` FROM settings WHERE `key` = ? AND updated_at > ?")
	want := `SELECT "key", "value" FROM settings WHERE "key" = $1 AND updated_at > $2`
	if got != want {
		t.Fatalf("rebind:\n got %q\nwant %q", got, want)
	}
	if got := rebind("SELECT 1"); got != "SELECT 1" {
		t.Fatalf("rebind 无占位符应原样返回, got %q", got)
	}
}

// cleanupTables 清空测试表（测试间隔离）。
func cleanupTables(t *testing.T, s store.Store) {
	t.Helper()
	// 通过 SQL 清理。用 type assertion 获取底层 *SQLStore。
	sqls, ok := s.(*SQLStore)
	if !ok {
		return
	}
	for _, table := range []string{"delivery_attempts", "outbox", "messages", "node_runs", "runs", "routes", "channels", "audit_events",
		"users", "sessions", "api_keys", "settings", "plugin_sources", "assets"} {
		if _, err := sqls.db.Exec("DELETE FROM " + table); err != nil {
			t.Fatalf("清空 %s: %v", table, err)
		}
	}
}

// mustEnqueue 入队并断言成功。
func mustEnqueue(t *testing.T, s store.Store, msg store.MessageRecord, outs ...store.OutboxRecord) {
	t.Helper()
	if _, err := s.Enqueue(context.Background(), msg, outs); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
}

// findOutbox 在聚合视图中按 ID 找投递行。
func findOutbox(t *testing.T, detail *store.MessageDetail, id string) store.OutboxRecord {
	t.Helper()
	for _, ob := range detail.Deliveries {
		if ob.ID == id {
			return ob
		}
	}
	t.Fatalf("投递 %s 不存在于聚合视图", id)
	return store.OutboxRecord{}
}

// ---------------------------------------------------------------------------
// 契约断言（与 memstore_test.go 同一组）
// ---------------------------------------------------------------------------

func runContractTests(t *testing.T, s store.Store) {
	ctx := context.Background()
	cleanupTables(t, s)

	now := time.Now()

	// mkMsg / mkOutbox 构造测试行：时间戳统一用本用例的基准时刻 now ——
	// Claim(now) 以 next_attempt_at <= now 判定，若行时间自取 time.Now()
	// 会晚于认领时刻，导致认领为空（时间相关的不稳定用例）。
	mkMsg := func(id, routeID, idemKey string, policy json.RawMessage) store.MessageRecord {
		return store.MessageRecord{
			ID:             id,
			RouteID:        routeID,
			IdempotencyKey: idemKey,
			Targets:        []core.Target{{Kind: "user", ID: "u1"}},
			Payload:        map[string]any{"title": "hello"},
			Variables:      map[string]string{"env": "test"},
			Priority:       core.PriorityNormal,
			TTL:            time.Hour,
			Policy:         policy,
			Status:         core.MessageStatusQueued,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	}
	mkOutbox := func(id, msgID, channelID string, seq int, status string) store.OutboxRecord {
		return store.OutboxRecord{
			ID:             id,
			MessageID:      msgID,
			ChannelID:      channelID,
			ProviderID:     "test-provider",
			PluginVersion:  "1.0.0",
			ConfigSnapshot: json.RawMessage(`{"key":"val"}`),
			Target:         "user:u1",
			Seq:            seq,
			Status:         status,
			MaxAttempts:    3,
			NextAttemptAt:  now,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	}

	t.Run("EnqueueIdempotent", func(t *testing.T) {
		msg := store.MessageRecord{
			ID: "msg_it_001", RouteID: "route_001", IdempotencyKey: "idem-it-1",
			Targets:  []core.Target{{Kind: "user", ID: "u1"}},
			Payload:  map[string]any{"title": "hello"},
			Priority: core.PriorityNormal, TTL: time.Hour,
			Status: core.MessageStatusQueued, CreatedAt: now, UpdatedAt: now,
		}
		outs := []store.OutboxRecord{{
			ID: "ob_it_001", MessageID: "msg_it_001", ChannelID: "ch_001",
			ProviderID: "p1", PluginVersion: "1.0",
			ConfigSnapshot: json.RawMessage(`{}`), Target: "u:u1",
			Status: core.OutboxStatusPending, MaxAttempts: 3,
			NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
		}}
		res, err := s.Enqueue(ctx, msg, outs)
		if err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		if !res.Created || res.MessageID != "msg_it_001" {
			t.Fatalf("Enqueue: got %+v", res)
		}

		// 幂等重复。
		msg2 := msg
		msg2.ID = "msg_it_002"
		outs2 := []store.OutboxRecord{{
			ID: "ob_it_002", MessageID: "msg_it_002", ChannelID: "ch_001",
			ProviderID: "p1", PluginVersion: "1.0",
			ConfigSnapshot: json.RawMessage(`{}`), Target: "u:u1",
			Status: core.OutboxStatusPending, MaxAttempts: 3,
			NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
		}}
		res2, err := s.Enqueue(ctx, msg2, outs2)
		if err != nil {
			t.Fatalf("Enqueue 幂等: %v", err)
		}
		if res2.Created || res2.MessageID != "msg_it_001" {
			t.Fatalf("幂等: got %+v", res2)
		}
	})

	t.Run("ClaimAndComplete", func(t *testing.T) {
		claimed, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(claimed) != 1 {
			t.Fatalf("应认领 1 条, got %d", len(claimed))
		}
		if claimed[0].Status != core.OutboxStatusLeased {
			t.Fatalf("应为 leased, got %s", claimed[0].Status)
		}

		if err := s.Complete(ctx, claimed[0].ID, "ext-1", now); err != nil {
			t.Fatalf("Complete: %v", err)
		}

		detail, err := s.GetMessage(ctx, "msg_it_001")
		if err != nil {
			t.Fatalf("GetMessage: %v", err)
		}
		if detail.Message.Status != core.MessageStatusSent {
			t.Fatalf("应为 sent, got %s", detail.Message.Status)
		}
	})

	t.Run("ClaimConcurrentNoDuplicate", func(t *testing.T) {
		cleanupTables(t, s)
		msg := store.MessageRecord{
			ID: "msg_it_cc", RouteID: "route_001",
			Targets:  []core.Target{{Kind: "user", ID: "u1"}},
			Payload:  map[string]any{"title": "cc"},
			Priority: core.PriorityNormal, TTL: time.Hour,
			Status: core.MessageStatusQueued, CreatedAt: now, UpdatedAt: now,
		}
		outs := []store.OutboxRecord{{
			ID: "ob_it_cc", MessageID: "msg_it_cc", ChannelID: "ch_001",
			ProviderID: "p1", PluginVersion: "1.0",
			ConfigSnapshot: json.RawMessage(`{}`), Target: "u:u1",
			Status: core.OutboxStatusPending, MaxAttempts: 3,
			NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
		}}
		if _, err := s.Enqueue(ctx, msg, outs); err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		results := make(chan int, 2)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				claimed, err := s.Claim(ctx, "worker", now, time.Minute, 10, nil)
				if err != nil {
					results <- -1
					return
				}
				results <- len(claimed)
			}()
		}
		wg.Wait()
		close(results)
		total := 0
		for n := range results {
			total += n
		}
		if total != 1 {
			t.Fatalf("并发 Claim 总认领数应为 1, got %d", total)
		}
	})

	t.Run("FailAndReplayDead", func(t *testing.T) {
		cleanupTables(t, s)
		msg := store.MessageRecord{
			ID: "msg_it_fail", RouteID: "route_001",
			Targets:  []core.Target{{Kind: "user", ID: "u1"}},
			Payload:  map[string]any{"title": "fail"},
			Priority: core.PriorityNormal, TTL: time.Hour,
			Status: core.MessageStatusQueued, CreatedAt: now, UpdatedAt: now,
		}
		outs := []store.OutboxRecord{{
			ID: "ob_it_fail", MessageID: "msg_it_fail", ChannelID: "ch_001",
			ProviderID: "p1", PluginVersion: "1.0",
			ConfigSnapshot: json.RawMessage(`{}`), Target: "u:u1",
			Status: core.OutboxStatusPending, MaxAttempts: 3,
			NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
		}}
		if _, err := s.Enqueue(ctx, msg, outs); err != nil {
			t.Fatal(err)
		}

		// Fail(retry=false) → dead。
		if err := s.Fail(ctx, "ob_it_fail", store.FailRecord{LastError: "err", Retry: false}, now); err != nil {
			t.Fatalf("Fail: %v", err)
		}
		detail, _ := s.GetMessage(ctx, "msg_it_fail")
		if detail.Message.Status != core.MessageStatusFailed {
			t.Fatalf("应为 failed, got %s", detail.Message.Status)
		}

		// ReplayDead。
		count, err := s.ReplayDead(ctx, "msg_it_fail", now)
		if err != nil {
			t.Fatalf("ReplayDead: %v", err)
		}
		if count != 1 {
			t.Fatalf("应重置 1 条, got %d", count)
		}
		detail, _ = s.GetMessage(ctx, "msg_it_fail")
		if detail.Message.Status != core.MessageStatusSending {
			t.Fatalf("ReplayDead 后应为 sending, got %s", detail.Message.Status)
		}
	})

	t.Run("ChannelCRUD", func(t *testing.T) {
		cleanupTables(t, s)
		ch := store.ChannelRecord{
			ID: "ch_it_001", ProviderID: "p1", Name: "测试渠道",
			Config: json.RawMessage(`{"k":"v"}`), Enabled: true, Version: 1,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := s.CreateChannel(ctx, ch); err != nil {
			t.Fatalf("CreateChannel: %v", err)
		}
		if err := s.CreateChannel(ctx, ch); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("应返回 ErrConflict, got %v", err)
		}
		got, err := s.GetChannel(ctx, "ch_it_001")
		if err != nil {
			t.Fatalf("GetChannel: %v", err)
		}
		if got.Name != "测试渠道" {
			t.Fatalf("Name: %s", got.Name)
		}
		if err := s.DeleteChannel(ctx, "ch_it_001"); err != nil {
			t.Fatalf("DeleteChannel: %v", err)
		}
	})

	t.Run("DeleteChannelReferenceProtection", func(t *testing.T) {
		cleanupTables(t, s)
		ch := store.ChannelRecord{ID: "ch_it_ref", ProviderID: "p", Name: "c", Enabled: true, Version: 1}
		if err := s.CreateChannel(ctx, ch); err != nil {
			t.Fatal(err)
		}
		route := store.RouteRecord{ID: "route_it_ref", Name: "r", StrategyJSON: json.RawMessage(`fanout`), ChannelIDs: []string{"ch_it_ref"}, Enabled: true, Version: 1}
		if err := s.CreateRoute(ctx, route); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteChannel(ctx, "ch_it_ref"); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("被引用时应返回 ErrConflict, got %v", err)
		}
	})

	// -----------------------------------------------------------------------
	// M3 新语义：policy/seq 落库回读、failover 链、quorum、suppressed 聚合、
	// RefundAttempt、Claim 排除渠道
	// -----------------------------------------------------------------------

	t.Run("PolicyAndSeqRoundTrip", func(t *testing.T) {
		cleanupTables(t, s)
		policy := json.RawMessage(`{"type":"failover","order":["ch_001","ch_002"]}`)
		msg := mkMsg("msg_it_ps", "route_001", "", policy)
		outs := []store.OutboxRecord{
			mkOutbox("ob_it_ps_1", "msg_it_ps", "ch_001", 5, core.OutboxStatusPending),
			mkOutbox("ob_it_ps_2", "msg_it_ps", "ch_002", 6, core.OutboxStatusWaiting),
		}
		mustEnqueue(t, s, msg, outs...)

		// 回读 policy 与 seq。
		detail, err := s.GetMessage(ctx, "msg_it_ps")
		if err != nil {
			t.Fatalf("GetMessage: %v", err)
		}
		if string(detail.Message.Policy) != string(policy) {
			t.Fatalf("policy 应原样回读 %s, got %s", policy, detail.Message.Policy)
		}
		if got := findOutbox(t, detail, "ob_it_ps_1"); got.Seq != 5 {
			t.Fatalf("ob_it_ps_1 seq 应为 5, got %d", got.Seq)
		}
		if got := findOutbox(t, detail, "ob_it_ps_2"); got.Seq != 6 || got.Status != core.OutboxStatusWaiting {
			t.Fatalf("ob_it_ps_2 应为 waiting/seq=6, got %s/%d", got.Status, got.Seq)
		}

		// 认领返回的行带 seq。
		claimed, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(claimed) != 1 || claimed[0].ID != "ob_it_ps_1" || claimed[0].Seq != 5 {
			t.Fatalf("认领行应为 ob_it_ps_1/seq=5, got %+v", claimed)
		}

		// 路由 StrategyJSON：新 JSON 形式原样回读。
		rJSON := json.RawMessage(`{"type":"quorum","k":2,"order":["ch_001"]}`)
		if err := s.CreateRoute(ctx, store.RouteRecord{
			ID: "route_it_ps", Name: "r", StrategyJSON: rJSON,
			ChannelIDs: []string{"ch_001"}, Enabled: true, Version: 1,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("CreateRoute: %v", err)
		}
		got, err := s.GetRoute(ctx, "route_it_ps")
		if err != nil {
			t.Fatalf("GetRoute: %v", err)
		}
		if string(got.StrategyJSON) != string(rJSON) {
			t.Fatalf("StrategyJSON 应原样回读 %s, got %s", rJSON, got.StrategyJSON)
		}

		// 旧字符串行（"fanout" 无引号）照读，core.ParseStrategy 兼容。
		if err := s.CreateRoute(ctx, store.RouteRecord{
			ID: "route_it_legacy", Name: "legacy", StrategyJSON: json.RawMessage(`fanout`),
			ChannelIDs: []string{"ch_001"}, Enabled: true, Version: 1,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("CreateRoute 旧格式: %v", err)
		}
		gotL, err := s.GetRoute(ctx, "route_it_legacy")
		if err != nil {
			t.Fatalf("GetRoute 旧格式: %v", err)
		}
		if string(gotL.StrategyJSON) != "fanout" {
			t.Fatalf("旧字符串行应照读 fanout, got %s", gotL.StrategyJSON)
		}
		if st, err := core.ParseStrategy(gotL.StrategyJSON); err != nil || st.Type != core.StrategyFanout {
			t.Fatalf("ParseStrategy 旧格式: %v, %+v", err, st)
		}

		// ListRoutes 同样回读。
		routes, err := s.ListRoutes(ctx)
		if err != nil {
			t.Fatalf("ListRoutes: %v", err)
		}
		if len(routes) != 2 {
			t.Fatalf("应有 2 条路由, got %d", len(routes))
		}
	})

	t.Run("FailoverChain", func(t *testing.T) {
		cleanupTables(t, s)
		policy := json.RawMessage(`{"type":"failover","order":["ch_001","ch_002","ch_003"]}`)
		msg := mkMsg("msg_it_fo", "route_001", "", policy)
		mustEnqueue(t, s, msg,
			mkOutbox("ob_it_fo_0", "msg_it_fo", "ch_001", 0, core.OutboxStatusPending),
			mkOutbox("ob_it_fo_1", "msg_it_fo", "ch_002", 1, core.OutboxStatusWaiting),
			mkOutbox("ob_it_fo_2", "msg_it_fo", "ch_003", 2, core.OutboxStatusWaiting),
		)

		// 认领只拿走 pending 的链头。
		claimed, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(claimed) != 1 || claimed[0].ID != "ob_it_fo_0" || claimed[0].Seq != 0 {
			t.Fatalf("链头应为 ob_it_fo_0/seq=0, got %+v", claimed)
		}

		// 链头彻底失败 → waiting 算在途 → sending。
		if err := s.Fail(ctx, "ob_it_fo_0", store.FailRecord{LastError: "boom", Retry: false}, now); err != nil {
			t.Fatalf("Fail 链头: %v", err)
		}
		detail, _ := s.GetMessage(ctx, "msg_it_fo")
		if detail.Message.Status != core.MessageStatusSending {
			t.Fatalf("waiting 算在途, 应为 sending, got %s", detail.Message.Status)
		}

		// 激活 seq=1。
		ok, err := s.ActivateNext(ctx, "msg_it_fo", 0, now)
		if err != nil || !ok {
			t.Fatalf("ActivateNext(0): ok=%v err=%v", ok, err)
		}
		detail, _ = s.GetMessage(ctx, "msg_it_fo")
		ob1 := findOutbox(t, detail, "ob_it_fo_1")
		if ob1.Status != core.OutboxStatusPending {
			t.Fatalf("ob_it_fo_1 应激活为 pending, got %s", ob1.Status)
		}
		if ob1.NextAttemptAt.UnixMilli() != now.UnixMilli() {
			t.Fatalf("激活后 next_attempt_at 应为 now, got %v", ob1.NextAttemptAt)
		}
		if ob1.LeaseOwner != "" || ob1.LeaseUntil != nil {
			t.Fatalf("激活后应清 lease, got owner=%q until=%v", ob1.LeaseOwner, ob1.LeaseUntil)
		}

		// 认领激活行并成功 → failover 链成功。
		claimed2, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil)
		if err != nil {
			t.Fatalf("Claim 激活行: %v", err)
		}
		if len(claimed2) != 1 || claimed2[0].ID != "ob_it_fo_1" {
			t.Fatalf("应认领 ob_it_fo_1, got %+v", claimed2)
		}
		if err := s.Complete(ctx, "ob_it_fo_1", "ext-fo", now); err != nil {
			t.Fatalf("Complete: %v", err)
		}

		// 成功后抑制剩余后备。
		n, err := s.SuppressWaiting(ctx, "msg_it_fo", now)
		if err != nil {
			t.Fatalf("SuppressWaiting: %v", err)
		}
		if n != 1 {
			t.Fatalf("应抑制 1 条后备, got %d", n)
		}
		detail, _ = s.GetMessage(ctx, "msg_it_fo")
		ob2 := findOutbox(t, detail, "ob_it_fo_2")
		if ob2.Status != core.OutboxStatusSuppressed {
			t.Fatalf("ob_it_fo_2 应为 suppressed, got %s", ob2.Status)
		}
		if ob2.NextAttemptAt.UnixMilli() != 0 {
			t.Fatalf("suppressed 后 next 应为 0, got %v", ob2.NextAttemptAt)
		}

		// 聚合：有 dead、有 succeeded、有 suppressed → 策略性成功 sent。
		if detail.Message.Status != core.MessageStatusSent {
			t.Fatalf("成功且存在 suppressed 应为 sent, got %s", detail.Message.Status)
		}
		if cnt, err := s.CountSucceeded(ctx, "msg_it_fo"); err != nil || cnt != 1 {
			t.Fatalf("CountSucceeded 应为 1, got %d err=%v", cnt, err)
		}

		// 链上已无后备。
		ok, err = s.ActivateNext(ctx, "msg_it_fo", 2, now)
		if err != nil || ok {
			t.Fatalf("链尽应返回 false, ok=%v err=%v", ok, err)
		}
	})

	t.Run("QuorumCountAndSuppressedAgg", func(t *testing.T) {
		cleanupTables(t, s)
		policy := json.RawMessage(`{"type":"quorum","k":2}`)
		msg := mkMsg("msg_it_q", "route_001", "", policy)
		mustEnqueue(t, s, msg,
			mkOutbox("ob_it_q_1", "msg_it_q", "ch_001", 0, core.OutboxStatusPending),
			mkOutbox("ob_it_q_2", "msg_it_q", "ch_002", 0, core.OutboxStatusPending),
			mkOutbox("ob_it_q_3", "msg_it_q", "ch_003", 0, core.OutboxStatusPending),
		)

		// 三个都认领（quorum 全发）。
		claimed, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(claimed) != 3 {
			t.Fatalf("quorum 应认领 3 条, got %d", len(claimed))
		}

		// k=2 成功即达标。
		if err := s.Complete(ctx, "ob_it_q_1", "e1", now); err != nil {
			t.Fatalf("Complete 1: %v", err)
		}
		if err := s.Complete(ctx, "ob_it_q_2", "e2", now); err != nil {
			t.Fatalf("Complete 2: %v", err)
		}
		if cnt, err := s.CountSucceeded(ctx, "msg_it_q"); err != nil || cnt != 2 {
			t.Fatalf("CountSucceeded 应为 2, got %d err=%v", cnt, err)
		}

		// 达标后把在飞的第三次尝试策略性抑制（不算失败）。
		if err := s.Fail(ctx, "ob_it_q_3", store.FailRecord{Suppress: true, LastError: "quorum satisfied"}, now); err != nil {
			t.Fatalf("Fail suppress: %v", err)
		}
		detail, _ := s.GetMessage(ctx, "msg_it_q")
		ob3 := findOutbox(t, detail, "ob_it_q_3")
		if ob3.Status != core.OutboxStatusSuppressed {
			t.Fatalf("ob_it_q_3 应为 suppressed, got %s", ob3.Status)
		}
		if ob3.NextAttemptAt.UnixMilli() != 0 || ob3.LeaseOwner != "" || ob3.LeaseUntil != nil {
			t.Fatalf("suppressed 落账形态错误: next=%v owner=%q until=%v",
				ob3.NextAttemptAt, ob3.LeaseOwner, ob3.LeaseUntil)
		}
		if ob3.Attempts != 1 {
			t.Fatalf("Suppress 不回退 attempts, 应为 1, got %d", ob3.Attempts)
		}
		if detail.Message.Status != core.MessageStatusSent {
			t.Fatalf("成功且存在 suppressed 应为 sent, got %s", detail.Message.Status)
		}
	})

	t.Run("SuppressWaitingCoversUntriedPending", func(t *testing.T) {
		cleanupTables(t, s)
		msg := mkMsg("msg_it_sw", "route_001", "", nil)
		untried := mkOutbox("ob_it_sw_2", "msg_it_sw", "ch_002", 2, core.OutboxStatusPending)
		untried.NextAttemptAt = now.Add(time.Hour) // 未到点，不会被认领 → 保持 attempts=0
		mustEnqueue(t, s, msg,
			mkOutbox("ob_it_sw_1", "msg_it_sw", "ch_001", 1, core.OutboxStatusWaiting),
			untried,
			mkOutbox("ob_it_sw_3", "msg_it_sw", "ch_003", 3, core.OutboxStatusPending),
		)
		// 只有 ob_it_sw_3 到点被认领（attempts=1），放回 pending 模拟重试中。
		claimed, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(claimed) != 1 || claimed[0].ID != "ob_it_sw_3" {
			t.Fatalf("应只认领 ob_it_sw_3, got %+v", claimed)
		}
		if err := s.Fail(ctx, "ob_it_sw_3", store.FailRecord{LastError: "retry", Retry: true, NextAttemptAt: now.Add(time.Minute)}, now); err != nil {
			t.Fatalf("Fail retry: %v", err)
		}

		n, err := s.SuppressWaiting(ctx, "msg_it_sw", now)
		if err != nil {
			t.Fatalf("SuppressWaiting: %v", err)
		}
		if n != 2 {
			t.Fatalf("应抑制 waiting + 未尝试 pending 共 2 条, got %d", n)
		}
		detail, _ := s.GetMessage(ctx, "msg_it_sw")
		if ob := findOutbox(t, detail, "ob_it_sw_3"); ob.Status != core.OutboxStatusPending {
			t.Fatalf("已尝试 pending 不应被抑制, got %s", ob.Status)
		}
		if ob := findOutbox(t, detail, "ob_it_sw_1"); ob.Status != core.OutboxStatusSuppressed {
			t.Fatalf("waiting 应被抑制, got %s", ob.Status)
		}
		if ob := findOutbox(t, detail, "ob_it_sw_2"); ob.Status != core.OutboxStatusSuppressed {
			t.Fatalf("未尝试 pending 应被抑制, got %s", ob.Status)
		}

		// 只剩已尝试 pending 在途 → sending；再死信 → 全结束无成功 → failed。
		if detail.Message.Status != core.MessageStatusSending {
			t.Fatalf("应为 sending, got %s", detail.Message.Status)
		}
		if err := s.Fail(ctx, "ob_it_sw_3", store.FailRecord{LastError: "dead", Retry: false}, now); err != nil {
			t.Fatalf("Fail dead: %v", err)
		}
		detail, _ = s.GetMessage(ctx, "msg_it_sw")
		if detail.Message.Status != core.MessageStatusFailed {
			t.Fatalf("无成功全结束应为 failed, got %s", detail.Message.Status)
		}
	})

	t.Run("FailSuppressAndRefundAttempt", func(t *testing.T) {
		cleanupTables(t, s)
		msg := mkMsg("msg_it_sf", "route_001", "", nil)
		mustEnqueue(t, s, msg,
			mkOutbox("ob_it_sf_1", "msg_it_sf", "ch_001", 0, core.OutboxStatusPending),
			mkOutbox("ob_it_sf_2", "msg_it_sf", "ch_002", 0, core.OutboxStatusPending),
			mkOutbox("ob_it_sf_3", "msg_it_sf", "ch_003", 0, core.OutboxStatusPending),
		)

		claimed, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil)
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if len(claimed) != 3 {
			t.Fatalf("应认领 3 条, got %d", len(claimed))
		}

		// Suppress：→ suppressed、next=0、清 lease、attempts 不回退。
		if err := s.Fail(ctx, "ob_it_sf_1", store.FailRecord{Suppress: true, LastError: "q satisfied"}, now); err != nil {
			t.Fatalf("Fail suppress: %v", err)
		}
		detail, _ := s.GetMessage(ctx, "msg_it_sf")
		ob1 := findOutbox(t, detail, "ob_it_sf_1")
		if ob1.Status != core.OutboxStatusSuppressed || ob1.NextAttemptAt.UnixMilli() != 0 ||
			ob1.LeaseOwner != "" || ob1.LeaseUntil != nil || ob1.Attempts != 1 {
			t.Fatalf("Suppress 落账错误: %+v", ob1)
		}

		// RefundAttempt：限流拦截回退 attempts，重排队。
		if err := s.Fail(ctx, "ob_it_sf_2", store.FailRecord{
			LastError: "rate limited", Retry: true,
			NextAttemptAt: now.Add(time.Minute), RefundAttempt: true,
		}, now); err != nil {
			t.Fatalf("Fail refund: %v", err)
		}
		detail, _ = s.GetMessage(ctx, "msg_it_sf")
		ob2 := findOutbox(t, detail, "ob_it_sf_2")
		if ob2.Status != core.OutboxStatusPending || ob2.Attempts != 0 {
			t.Fatalf("RefundAttempt 后应为 pending/attempts=0, got %s/%d", ob2.Status, ob2.Attempts)
		}

		// Suppress + RefundAttempt：回退 attempts 与 Suppress 正交（与 memstore 一致）。
		if err := s.Fail(ctx, "ob_it_sf_3", store.FailRecord{Suppress: true, RefundAttempt: true}, now); err != nil {
			t.Fatalf("Fail suppress+refund: %v", err)
		}
		detail, _ = s.GetMessage(ctx, "msg_it_sf")
		ob3 := findOutbox(t, detail, "ob_it_sf_3")
		if ob3.Status != core.OutboxStatusSuppressed || ob3.Attempts != 0 {
			t.Fatalf("suppress+refund: 应为 suppressed/attempts=0, got %s/%d", ob3.Status, ob3.Attempts)
		}

		// RefundAttempt 在 attempts=0 时保持 0（不减成负数）。
		mustEnqueue(t, s, mkMsg("msg_it_sf0", "route_001", "", nil),
			mkOutbox("ob_it_sf0", "msg_it_sf0", "ch_001", 0, core.OutboxStatusPending))
		if err := s.Fail(ctx, "ob_it_sf0", store.FailRecord{Suppress: true, RefundAttempt: true}, now); err != nil {
			t.Fatalf("Fail 未认领行: %v", err)
		}
		detail0, _ := s.GetMessage(ctx, "msg_it_sf0")
		if ob := findOutbox(t, detail0, "ob_it_sf0"); ob.Attempts != 0 {
			t.Fatalf("未认领行 refund 后 attempts 应为 0, got %d", ob.Attempts)
		}
	})

	t.Run("ClaimExcludeChannels", func(t *testing.T) {
		cleanupTables(t, s)
		msg := mkMsg("msg_it_ex", "route_001", "", nil)
		mustEnqueue(t, s, msg,
			mkOutbox("ob_it_ex_a", "msg_it_ex", "ch_a", 0, core.OutboxStatusPending),
			mkOutbox("ob_it_ex_b", "msg_it_ex", "ch_b", 0, core.OutboxStatusPending),
		)

		// 排除 ch_a → 只认领 ch_b。
		claimed, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, []string{"ch_a"})
		if err != nil {
			t.Fatalf("Claim 排除: %v", err)
		}
		if len(claimed) != 1 || claimed[0].ChannelID != "ch_b" {
			t.Fatalf("应只认领 ch_b, got %+v", claimed)
		}

		// 空列表不加条件 → 剩下的 ch_a 被认领。
		claimed2, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil)
		if err != nil {
			t.Fatalf("Claim 空排除: %v", err)
		}
		if len(claimed2) != 1 || claimed2[0].ChannelID != "ch_a" {
			t.Fatalf("应认领 ch_a, got %+v", claimed2)
		}

		// 注入样式字符串只当普通值，不影响语句（占位符拼接）。
		cleanupTables(t, s)
		mustEnqueue(t, s, mkMsg("msg_it_ex2", "route_001", "", nil),
			mkOutbox("ob_it_ex2_a", "msg_it_ex2", "ch_a", 0, core.OutboxStatusPending),
			mkOutbox("ob_it_ex2_b", "msg_it_ex2", "ch_b", 0, core.OutboxStatusPending),
		)
		claimed3, err := s.Claim(ctx, "worker-1", now, time.Minute, 10,
			[]string{"ch_x'); DROP TABLE outbox; --"})
		if err != nil {
			t.Fatalf("Claim 注入样式排除: %v", err)
		}
		if len(claimed3) != 2 {
			t.Fatalf("排除项不存在时应认领全部 2 条, got %d", len(claimed3))
		}
		// outbox 表还在（后续认领仍可用）。
		if _, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil); err != nil {
			t.Fatalf("outbox 表应完好: %v", err)
		}
	})

	t.Run("ActivateNextSuppressEdge", func(t *testing.T) {
		cleanupTables(t, s)
		msg := mkMsg("msg_it_edge", "route_001", "", nil)
		mustEnqueue(t, s, msg, mkOutbox("ob_it_edge", "msg_it_edge", "ch_001", 0, core.OutboxStatusPending))

		// 无 waiting 后备。
		ok, err := s.ActivateNext(ctx, "msg_it_edge", 0, now)
		if err != nil || ok {
			t.Fatalf("无后备应返回 false, ok=%v err=%v", ok, err)
		}
		// 无可抑制行（pending 且 attempts=0 会被抑制 —— 先认领使 attempts=1）。
		if _, err := s.Claim(ctx, "worker-1", now, time.Minute, 10, nil); err != nil {
			t.Fatalf("Claim: %v", err)
		}
		n, err := s.SuppressWaiting(ctx, "msg_it_edge", now)
		if err != nil || n != 0 {
			t.Fatalf("无可抑制应返回 0, n=%d err=%v", n, err)
		}
		// CountSucceeded 空。
		if cnt, err := s.CountSucceeded(ctx, "msg_it_edge"); err != nil || cnt != 0 {
			t.Fatalf("CountSucceeded 应为 0, got %d err=%v", cnt, err)
		}
		// 不存在的消息：ActivateNext → false；SuppressWaiting → 0（与 memstore 一致）。
		ok, err = s.ActivateNext(ctx, "msg_it_nope", 0, now)
		if err != nil || ok {
			t.Fatalf("不存在消息 ActivateNext 应 false, ok=%v err=%v", ok, err)
		}
		n, err = s.SuppressWaiting(ctx, "msg_it_nope", now)
		if err != nil || n != 0 {
			t.Fatalf("不存在消息 SuppressWaiting 应 0, n=%d err=%v", n, err)
		}
	})

	// -----------------------------------------------------------------------
	// M4 新语义：AppendDeliveries 动态展开 + 聚合重算、Run/NodeRun 生命周期、
	// ClaimRuns 认领/租约回收/waiting 到期唤醒
	// -----------------------------------------------------------------------

	t.Run("AppendDeliveriesDynamicExpansion", func(t *testing.T) {
		cleanupTables(t, s)

		// 不存在的消息 → ErrNotFound。
		if err := s.AppendDeliveries(ctx, "msg_it_nope", []store.OutboxRecord{
			mkOutbox("ob_it_nope", "msg_it_nope", "ch_001", 0, core.OutboxStatusPending),
		}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("不存在消息应返回 ErrNotFound, got %v", err)
		}

		// 消息带一条死信投递（Enqueue 不重算，消息状态保持 queued）。
		msg := mkMsg("msg_it_apd", "route_001", "", nil)
		mustEnqueue(t, s, msg, mkOutbox("ob_it_apd_1", "msg_it_apd", "ch_001", 0, core.OutboxStatusDead))

		// 动态展开：追加 pending 行（故意填错 message_id，应被强制为参数值）。
		appended := mkOutbox("ob_it_apd_2", "msg_it_WRONG", "ch_002", 0, core.OutboxStatusPending)
		if err := s.AppendDeliveries(ctx, "msg_it_apd", []store.OutboxRecord{appended}); err != nil {
			t.Fatalf("AppendDeliveries: %v", err)
		}
		detail, err := s.GetMessage(ctx, "msg_it_apd")
		if err != nil {
			t.Fatalf("GetMessage: %v", err)
		}
		if len(detail.Deliveries) != 2 {
			t.Fatalf("应有 2 条投递, got %d", len(detail.Deliveries))
		}
		ob2 := findOutbox(t, detail, "ob_it_apd_2")
		if ob2.MessageID != "msg_it_apd" {
			t.Fatalf("message_id 应强制为参数值 msg_it_apd, got %s", ob2.MessageID)
		}
		if ob2.ChannelID != "ch_002" || ob2.Status != core.OutboxStatusPending {
			t.Fatalf("追加行形态错误: %+v", ob2)
		}
		// 聚合重算：dead + pending 在途 → sending（原本 queued）。
		if detail.Message.Status != core.MessageStatusSending {
			t.Fatalf("聚合重算应为 sending, got %s", detail.Message.Status)
		}

		// 有成有死 → partially_sent。
		msg2 := mkMsg("msg_it_apd2", "route_001", "", nil)
		mustEnqueue(t, s, msg2, mkOutbox("ob_it_apd2_1", "msg_it_apd2", "ch_001", 0, core.OutboxStatusDead))
		if err := s.AppendDeliveries(ctx, "msg_it_apd2", []store.OutboxRecord{
			mkOutbox("ob_it_apd2_2", "msg_it_apd2", "ch_002", 0, core.OutboxStatusSucceeded),
		}); err != nil {
			t.Fatalf("AppendDeliveries 2: %v", err)
		}
		detail2, _ := s.GetMessage(ctx, "msg_it_apd2")
		if detail2.Message.Status != core.MessageStatusPartiallySent {
			t.Fatalf("有成有死应为 partially_sent, got %s", detail2.Message.Status)
		}

		// 空列表：只重算不写行。
		if err := s.AppendDeliveries(ctx, "msg_it_apd2", nil); err != nil {
			t.Fatalf("AppendDeliveries 空列表: %v", err)
		}
		detail2, _ = s.GetMessage(ctx, "msg_it_apd2")
		if len(detail2.Deliveries) != 2 {
			t.Fatalf("空追加后应仍为 2 条投递, got %d", len(detail2.Deliveries))
		}
	})

	t.Run("RunNodeRunLifecycle", func(t *testing.T) {
		cleanupTables(t, s)

		spec := json.RawMessage(`{"nodes":[{"id":"n1","type":"script"}]}`)
		input := json.RawMessage(`{"title":"hi","vars":{"env":"test"}}`)
		run := store.RunRecord{
			ID: "run_it_1", RouteID: "route_it_run", MessageID: "msg_it_run",
			Spec: spec, Input: input, Status: core.RunStatusQueued,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := s.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CreateRun(ctx, run); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("CreateRun 撞 PK 应返回 ErrConflict, got %v", err)
		}

		got, err := s.GetRun(ctx, "run_it_1")
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if string(got.Spec) != string(spec) || string(got.Input) != string(input) {
			t.Fatalf("spec/input 应原样回读, got %s / %s", got.Spec, got.Input)
		}
		if got.Status != core.RunStatusQueued || got.RouteID != "route_it_run" || got.MessageID != "msg_it_run" {
			t.Fatalf("GetRun 字段错误: %+v", got)
		}
		if got.WakeAt != nil || got.LeaseOwner != "" || got.LeaseUntil != nil {
			t.Fatalf("新建运行唤醒/租约应为空, got %+v", got)
		}
		if _, err := s.GetRun(ctx, "run_it_nope"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetRun 不存在应返回 ErrNotFound, got %v", err)
		}

		// UpdateRun 整行覆盖（状态/唤醒/错误/租约续期都走它）。
		wake := now.Add(5 * time.Minute)
		leaseUntil := now.Add(time.Minute)
		run.Status = core.RunStatusWaiting
		run.WakeAt = &wake
		run.LeaseOwner = "worker-1"
		run.LeaseUntil = &leaseUntil
		run.Error = "retry later"
		run.UpdatedAt = now.Add(time.Second)
		if err := s.UpdateRun(ctx, run); err != nil {
			t.Fatalf("UpdateRun: %v", err)
		}
		got, _ = s.GetRun(ctx, "run_it_1")
		if got.Status != core.RunStatusWaiting || got.LeaseOwner != "worker-1" || got.Error != "retry later" {
			t.Fatalf("UpdateRun 后字段错误: %+v", got)
		}
		if got.WakeAt == nil || got.WakeAt.UnixMilli() != wake.UnixMilli() {
			t.Fatalf("wake_at 应回读 %v, got %v", wake, got.WakeAt)
		}
		if got.LeaseUntil == nil || got.LeaseUntil.UnixMilli() != leaseUntil.UnixMilli() {
			t.Fatalf("lease_until 应回读 %v, got %v", leaseUntil, got.LeaseUntil)
		}
		runNope := run
		runNope.ID = "run_it_nope"
		if err := s.UpdateRun(ctx, runNope); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("UpdateRun 不存在应返回 ErrNotFound, got %v", err)
		}

		// —— NodeRun ——
		t1 := now
		if err := s.UpsertNodeRun(ctx, store.NodeRunRecord{
			ID: "nr_it_1", RunID: "run_it_1", NodeID: "n1", Status: core.NodeStatusRunning,
			Iteration: -1, StartedAt: &t1, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("UpsertNodeRun 插入: %v", err)
		}

		// 幂等更新（唯一键冲突转更新）：保留原 ID 与 StartedAt（新 StartedAt 为 nil）。
		t2 := now.Add(2 * time.Second)
		if err := s.UpsertNodeRun(ctx, store.NodeRunRecord{
			ID: "nr_it_dup", RunID: "run_it_1", NodeID: "n1", Status: core.NodeStatusSucceeded,
			Iteration: -1, Output: json.RawMessage(`{"ok":true}`), FinishedAt: &t2, UpdatedAt: t2,
		}); err != nil {
			t.Fatalf("UpsertNodeRun 更新: %v", err)
		}
		nodes, err := s.ListNodeRuns(ctx, "run_it_1")
		if err != nil {
			t.Fatalf("ListNodeRuns: %v", err)
		}
		if len(nodes) != 1 {
			t.Fatalf("应只有 1 条节点记录, got %d", len(nodes))
		}
		n := nodes[0]
		if n.ID != "nr_it_1" {
			t.Fatalf("更新应保留原 id nr_it_1, got %s", n.ID)
		}
		if n.StartedAt == nil || n.StartedAt.UnixMilli() != t1.UnixMilli() {
			t.Fatalf("StartedAt 为 nil 的更新应保留原值 %v, got %v", t1, n.StartedAt)
		}
		if n.Status != core.NodeStatusSucceeded || string(n.Output) != `{"ok":true}` || n.FinishedAt == nil {
			t.Fatalf("更新后字段错误: %+v", n)
		}

		// 带新 StartedAt 的更新覆盖之。
		t3 := now.Add(3 * time.Second)
		if err := s.UpsertNodeRun(ctx, store.NodeRunRecord{
			ID: "nr_it_x", RunID: "run_it_1", NodeID: "n1", Status: core.NodeStatusFailed,
			Iteration: -1, Error: "boom", StartedAt: &t3, UpdatedAt: t3,
		}); err != nil {
			t.Fatalf("UpsertNodeRun 覆盖 StartedAt: %v", err)
		}
		nodes, _ = s.ListNodeRuns(ctx, "run_it_1")
		if nodes[0].StartedAt == nil || nodes[0].StartedAt.UnixMilli() != t3.UnixMilli() {
			t.Fatalf("新 StartedAt 应覆盖 %v, got %v", t3, nodes[0].StartedAt)
		}
		if nodes[0].ID != "nr_it_1" || nodes[0].Error != "boom" {
			t.Fatalf("覆盖后字段错误: %+v", nodes[0])
		}

		// iteration / node_id 维度独立（loop 迭代不互相覆盖）。
		if err := s.UpsertNodeRun(ctx, store.NodeRunRecord{
			ID: "nr_it_i0", RunID: "run_it_1", NodeID: "n1", Status: core.NodeStatusSucceeded,
			Iteration: 0, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("UpsertNodeRun iteration=0: %v", err)
		}
		if err := s.UpsertNodeRun(ctx, store.NodeRunRecord{
			ID: "nr_it_n2", RunID: "run_it_1", NodeID: "n2", Status: core.NodeStatusSkipped,
			Iteration: -1, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("UpsertNodeRun n2: %v", err)
		}

		// GetRunDetail：run + 全部节点，按 iteration, node_id 排序。
		rDetail, nodes, err := s.GetRunDetail(ctx, "run_it_1")
		if err != nil {
			t.Fatalf("GetRunDetail: %v", err)
		}
		if rDetail.ID != "run_it_1" || len(nodes) != 3 {
			t.Fatalf("GetRunDetail 应 1 run + 3 nodes, got %s / %d", rDetail.ID, len(nodes))
		}
		want := []struct {
			nodeID    string
			iteration int
		}{{"n1", -1}, {"n2", -1}, {"n1", 0}}
		for i, w := range want {
			if nodes[i].NodeID != w.nodeID || nodes[i].Iteration != w.iteration {
				t.Fatalf("排序错误 [%d]: got %s/%d, want %s/%d",
					i, nodes[i].NodeID, nodes[i].Iteration, w.nodeID, w.iteration)
			}
		}

		// GetRunDetail / ListNodeRuns 不存在的运行 → ErrNotFound。
		if _, _, err := s.GetRunDetail(ctx, "run_it_nope"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetRunDetail 不存在应返回 ErrNotFound, got %v", err)
		}
		if _, err := s.ListNodeRuns(ctx, "run_it_nope"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("ListNodeRuns 不存在应返回 ErrNotFound, got %v", err)
		}
	})

	t.Run("ListRunsFilterOrderLimit", func(t *testing.T) {
		cleanupTables(t, s)
		mkRun := func(id, routeID string, createdAt time.Time) store.RunRecord {
			return store.RunRecord{
				ID: id, RouteID: routeID, MessageID: "m_" + id,
				Spec: json.RawMessage(`{}`), Status: core.RunStatusQueued,
				CreatedAt: createdAt, UpdatedAt: createdAt,
			}
		}
		for _, r := range []store.RunRecord{
			mkRun("run_it_la", "route_it_a", now.Add(-3*time.Hour)),
			mkRun("run_it_lb", "route_it_a", now.Add(-1*time.Hour)),
			mkRun("run_it_lc", "route_it_b", now.Add(-2*time.Hour)),
		} {
			if err := s.CreateRun(ctx, r); err != nil {
				t.Fatalf("CreateRun %s: %v", r.ID, err)
			}
		}

		ids := func(rs []store.RunRecord) []string {
			out := make([]string, 0, len(rs))
			for _, r := range rs {
				out = append(out, r.ID)
			}
			return out
		}

		all, err := s.ListRuns(ctx, "", 0) // limit<=0 → 全部
		if err != nil {
			t.Fatalf("ListRuns 全部: %v", err)
		}
		if got := ids(all); len(got) != 3 || got[0] != "run_it_lb" || got[1] != "run_it_lc" || got[2] != "run_it_la" {
			t.Fatalf("全部应按 created_at desc: lb, lc, la, got %v", got)
		}
		filtered, err := s.ListRuns(ctx, "route_it_a", 0)
		if err != nil {
			t.Fatalf("ListRuns 过滤: %v", err)
		}
		if got := ids(filtered); len(got) != 2 || got[0] != "run_it_lb" || got[1] != "run_it_la" {
			t.Fatalf("route_it_a 应为 lb, la, got %v", got)
		}
		limited, err := s.ListRuns(ctx, "", 2)
		if err != nil {
			t.Fatalf("ListRuns limit: %v", err)
		}
		if got := ids(limited); len(got) != 2 || got[0] != "run_it_lb" || got[1] != "run_it_lc" {
			t.Fatalf("limit=2 应为 lb, lc, got %v", got)
		}
		none, err := s.ListRuns(ctx, "route_it_nope", 0)
		if err != nil || len(none) != 0 {
			t.Fatalf("无匹配应为空, got %v err=%v", none, err)
		}
	})

	t.Run("ClaimRunsLeaseAndWake", func(t *testing.T) {
		cleanupTables(t, s)
		past := now.Add(-time.Minute)
		future := now.Add(time.Hour)

		mkRun := func(id, status string, wakeAt, leaseUntil *time.Time, updatedAt time.Time) store.RunRecord {
			return store.RunRecord{
				ID: id, RouteID: "route_it_cr", MessageID: "m_" + id,
				Spec: json.RawMessage(`{}`), Status: status,
				WakeAt: wakeAt, LeaseUntil: leaseUntil,
				CreatedAt: updatedAt, UpdatedAt: updatedAt,
			}
		}
		fixtures := []store.RunRecord{
			mkRun("run_cr_done", core.RunStatusSucceeded, nil, nil, now.Add(-7*time.Minute)),          // 终态不认领
			mkRun("run_cr_leased", core.RunStatusRunning, nil, &future, now.Add(-6*time.Minute)),      // 租约未过期不认领
			mkRun("run_cr_queued", core.RunStatusQueued, nil, nil, now.Add(-5*time.Minute)),           // 认领
			mkRun("run_cr_running", core.RunStatusRunning, nil, nil, now.Add(-4*time.Minute)),         // 认领（无租约）
			mkRun("run_cr_expired", core.RunStatusRunning, nil, &past, now.Add(-3*time.Minute)),       // 认领（租约回收）
			mkRun("run_cr_wake_due", core.RunStatusWaiting, &now, nil, now.Add(-2*time.Minute)),       // 认领（waiting 到期，边界 wake_at==now）
			mkRun("run_cr_wake_future", core.RunStatusWaiting, &future, nil, now.Add(-1*time.Minute)), // 不认领（未到点）
			mkRun("run_cr_wake_null", core.RunStatusWaiting, nil, nil, now),                           // 不认领（wake_at 空）
		}
		for _, r := range fixtures {
			if err := s.CreateRun(ctx, r); err != nil {
				t.Fatalf("CreateRun %s: %v", r.ID, err)
			}
		}

		// limit<=0 → 空。
		if got, err := s.ClaimRuns(ctx, "w", now, time.Minute, 0); err != nil || len(got) != 0 {
			t.Fatalf("limit=0 应为空, got %d err=%v", len(got), err)
		}

		claimed, err := s.ClaimRuns(ctx, "worker-1", now, time.Minute, 10)
		if err != nil {
			t.Fatalf("ClaimRuns: %v", err)
		}
		// 按 updated_at asc：queued(-5m)、running(-4m)、expired(-3m)、wake_due(-2m)。
		wantIDs := []string{"run_cr_queued", "run_cr_running", "run_cr_expired", "run_cr_wake_due"}
		if len(claimed) != len(wantIDs) {
			t.Fatalf("应认领 %d 条, got %d: %+v", len(wantIDs), len(claimed), claimed)
		}
		for i, c := range claimed {
			if c.ID != wantIDs[i] {
				t.Fatalf("认领顺序错误 [%d]: got %s, want %s", i, c.ID, wantIDs[i])
			}
			if c.Status != core.RunStatusRunning || c.LeaseOwner != "worker-1" {
				t.Fatalf("认领形态错误: %+v", c)
			}
			if c.LeaseUntil == nil || c.LeaseUntil.UnixMilli() != now.Add(time.Minute).UnixMilli() {
				t.Fatalf("lease_until 应为 now+1m, got %v", c.LeaseUntil)
			}
			if c.UpdatedAt.UnixMilli() != now.UnixMilli() {
				t.Fatalf("updated_at 应为 now, got %v", c.UpdatedAt)
			}
		}

		// 未认领的保持原状。
		for _, id := range []string{"run_cr_wake_future", "run_cr_wake_null", "run_cr_leased", "run_cr_done"} {
			r, err := s.GetRun(ctx, id)
			if err != nil {
				t.Fatalf("GetRun %s: %v", id, err)
			}
			if r.LeaseOwner != "" {
				t.Fatalf("%s 不应被认领, got %+v", id, r)
			}
		}

		// 租约回收：已认领行租约改到过去 → 可被其他 worker 回收；
		// 其余认领行租约未过期，不重复分发。
		r, _ := s.GetRun(ctx, "run_cr_queued")
		r.LeaseOwner = "dead-worker"
		r.LeaseUntil = &past
		r.UpdatedAt = now
		if err := s.UpdateRun(ctx, *r); err != nil {
			t.Fatalf("UpdateRun 过期租约: %v", err)
		}
		reclaimed, err := s.ClaimRuns(ctx, "worker-2", now, time.Minute, 10)
		if err != nil {
			t.Fatalf("ClaimRuns 回收: %v", err)
		}
		if len(reclaimed) != 1 || reclaimed[0].ID != "run_cr_queued" {
			t.Fatalf("应只回收 run_cr_queued, got %+v", reclaimed)
		}
		if reclaimed[0].LeaseOwner != "worker-2" {
			t.Fatalf("回收后 lease_owner 应为 worker-2, got %s", reclaimed[0].LeaseOwner)
		}

		// waiting 到期唤醒：wake_at 改到过去 → 下次认领即唤醒。
		r2, _ := s.GetRun(ctx, "run_cr_wake_future")
		r2.WakeAt = &past
		r2.UpdatedAt = now
		if err := s.UpdateRun(ctx, *r2); err != nil {
			t.Fatalf("UpdateRun 唤醒: %v", err)
		}
		awakened, err := s.ClaimRuns(ctx, "worker-3", now, time.Minute, 10)
		if err != nil {
			t.Fatalf("ClaimRuns 唤醒: %v", err)
		}
		if len(awakened) != 1 || awakened[0].ID != "run_cr_wake_future" {
			t.Fatalf("应唤醒 run_cr_wake_future, got %+v", awakened)
		}
		if awakened[0].Status != core.RunStatusRunning {
			t.Fatalf("唤醒后应为 running, got %s", awakened[0].Status)
		}
	})

	// -----------------------------------------------------------------------
	// M5 新语义：消息历史 ListMessages（过滤/排序/分页/limit 缺省）、
	// 审计 AppendAudit + ListAudit（排序与 limit）
	// -----------------------------------------------------------------------

	t.Run("ListMessagesFilterSortPaging", func(t *testing.T) {
		cleanupTables(t, s)

		// ID 与 created_at 故意不单调，验证按 created_at 排序而非插入/ID 序。
		mkHis := func(id, routeID, status string, createdAt time.Time) store.MessageRecord {
			m := mkMsg(id, routeID, "", nil)
			m.Status = status
			m.CreatedAt = createdAt
			m.UpdatedAt = createdAt
			return m
		}
		for _, m := range []store.MessageRecord{
			mkHis("msg_h_1", "route_h_a", core.MessageStatusQueued, now.Add(-2*time.Hour)),
			mkHis("msg_h_2", "route_h_a", core.MessageStatusSent, now.Add(-5*time.Hour)),
			mkHis("msg_h_3", "route_h_b", core.MessageStatusQueued, now.Add(-1*time.Hour)),
			mkHis("msg_h_4", "route_h_b", core.MessageStatusSent, now.Add(-4*time.Hour)),
			mkHis("msg_h_5", "route_h_a", core.MessageStatusFailed, now.Add(-3*time.Hour)),
			mkHis("msg_h_6", "route_h_b", core.MessageStatusQueued, now),
		} {
			mustEnqueue(t, s, m) // 只写消息行，无投递
		}

		ids := func(ms []store.MessageRecord) []string {
			out := make([]string, 0, len(ms))
			for _, m := range ms {
				out = append(out, m.ID)
			}
			return out
		}

		// 无过滤：全部按 created_at 新→旧。
		all, err := s.ListMessages(ctx, store.MessageFilter{})
		if err != nil {
			t.Fatalf("ListMessages 全部: %v", err)
		}
		want := []string{"msg_h_6", "msg_h_3", "msg_h_1", "msg_h_5", "msg_h_4", "msg_h_2"}
		if got := ids(all); !slices.Equal(got, want) {
			t.Fatalf("全部应按 created_at desc %v, got %v", want, got)
		}

		// route_id 过滤（route_id/status 各自可空）。
		byRoute, err := s.ListMessages(ctx, store.MessageFilter{RouteID: "route_h_a"})
		if err != nil {
			t.Fatalf("ListMessages route 过滤: %v", err)
		}
		want = []string{"msg_h_1", "msg_h_5", "msg_h_2"}
		if got := ids(byRoute); !slices.Equal(got, want) {
			t.Fatalf("route_h_a 应为 %v, got %v", want, got)
		}

		// status 过滤。
		byStatus, err := s.ListMessages(ctx, store.MessageFilter{Status: core.MessageStatusQueued})
		if err != nil {
			t.Fatalf("ListMessages status 过滤: %v", err)
		}
		want = []string{"msg_h_6", "msg_h_3", "msg_h_1"}
		if got := ids(byStatus); !slices.Equal(got, want) {
			t.Fatalf("queued 应为 %v, got %v", want, got)
		}

		// 组合过滤。
		both, err := s.ListMessages(ctx, store.MessageFilter{RouteID: "route_h_b", Status: core.MessageStatusQueued})
		if err != nil {
			t.Fatalf("ListMessages 组合过滤: %v", err)
		}
		want = []string{"msg_h_6", "msg_h_3"}
		if got := ids(both); !slices.Equal(got, want) {
			t.Fatalf("route_h_b+queued 应为 %v, got %v", want, got)
		}

		// 分页：先 OFFSET 后 LIMIT。
		page, err := s.ListMessages(ctx, store.MessageFilter{Limit: 2, Offset: 1})
		if err != nil {
			t.Fatalf("ListMessages 分页: %v", err)
		}
		want = []string{"msg_h_3", "msg_h_1"}
		if got := ids(page); !slices.Equal(got, want) {
			t.Fatalf("limit=2 offset=1 应为 %v, got %v", want, got)
		}

		// limit<=0 取缺省 50：数据量 <50 时返回全部。
		def, err := s.ListMessages(ctx, store.MessageFilter{Limit: -1})
		if err != nil {
			t.Fatalf("ListMessages 缺省 limit: %v", err)
		}
		if len(def) != 6 {
			t.Fatalf("缺省 limit 应返回全部 6 条, got %d", len(def))
		}

		// offset 越界 → 空切片（不报错）。
		none, err := s.ListMessages(ctx, store.MessageFilter{Limit: 10, Offset: 99})
		if err != nil || len(none) != 0 {
			t.Fatalf("offset 越界应为空, got %v err=%v", ids(none), err)
		}
	})

	t.Run("ListMessagesDefaultLimit50", func(t *testing.T) {
		cleanupTables(t, s)
		base := now.Add(-24 * time.Hour)
		for i := 0; i < 55; i++ {
			m := mkMsg(fmt.Sprintf("msg_dfl_%02d", i), "route_dfl", "", nil)
			m.CreatedAt = base.Add(time.Duration(i) * time.Minute)
			m.UpdatedAt = m.CreatedAt
			mustEnqueue(t, s, m)
		}

		// limit 缺省（<=0）→ 取 50，保留最新 50 条（i=54..5）。
		got, err := s.ListMessages(ctx, store.MessageFilter{})
		if err != nil {
			t.Fatalf("ListMessages 缺省 limit: %v", err)
		}
		if len(got) != 50 {
			t.Fatalf("缺省 limit 应取 50, got %d", len(got))
		}
		if got[0].ID != "msg_dfl_54" || got[49].ID != "msg_dfl_05" {
			t.Fatalf("缺省应保留最新 50 条（54..5）, got %s..%s", got[0].ID, got[49].ID)
		}

		// 显式 limit 生效。
		one, err := s.ListMessages(ctx, store.MessageFilter{Limit: 1})
		if err != nil || len(one) != 1 || one[0].ID != "msg_dfl_54" {
			t.Fatalf("limit=1 应为 msg_dfl_54, got %d err=%v", len(one), err)
		}

		// 分页翻到底：offset 越过 50 条窗口后为空。
		tail, err := s.ListMessages(ctx, store.MessageFilter{Offset: 50})
		if err != nil || len(tail) != 5 {
			t.Fatalf("offset=50 应为剩余 5 条, got %d err=%v", len(tail), err)
		}
		over, err := s.ListMessages(ctx, store.MessageFilter{Offset: 55})
		if err != nil || len(over) != 0 {
			t.Fatalf("offset=55 应为空, got %d err=%v", len(over), err)
		}
	})

	t.Run("AppendAuditListAudit", func(t *testing.T) {
		cleanupTables(t, s)
		mkAudit := func(id, action string, at time.Time) store.AuditRecord {
			return store.AuditRecord{
				ID: id, At: at, Actor: "admin",
				Action: action, TargetType: "channel", TargetID: "ch_" + id,
				Detail: `{"k":"v"}`,
			}
		}
		// ID 与 at 故意不单调，验证按 at 排序而非插入/ID 序。
		for _, a := range []store.AuditRecord{
			mkAudit("aud_1", "channel.create", now.Add(-3*time.Hour)),
			mkAudit("aud_2", "route.update", now.Add(-1*time.Hour)),
			mkAudit("aud_3", "notify.send", now.Add(-2*time.Hour)),
			mkAudit("aud_4", "message.replay", now),
		} {
			if err := s.AppendAudit(ctx, a); err != nil {
				t.Fatalf("AppendAudit %s: %v", a.ID, err)
			}
		}

		ids := func(as []store.AuditRecord) []string {
			out := make([]string, 0, len(as))
			for _, a := range as {
				out = append(out, a.ID)
			}
			return out
		}

		// limit<=0 取缺省 50（4 条全返），按 at 新→旧，total=4。
		all, total, err := s.ListAudit(ctx, 0, 0)
		if err != nil {
			t.Fatalf("ListAudit 全部: %v", err)
		}
		if total != 4 {
			t.Fatalf("total 应 4, got %d", total)
		}
		want := []string{"aud_4", "aud_2", "aud_3", "aud_1"}
		if got := ids(all); !slices.Equal(got, want) {
			t.Fatalf("审计应按 at desc %v, got %v", want, got)
		}

		// 字段原样回读（时间毫秒）。
		head := all[0]
		if head.Actor != "admin" || head.Action != "message.replay" ||
			head.TargetType != "channel" || head.TargetID != "ch_aud_4" || head.Detail != `{"k":"v"}` {
			t.Fatalf("审计字段回读错误: %+v", head)
		}
		if head.At.UnixMilli() != now.UnixMilli() {
			t.Fatalf("at 应为 %v, got %v", now, head.At)
		}

		// limit 截断（最新优先），total 仍为全量。
		limited, total2, err := s.ListAudit(ctx, 2, 0)
		if err != nil {
			t.Fatalf("ListAudit limit: %v", err)
		}
		if got := ids(limited); !slices.Equal(got, []string{"aud_4", "aud_2"}) {
			t.Fatalf("limit=2 应为 aud_4, aud_2, got %v", got)
		}
		if total2 != 4 {
			t.Fatalf("total 应恒 4, got %d", total2)
		}

		// offset 翻页：第 2 页（limit=2, offset=2）。
		page2, total3, err := s.ListAudit(ctx, 2, 2)
		if err != nil {
			t.Fatalf("ListAudit offset: %v", err)
		}
		if got := ids(page2); !slices.Equal(got, []string{"aud_3", "aud_1"}) {
			t.Fatalf("offset=2 应为 aud_3, aud_1, got %v", got)
		}
		if total3 != 4 {
			t.Fatalf("total 应恒 4, got %d", total3)
		}

		// offset 越界 → 空页（空切片），total 照常。
		over, total4, err := s.ListAudit(ctx, 2, 40)
		if err != nil {
			t.Fatalf("ListAudit offset 越界: %v", err)
		}
		if len(over) != 0 {
			t.Fatalf("offset 越界应空页, got %v", ids(over))
		}
		if total4 != 4 {
			t.Fatalf("total 应恒 4, got %d", total4)
		}

		// limit<0 同 limit<=0 → 缺省 50（4 条全返）。
		neg, total5, err := s.ListAudit(ctx, -1, -5)
		if err != nil || len(neg) != 4 || total5 != 4 {
			t.Fatalf("limit<0 应缺省 50 全返 4 条, got %d err=%v", len(neg), err)
		}

		// 空表 → 空页，total=0。
		cleanupTables(t, s)
		empty, total0, err := s.ListAudit(ctx, 10, 0)
		if err != nil || len(empty) != 0 || total0 != 0 {
			t.Fatalf("空表应为空 total=0, got %v total=%d err=%v", empty, total0, err)
		}
	})

	t.Run("ListDeadDeliveries", func(t *testing.T) {
		cleanupTables(t, s)
		// 一条消息 3 行投递：2 行死信、1 行成功；另一条消息 1 行 pending（不应出现）。
		mustEnqueue(t, s,
			mkMsg("msg_it_dl", "route_dl", "", nil),
			mkOutbox("ob_dl_1", "msg_it_dl", "ch_001", 0, core.OutboxStatusPending),
			mkOutbox("ob_dl_2", "msg_it_dl", "ch_002", 1, core.OutboxStatusPending),
			mkOutbox("ob_dl_3", "msg_it_dl", "ch_003", 2, core.OutboxStatusPending),
		)
		mustEnqueue(t, s,
			mkMsg("msg_it_dl2", "route_dl", "", nil),
			mkOutbox("ob_dl_ok", "msg_it_dl2", "ch_001", 0, core.OutboxStatusPending),
		)
		// 认领（attempts+1）后 Fail(retry=false) → dead；Complete → succeeded。
		if _, err := s.Claim(ctx, "worker", now, time.Minute, 10, nil); err != nil {
			t.Fatalf("Claim: %v", err)
		}
		if err := s.Fail(ctx, "ob_dl_1", store.FailRecord{LastError: "boom-1", Retry: false}, now.Add(-2*time.Hour)); err != nil {
			t.Fatalf("Fail ob_dl_1: %v", err)
		}
		if err := s.Fail(ctx, "ob_dl_2", store.FailRecord{LastError: "boom-2", Retry: false}, now.Add(-1*time.Hour)); err != nil {
			t.Fatalf("Fail ob_dl_2: %v", err)
		}
		if err := s.Complete(ctx, "ob_dl_3", "ext", now); err != nil {
			t.Fatalf("Complete ob_dl_3: %v", err)
		}
		if err := s.Complete(ctx, "ob_dl_ok", "ext", now); err != nil {
			t.Fatalf("Complete ob_dl_ok: %v", err)
		}

		// 只列 dead，updated_at 新→旧：ob_dl_2（-1h）→ ob_dl_1（-2h）。
		list, total, err := s.ListDeadDeliveries(ctx, 0, 0)
		if err != nil {
			t.Fatalf("ListDeadDeliveries: %v", err)
		}
		if total != 2 {
			t.Fatalf("死信 total 应 2, got %d", total)
		}
		if len(list) != 2 || list[0].ID != "ob_dl_2" || list[1].ID != "ob_dl_1" {
			t.Fatalf("死信应 ob_dl_2, ob_dl_1（updated_at desc），got %+v", list)
		}
		// 字段回读（API 投影用到的字段）。
		head := list[0]
		if head.MessageID != "msg_it_dl" || head.ChannelID != "ch_002" || head.ProviderID != "test-provider" ||
			head.Status != core.OutboxStatusDead || head.LastError != "boom-2" ||
			head.Attempts != 1 || head.MaxAttempts != 3 {
			t.Fatalf("死信字段回读错误: %+v", head)
		}

		// 分页：limit=1 第 1 页 / 第 2 页；total 恒 2。
		p1, t1, err := s.ListDeadDeliveries(ctx, 1, 0)
		if err != nil || len(p1) != 1 || p1[0].ID != "ob_dl_2" || t1 != 2 {
			t.Fatalf("死信第 1 页应 ob_dl_2 total=2, got %+v total=%d err=%v", p1, t1, err)
		}
		p2, t2, err := s.ListDeadDeliveries(ctx, 1, 1)
		if err != nil || len(p2) != 1 || p2[0].ID != "ob_dl_1" || t2 != 2 {
			t.Fatalf("死信第 2 页应 ob_dl_1 total=2, got %+v total=%d err=%v", p2, t2, err)
		}
		// offset 越界 → 空页，total 照常。
		p3, t3, err := s.ListDeadDeliveries(ctx, 1, 2)
		if err != nil || len(p3) != 0 || t3 != 2 {
			t.Fatalf("死信 offset 越界应空页 total=2, got %+v total=%d err=%v", p3, t3, err)
		}

		// ReplayDead 后死信清空（重放语义不变，列表只是读视图）。
		if _, err := s.ReplayDead(ctx, "msg_it_dl", now); err != nil {
			t.Fatalf("ReplayDead: %v", err)
		}
		after, tAfter, err := s.ListDeadDeliveries(ctx, 0, 0)
		if err != nil || len(after) != 0 || tAfter != 0 {
			t.Fatalf("重放后死信应为空 total=0, got %+v total=%d err=%v", after, tAfter, err)
		}
	})

	// —— 管理面：用户 / 会话 / API Key / 设置 / 插件市场源 ——

	t.Run("UserReadWriteAndOverwrite", func(t *testing.T) {
		cleanupTables(t, s)
		created := now.Add(-2 * time.Hour)
		u := store.User{
			Username:           "alice",
			PasswordHash:       "$2a$10$hash1",
			MustChangePassword: true,
			CreatedAt:          created,
			UpdatedAt:          created,
		}
		if err := s.UpsertUser(ctx, u); err != nil {
			t.Fatalf("UpsertUser: %v", err)
		}
		got, err := s.GetUser(ctx, "alice")
		if err != nil {
			t.Fatalf("GetUser: %v", err)
		}
		if got.Username != "alice" || got.PasswordHash != "$2a$10$hash1" || !got.MustChangePassword {
			t.Fatalf("用户字段回读错误: %+v", got)
		}
		if got.CreatedAt.UnixMilli() != created.UnixMilli() || got.UpdatedAt.UnixMilli() != created.UnixMilli() {
			t.Fatalf("用户时间回读错误: %+v", got)
		}

		// 缺失 → ErrNotFound。
		if _, err := s.GetUser(ctx, "nobody"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("缺失用户应 ErrNotFound, got %v", err)
		}

		// 覆盖：密码哈希与 must_change 标志都换掉（含 created_at 整行覆盖）。
		updated := now.Add(-1 * time.Hour)
		u2 := store.User{
			Username:           "alice",
			PasswordHash:       "$2a$10$hash2",
			MustChangePassword: false,
			CreatedAt:          updated,
			UpdatedAt:          updated,
		}
		if err := s.UpsertUser(ctx, u2); err != nil {
			t.Fatalf("UpsertUser 覆盖: %v", err)
		}
		got2, err := s.GetUser(ctx, "alice")
		if err != nil {
			t.Fatalf("GetUser 覆盖后: %v", err)
		}
		if got2.PasswordHash != "$2a$10$hash2" || got2.MustChangePassword {
			t.Fatalf("覆盖应替换密码哈希与 must_change 标志: %+v", got2)
		}
		if got2.UpdatedAt.UnixMilli() != updated.UnixMilli() {
			t.Fatalf("覆盖应更新 updated_at: %+v", got2)
		}
	})

	t.Run("SessionExpirySemantics", func(t *testing.T) {
		cleanupTables(t, s)
		live := store.Session{
			TokenHash: "th_live",
			Username:  "alice",
			ExpiresAt: now.Add(time.Hour),
			CreatedAt: now,
		}
		if err := s.CreateSession(ctx, live); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		got, err := s.GetSession(ctx, "th_live")
		if err != nil {
			t.Fatalf("GetSession: %v", err)
		}
		if got.Username != "alice" || got.ExpiresAt.UnixMilli() != live.ExpiresAt.UnixMilli() ||
			got.CreatedAt.UnixMilli() != live.CreatedAt.UnixMilli() {
			t.Fatalf("会话字段回读错误: %+v", got)
		}

		// 过期视同 ErrNotFound。
		if err := s.CreateSession(ctx, store.Session{
			TokenHash: "th_dead",
			Username:  "bob",
			ExpiresAt: now.Add(-time.Minute),
			CreatedAt: now.Add(-time.Hour),
		}); err != nil {
			t.Fatalf("CreateSession 过期: %v", err)
		}
		if _, err := s.GetSession(ctx, "th_dead"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("过期会话应 ErrNotFound, got %v", err)
		}

		// 删除后查不到；不存在也返回 nil（幂等）。
		if err := s.DeleteSession(ctx, "th_live"); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		if _, err := s.GetSession(ctx, "th_live"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("删除后应 ErrNotFound, got %v", err)
		}
		if err := s.DeleteSession(ctx, "th_live"); err != nil {
			t.Fatalf("DeleteSession 重复删除应幂等, got %v", err)
		}
	})

	t.Run("APIKeyHashLookupRevokedTouch", func(t *testing.T) {
		cleanupTables(t, s)
		k1 := store.APIKey{
			ID: "key_1", Name: "ci", KeyHash: "hash_1", KeyPrefix: "pk_1",
			CreatedAt: now.Add(-2 * time.Hour),
		}
		k2 := store.APIKey{
			ID: "key_2", Name: "bot", KeyHash: "hash_2", KeyPrefix: "pk_2",
			CreatedAt: now.Add(-1 * time.Hour),
		}
		if err := s.CreateAPIKey(ctx, k1); err != nil {
			t.Fatalf("CreateAPIKey: %v", err)
		}
		if err := s.CreateAPIKey(ctx, k2); err != nil {
			t.Fatalf("CreateAPIKey 2: %v", err)
		}

		// key_hash 唯一冲突 → ErrConflict。
		dup := k2
		dup.ID = "key_3"
		if err := s.CreateAPIKey(ctx, dup); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("重复 key_hash 应 ErrConflict, got %v", err)
		}

		// 按 hash 查询（含 revoked 的）。
		got, err := s.GetAPIKeyByHash(ctx, "hash_1")
		if err != nil {
			t.Fatalf("GetAPIKeyByHash: %v", err)
		}
		if got.ID != "key_1" || got.Name != "ci" || got.KeyPrefix != "pk_1" || got.Revoked || got.LastUsedAt != nil {
			t.Fatalf("API Key 字段回读错误: %+v", got)
		}
		if _, err := s.GetAPIKeyByHash(ctx, "hash_x"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("未知 hash 应 ErrNotFound, got %v", err)
		}

		// 触达：last_used_at 落库。
		at := now.Add(5 * time.Minute)
		if err := s.TouchAPIKey(ctx, "key_1", at); err != nil {
			t.Fatalf("TouchAPIKey: %v", err)
		}
		got, err = s.GetAPIKeyByHash(ctx, "hash_1")
		if err != nil {
			t.Fatalf("GetAPIKeyByHash 触达后: %v", err)
		}
		if got.LastUsedAt == nil || got.LastUsedAt.UnixMilli() != at.UnixMilli() {
			t.Fatalf("TouchAPIKey 应写入 last_used_at: %+v", got)
		}
		// 不存在的 ID 触达静默忽略（与 memstore 一致）。
		if err := s.TouchAPIKey(ctx, "key_x", at); err != nil {
			t.Fatalf("TouchAPIKey 不存在应忽略, got %v", err)
		}

		// 吊销后仍可按 hash 查到（Revoked=true）。
		if err := s.RevokeAPIKey(ctx, "key_1"); err != nil {
			t.Fatalf("RevokeAPIKey: %v", err)
		}
		got, err = s.GetAPIKeyByHash(ctx, "hash_1")
		if err != nil {
			t.Fatalf("GetAPIKeyByHash 吊销后: %v", err)
		}
		if !got.Revoked {
			t.Fatalf("吊销后 Revoked 应为 true: %+v", got)
		}
		// 重复吊销幂等（MySQL 变更行数为 0 不得误判不存在）。
		if err := s.RevokeAPIKey(ctx, "key_1"); err != nil {
			t.Fatalf("重复吊销应幂等, got %v", err)
		}
		if err := s.RevokeAPIKey(ctx, "key_x"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("吊销不存在的 key 应 ErrNotFound, got %v", err)
		}

		// ListAPIKeys 按 created_at DESC。
		list, err := s.ListAPIKeys(ctx)
		if err != nil {
			t.Fatalf("ListAPIKeys: %v", err)
		}
		ids := make([]string, 0, len(list))
		for _, k := range list {
			ids = append(ids, k.ID)
		}
		if !slices.Equal(ids, []string{"key_2", "key_1"}) {
			t.Fatalf("ListAPIKeys 应按 created_at desc [key_2 key_1], got %v", ids)
		}
	})

	t.Run("GetSettingMissingReturnsNil", func(t *testing.T) {
		cleanupTables(t, s)
		got, err := s.GetSetting(ctx, "missing.key")
		if err != nil {
			t.Fatalf("GetSetting 缺失: %v", err)
		}
		if got != nil {
			t.Fatalf("GetSetting 缺失应返回 (nil, nil), got %+v", got)
		}
	})

	t.Run("SetSettingOverwrite", func(t *testing.T) {
		cleanupTables(t, s)
		st := store.Setting{Key: "log.level", Value: "info", UpdatedAt: now}
		if err := s.SetSetting(ctx, st); err != nil {
			t.Fatalf("SetSetting: %v", err)
		}
		got, err := s.GetSetting(ctx, "log.level")
		if err != nil {
			t.Fatalf("GetSetting: %v", err)
		}
		if got == nil || got.Value != "info" || got.UpdatedAt.UnixMilli() != now.UnixMilli() {
			t.Fatalf("设置字段回读错误: %+v", got)
		}

		// 覆盖（upsert 更新分支）。
		at2 := now.Add(time.Minute)
		if err := s.SetSetting(ctx, store.Setting{Key: "log.level", Value: "debug", UpdatedAt: at2}); err != nil {
			t.Fatalf("SetSetting 覆盖: %v", err)
		}
		got, err = s.GetSetting(ctx, "log.level")
		if err != nil {
			t.Fatalf("GetSetting 覆盖后: %v", err)
		}
		if got == nil || got.Value != "debug" || got.UpdatedAt.UnixMilli() != at2.UnixMilli() {
			t.Fatalf("SetSetting 应覆盖 value 与 updated_at: %+v", got)
		}

		// ListSettings 按 key 升序。
		for _, item := range []store.Setting{
			{Key: "a.x", Value: "1", UpdatedAt: now},
			{Key: "z.y", Value: "2", UpdatedAt: now},
		} {
			if err := s.SetSetting(ctx, item); err != nil {
				t.Fatalf("SetSetting %s: %v", item.Key, err)
			}
		}
		list, err := s.ListSettings(ctx)
		if err != nil {
			t.Fatalf("ListSettings: %v", err)
		}
		keys := make([]string, 0, len(list))
		for _, item := range list {
			keys = append(keys, item.Key)
		}
		if !slices.Equal(keys, []string{"a.x", "log.level", "z.y"}) {
			t.Fatalf("ListSettings 应按 key asc [a.x log.level z.y], got %v", keys)
		}
	})

	t.Run("PluginSourceCRUD", func(t *testing.T) {
		cleanupTables(t, s)
		src := store.PluginSource{
			ID: "src_1", URL: "https://github.com/acme/push-plugins",
			Host: "github", Owner: "acme", Repo: "push-plugins",
			CreatedAt: now.Add(-2 * time.Hour),
		}
		if err := s.CreatePluginSource(ctx, src); err != nil {
			t.Fatalf("CreatePluginSource: %v", err)
		}
		got, err := s.GetPluginSource(ctx, "src_1")
		if err != nil {
			t.Fatalf("GetPluginSource: %v", err)
		}
		if got.URL != src.URL || got.Host != "github" || got.Owner != "acme" || got.Repo != "push-plugins" ||
			got.LastError != "" || got.LastCheckedAt != nil || got.PluginsJSON != "" ||
			got.CreatedAt.UnixMilli() != src.CreatedAt.UnixMilli() {
			t.Fatalf("源字段回读错误: %+v", got)
		}

		// ID 冲突 → ErrConflict。
		if err := s.CreatePluginSource(ctx, src); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("重复 ID 应 ErrConflict, got %v", err)
		}

		// 不存在 → ErrNotFound。
		if _, err := s.GetPluginSource(ctx, "src_x"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("缺失源应 ErrNotFound, got %v", err)
		}

		// Update 整行覆盖（含 last_error / last_checked_at）。
		checked := now.Add(-time.Hour)
		upd := store.PluginSource{
			ID: "src_1", URL: "https://gitee.com/acme/push-plugins",
			Host: "gitee", Owner: "acme", Repo: "push-plugins",
			LastError:     "rate limited",
			LastCheckedAt: &checked,
			PluginsJSON:   `[{"id":"webhook","version":"1.0.0"}]`,
			CreatedAt:     now.Add(-2 * time.Hour),
		}
		if err := s.UpdatePluginSource(ctx, upd); err != nil {
			t.Fatalf("UpdatePluginSource: %v", err)
		}
		got, err = s.GetPluginSource(ctx, "src_1")
		if err != nil {
			t.Fatalf("GetPluginSource 更新后: %v", err)
		}
		if got.URL != upd.URL || got.Host != "gitee" || got.LastError != "rate limited" ||
			got.LastCheckedAt == nil || got.LastCheckedAt.UnixMilli() != checked.UnixMilli() ||
			got.PluginsJSON != upd.PluginsJSON {
			t.Fatalf("UpdatePluginSource 应整行覆盖: %+v", got)
		}

		// Update 不存在 → ErrNotFound。
		missing := upd
		missing.ID = "src_x"
		if err := s.UpdatePluginSource(ctx, missing); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("更新缺失源应 ErrNotFound, got %v", err)
		}

		// ListPluginSources 按 created_at DESC。
		src2 := store.PluginSource{
			ID: "src_2", URL: "https://github.com/acme/more-plugins",
			Host: "github", Owner: "acme", Repo: "more-plugins",
			CreatedAt: now.Add(-time.Hour),
		}
		if err := s.CreatePluginSource(ctx, src2); err != nil {
			t.Fatalf("CreatePluginSource 2: %v", err)
		}
		list, err := s.ListPluginSources(ctx)
		if err != nil {
			t.Fatalf("ListPluginSources: %v", err)
		}
		ids := make([]string, 0, len(list))
		for _, p := range list {
			ids = append(ids, p.ID)
		}
		if !slices.Equal(ids, []string{"src_2", "src_1"}) {
			t.Fatalf("ListPluginSources 应按 created_at desc [src_2 src_1], got %v", ids)
		}

		// Delete：不存在 → ErrNotFound；删除后再删 → ErrNotFound。
		if err := s.DeletePluginSource(ctx, "src_1"); err != nil {
			t.Fatalf("DeletePluginSource: %v", err)
		}
		if _, err := s.GetPluginSource(ctx, "src_1"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("删除后应 ErrNotFound, got %v", err)
		}
		if err := s.DeletePluginSource(ctx, "src_1"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("重复删除应 ErrNotFound, got %v", err)
		}
	})

	// -----------------------------------------------------------------------
	// v6 消息内容模型：(app_id, idempotency_key) 联合唯一作用域、
	// format/metadata/attachments 落库回读、旧库行 app_id 缺省 "_"
	// -----------------------------------------------------------------------

	t.Run("IdempotencyScopedByAppID", func(t *testing.T) {
		cleanupTables(t, s)
		mk := func(id, appID, idemKey string) store.MessageRecord {
			m := mkMsg(id, "route_001", idemKey, nil)
			m.AppID = appID
			return m
		}
		one := func(id, msgID string) []store.OutboxRecord {
			return []store.OutboxRecord{mkOutbox(id, msgID, "ch_001", 0, core.OutboxStatusPending)}
		}

		// 同 key 不同 app_id：两条消息共存（联合唯一按 app 分作用域）。
		resA, err := s.Enqueue(ctx, mk("msg_sc_a", "app_a", "sc-key"), one("ob_sc_a", "msg_sc_a"))
		if err != nil || !resA.Created || resA.MessageID != "msg_sc_a" {
			t.Fatalf("app_a 入队: %+v err=%v", resA, err)
		}
		resB, err := s.Enqueue(ctx, mk("msg_sc_b", "app_b", "sc-key"), one("ob_sc_b", "msg_sc_b"))
		if err != nil || !resB.Created || resB.MessageID != "msg_sc_b" {
			t.Fatalf("app_b 同 key 应共存, got %+v err=%v", resB, err)
		}

		// 同 app 同 key：幂等命中已有消息，不写 outbox 行。
		resA2, err := s.Enqueue(ctx, mk("msg_sc_a2", "app_a", "sc-key"), one("ob_sc_a2", "msg_sc_a2"))
		if err != nil {
			t.Fatalf("Enqueue 幂等: %v", err)
		}
		if resA2.Created || resA2.MessageID != "msg_sc_a" {
			t.Fatalf("同 app 同 key 应命中 msg_sc_a, got %+v", resA2)
		}
		// 另一作用域命中自己，互不串扰。
		resB2, err := s.Enqueue(ctx, mk("msg_sc_b2", "app_b", "sc-key"), one("ob_sc_b2", "msg_sc_b2"))
		if err != nil || resB2.Created || resB2.MessageID != "msg_sc_b" {
			t.Fatalf("app_b 幂等应命中 msg_sc_b, got %+v err=%v", resB2, err)
		}

		// NULL 幂等键行为不变：同 app 多条 NULL 允许共存。
		for _, id := range []string{"msg_sc_n1", "msg_sc_n2"} {
			if _, err := s.Enqueue(ctx, mk(id, "app_a", ""), one("ob_"+id, id)); err != nil {
				t.Fatalf("NULL 幂等键共存 %s: %v", id, err)
			}
		}

		// 幂等命中不写 outbox：msg_sc_a 只有首条的投递行。
		detail, err := s.GetMessage(ctx, "msg_sc_a")
		if err != nil {
			t.Fatalf("GetMessage: %v", err)
		}
		if len(detail.Deliveries) != 1 || detail.Deliveries[0].ID != "ob_sc_a" {
			t.Fatalf("幂等命中不应写 outbox, got %+v", detail.Deliveries)
		}
	})

	t.Run("MessageContentFieldsRoundTrip", func(t *testing.T) {
		cleanupTables(t, s)
		msg := mkMsg("msg_v6_rt", "route_001", "", nil)
		msg.AppID = "app_v6"
		msg.Format = "markdown"
		msg.Metadata = map[string]string{"tenant": "acme", "billing": "tier-1", "trace_id": "abc-123"}
		msg.Attachments = []core.Attachment{
			{Type: "image", URL: "https://cdn.example.com/a.png", Name: "a.png", MIME: "image/png", Size: 12345},
			{Type: "file", URL: "https://cdn.example.com/b.pdf", Name: "b.pdf", MIME: "application/pdf", Size: 6789},
		}
		mustEnqueue(t, s, msg, mkOutbox("ob_v6_rt", "msg_v6_rt", "ch_001", 0, core.OutboxStatusPending))

		detail, err := s.GetMessage(ctx, "msg_v6_rt")
		if err != nil {
			t.Fatalf("GetMessage: %v", err)
		}
		got := detail.Message
		if got.AppID != "app_v6" || got.Format != "markdown" {
			t.Fatalf("app_id/format 回读错误: %+v", got)
		}
		// metadata 逐字段相等。
		if len(got.Metadata) != len(msg.Metadata) {
			t.Fatalf("metadata 条数错误: %+v", got.Metadata)
		}
		for k, v := range msg.Metadata {
			if got.Metadata[k] != v {
				t.Fatalf("metadata[%s] 应为 %q, got %q", k, v, got.Metadata[k])
			}
		}
		// attachments 逐字段相等。
		if !slices.Equal(got.Attachments, msg.Attachments) {
			t.Fatalf("attachments 应逐字段相等\n got %+v\nwant %+v", got.Attachments, msg.Attachments)
		}

		// ListMessages 同样带回新字段。
		list, err := s.ListMessages(ctx, store.MessageFilter{RouteID: "route_001"})
		if err != nil || len(list) != 1 {
			t.Fatalf("ListMessages: %d 条 err=%v", len(list), err)
		}
		lm := list[0]
		if lm.AppID != "app_v6" || lm.Format != "markdown" ||
			len(lm.Metadata) != 3 || !slices.Equal(lm.Attachments, msg.Attachments) {
			t.Fatalf("ListMessages 新字段回读错误: %+v", lm)
		}

		// 空 nil 存 NULL 读回 nil（format 空读回空）。
		msg2 := mkMsg("msg_v6_nil", "route_001", "", nil)
		msg2.AppID = "app_v6"
		mustEnqueue(t, s, msg2, mkOutbox("ob_v6_nil", "msg_v6_nil", "ch_001", 0, core.OutboxStatusPending))
		detail2, err := s.GetMessage(ctx, "msg_v6_nil")
		if err != nil {
			t.Fatalf("GetMessage nil 字段: %v", err)
		}
		if detail2.Message.Metadata != nil || detail2.Message.Attachments != nil {
			t.Fatalf("nil metadata/attachments 应读回 nil, got %+v / %+v",
				detail2.Message.Metadata, detail2.Message.Attachments)
		}
		if detail2.Message.Format != "" {
			t.Fatalf("空 format 应读回空, got %q", detail2.Message.Format)
		}
	})

	t.Run("LegacyRowAppIDDefault", func(t *testing.T) {
		cleanupTables(t, s)
		sqls := s.(*SQLStore)
		// 模拟迁移前（v1~v5 schema）写入的行：INSERT 不带 app_id，
		// v6 ADD COLUMN ... DEFAULT '_' 让旧行回填 "_"。
		nowMs := timeToMillis(now)
		_, err := sqls.exec(ctx, `INSERT INTO messages
			(id, route_id, idempotency_key, targets, payload, variables, priority, ttl_s, schedule_at, policy, status, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"msg_v6_legacy", "route_001", "legacy-key",
			`[{"kind":"user","id":"u1"}]`, `{"title":"legacy"}`, nil,
			string(core.PriorityNormal), int64(time.Hour/time.Second), nil, nil,
			core.MessageStatusQueued, nowMs, nowMs)
		if err != nil {
			t.Fatalf("插入旧库行: %v", err)
		}

		// 回读：app_id 缺省 "_"，新内容列为空/nil。
		detail, err := s.GetMessage(ctx, "msg_v6_legacy")
		if err != nil {
			t.Fatalf("GetMessage: %v", err)
		}
		if detail.Message.AppID != "_" {
			t.Fatalf("旧库行 app_id 应缺省 _, got %q", detail.Message.AppID)
		}
		if detail.Message.Format != "" || detail.Message.Metadata != nil || detail.Message.Attachments != nil {
			t.Fatalf("旧库行新列应为空/nil, got %+v", detail.Message)
		}

		// 旧行位于 "_" 作用域：同 "_" + 同 key 幂等命中它。
		msg := mkMsg("msg_v6_legacy2", "route_001", "legacy-key", nil)
		msg.AppID = "_"
		res, err := s.Enqueue(ctx, msg, []store.OutboxRecord{
			mkOutbox("ob_v6_legacy2", "msg_v6_legacy2", "ch_001", 0, core.OutboxStatusPending),
		})
		if err != nil {
			t.Fatalf("Enqueue: %v", err)
		}
		if res.Created || res.MessageID != "msg_v6_legacy" {
			t.Fatalf("同 _ 作用域同 key 应命中 msg_v6_legacy, got %+v", res)
		}
		// 其他作用域同 key 不受影响（新消息正常创建）。
		msg3 := mkMsg("msg_v6_legacy3", "route_001", "legacy-key", nil)
		msg3.AppID = "app_other"
		res3, err := s.Enqueue(ctx, msg3, []store.OutboxRecord{
			mkOutbox("ob_v6_legacy3", "msg_v6_legacy3", "ch_001", 0, core.OutboxStatusPending),
		})
		if err != nil || !res3.Created || res3.MessageID != "msg_v6_legacy3" {
			t.Fatalf("其他作用域同 key 应新建, got %+v err=%v", res3, err)
		}
	})

	// —— 性能层（v8）：QueueDepth / 摘要瘦身查询 / ListRunsPage ——

	t.Run("QueueDepthSemantics", func(t *testing.T) {
		cleanupTables(t, s)

		// 空队列：depth=0，age=0。
		depth, age, err := s.QueueDepth(ctx)
		if err != nil || depth != 0 || age != 0 {
			t.Fatalf("空队列应 (0, 0), got (%d, %d) err=%v", depth, age, err)
		}

		// 混合状态：pending 到期 10s、waiting 到期 2s、pending 未来调度 1h、
		// leased / succeeded / dead / suppressed 各一。
		t0 := time.Now()
		obP := mkOutbox("ob_qd_p", "msg_qd", "ch_001", 0, core.OutboxStatusPending)
		obP.NextAttemptAt = t0.Add(-10 * time.Second)
		obW := mkOutbox("ob_qd_w", "msg_qd", "ch_002", 1, core.OutboxStatusWaiting)
		obW.NextAttemptAt = t0.Add(-2 * time.Second)
		obF := mkOutbox("ob_qd_f", "msg_qd", "ch_003", 2, core.OutboxStatusPending)
		obF.NextAttemptAt = t0.Add(time.Hour) // 未来调度：计深度但不拉长 age
		obL := mkOutbox("ob_qd_l", "msg_qd", "ch_004", 3, core.OutboxStatusLeased)
		obOK := mkOutbox("ob_qd_ok", "msg_qd", "ch_005", 4, core.OutboxStatusSucceeded)
		obD := mkOutbox("ob_qd_d", "msg_qd", "ch_006", 5, core.OutboxStatusDead)
		obS := mkOutbox("ob_qd_s", "msg_qd", "ch_007", 6, core.OutboxStatusSuppressed)
		mustEnqueue(t, s, mkMsg("msg_qd", "route_qd", "", nil), obP, obW, obF, obL, obOK, obD, obS)

		// depth = pending+waiting = 3（leased/终态不计）；
		// age ≈ 10s（now - MIN(next_attempt_at) = now - (t0-10s)）。
		depth, age, err = s.QueueDepth(ctx)
		if err != nil {
			t.Fatalf("QueueDepth: %v", err)
		}
		if depth != 3 {
			t.Fatalf("depth 应 3（pending+waiting）, got %d", depth)
		}
		if age < 9 || age > 30 {
			t.Fatalf("oldest age 应≈10s, got %d", age)
		}

		// 清空后回零（含"仅未来调度 → age=0"的钳制语义）。
		cleanupTables(t, s)
		obF2 := obF
		obF2.MessageID = "msg_qd2"
		mustEnqueue(t, s, mkMsg("msg_qd2", "route_qd", "", nil), obF2)
		depth, age, err = s.QueueDepth(ctx)
		if err != nil || depth != 1 || age != 0 {
			t.Fatalf("仅未来调度应 (1, 0), got (%d, %d) err=%v", depth, age, err)
		}
	})

	t.Run("ListMessageSummariesSlim", func(t *testing.T) {
		cleanupTables(t, s)
		msg := mkMsg("msg_sum", "route_sum", "sum-key", nil)
		msg.Format = "markdown"
		msg.Payload = map[string]any{"title": strings.Repeat("x", 4096), "body": strings.Repeat("y", 4096)}
		msg.Attachments = []core.Attachment{{Type: "file", URL: "https://cdn.example.com/big.bin", Name: "big.bin"}}
		mustEnqueue(t, s, msg, mkOutbox("ob_sum", "msg_sum", "ch_001", 0, core.OutboxStatusPending))

		// 摘要回读与全量逐字段一致（瘦身不改语义）。
		sums, err := s.ListMessageSummaries(ctx, store.MessageFilter{RouteID: "route_sum"})
		if err != nil || len(sums) != 1 {
			t.Fatalf("ListMessageSummaries: %d 条 err=%v", len(sums), err)
		}
		sm := sums[0]
		full, err := s.ListMessages(ctx, store.MessageFilter{RouteID: "route_sum"})
		if err != nil || len(full) != 1 {
			t.Fatalf("ListMessages: %d 条 err=%v", len(full), err)
		}
		fm := full[0]
		if sm.ID != fm.ID || sm.RouteID != fm.RouteID || sm.Status != fm.Status ||
			sm.Priority != fm.Priority || sm.IdempotencyKey != fm.IdempotencyKey ||
			!sm.CreatedAt.Equal(fm.CreatedAt) || !sm.UpdatedAt.Equal(fm.UpdatedAt) {
			t.Fatalf("摘要与全量不一致:\n got %+v\nwant %+v", sm, fm)
		}

		// 明细仍全量（GetMessage 载 payload/attachments）。
		detail, err := s.GetMessage(ctx, "msg_sum")
		if err != nil {
			t.Fatalf("GetMessage: %v", err)
		}
		if len(detail.Message.Payload) != 2 || len(detail.Message.Attachments) != 1 {
			t.Fatalf("GetMessage 明细应全量, got payload=%d attachments=%d",
				len(detail.Message.Payload), len(detail.Message.Attachments))
		}

		// 过滤/分页语义与 ListMessages 一致：status 过滤、limit 缺省 50、offset 越界空切片。
		byStatus, err := s.ListMessageSummaries(ctx, store.MessageFilter{Status: core.MessageStatusQueued})
		if err != nil || len(byStatus) != 1 {
			t.Fatalf("摘要 status 过滤: %d 条 err=%v", len(byStatus), err)
		}
		def, err := s.ListMessageSummaries(ctx, store.MessageFilter{})
		if err != nil || len(def) != 1 {
			t.Fatalf("摘要缺省 limit: %d 条 err=%v", len(def), err)
		}
		over, err := s.ListMessageSummaries(ctx, store.MessageFilter{Limit: 10, Offset: 99})
		if err != nil || over == nil || len(over) != 0 {
			t.Fatalf("摘要 offset 越界应空切片, got %+v err=%v", over, err)
		}
	})

	t.Run("ListRunsPageTotal", func(t *testing.T) {
		cleanupTables(t, s)
		mkRun := func(id, routeID string, ago time.Duration) store.RunRecord {
			ts := now.Add(-ago)
			return store.RunRecord{
				ID: id, RouteID: routeID, MessageID: "msg_run",
				Status: core.RunStatusSucceeded, CreatedAt: ts, UpdatedAt: ts,
			}
		}
		if err := s.CreateRun(ctx, mkRun("run_pg_1", "route_pg", 3*time.Minute)); err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CreateRun(ctx, mkRun("run_pg_2", "route_pg", 1*time.Minute)); err != nil {
			t.Fatalf("CreateRun: %v", err)
		}
		if err := s.CreateRun(ctx, mkRun("run_other", "route_other", 2*time.Minute)); err != nil {
			t.Fatalf("CreateRun: %v", err)
		}

		// 按路由：total=2，created_at 新→旧。
		items, total, err := s.ListRunsPage(ctx, "route_pg", 0, 0)
		if err != nil || total != 2 || len(items) != 2 {
			t.Fatalf("ListRunsPage(route_pg) = %d 条 total=%d err=%v", len(items), total, err)
		}
		if items[0].ID != "run_pg_2" || items[1].ID != "run_pg_1" {
			t.Fatalf("运行应 run_pg_2, run_pg_1（created_at desc）, got %+v", items)
		}

		// 分页：limit=1/offset=1，total 恒 2；offset 越界空页。
		p, tp, err := s.ListRunsPage(ctx, "route_pg", 1, 1)
		if err != nil || tp != 2 || len(p) != 1 || p[0].ID != "run_pg_1" {
			t.Fatalf("第 2 页应 run_pg_1 total=2, got %+v total=%d err=%v", p, tp, err)
		}
		over, to, err := s.ListRunsPage(ctx, "route_pg", 1, 9)
		if err != nil || to != 2 || len(over) != 0 {
			t.Fatalf("offset 越界应空页 total=2, got %+v total=%d err=%v", over, to, err)
		}

		// routeID 为空 = 全部，total=3。
		all, ta, err := s.ListRunsPage(ctx, "", 0, 0)
		if err != nil || ta != 3 || len(all) != 3 {
			t.Fatalf("ListRunsPage(全部) = %d 条 total=%d err=%v", len(all), ta, err)
		}
	})
}

// ---------------------------------------------------------------------------
// PostgreSQL 集成测试
// ---------------------------------------------------------------------------

func TestIntegrationPostgres(t *testing.T) {
	dsn := skipIfNoDSN(t, "HERALD_TEST_PG_DSN")
	s := openTestStore(t, "postgres", dsn)
	runContractTests(t, s)
}

// ---------------------------------------------------------------------------
// MySQL 集成测试
// ---------------------------------------------------------------------------

func TestIntegrationMySQL(t *testing.T) {
	dsn := skipIfNoDSN(t, "HERALD_TEST_MYSQL_DSN")
	s := openTestStore(t, "mysql", dsn)
	runContractTests(t, s)
}
