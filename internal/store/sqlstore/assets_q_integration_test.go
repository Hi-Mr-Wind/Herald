package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// ---------------------------------------------------------------------------
// v9 assets 迁移（真实库集成；DSN 门控 + test 库名护栏复用 skipIfNoDSN）
// ---------------------------------------------------------------------------

// migrateV9FreshAndIdempotent 在给定库上验证 v9 资产表迁移：
//  1. DROP 全部表 → Migrate 全新建齐（v1..v9）；
//  2. assets 表列齐（id/sha256/name/mime/size/created_at）；
//  3. sha256 唯一索引 + created_at 索引存在；
//  4. 重复 Migrate 幂等；删 v9 台账行重放 → 不报错、索引不重复。
func migrateV9FreshAndIdempotent(t *testing.T, driver, dsn string, hasIndex func(t *testing.T, db *sql.DB, table, name string) bool) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(driver, dsn)
	if err != nil {
		t.Fatalf("Open(%s): %v", driver, err)
	}
	sqls := s.(*SQLStore)
	defer sqls.db.Close() //nolint:errcheck // 测试收尾

	for _, table := range allTables {
		if _, err := sqls.db.Exec("DROP TABLE IF EXISTS " + table); err != nil {
			t.Fatalf("DROP %s: %v", table, err)
		}
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("全新库 Migrate: %v", err)
	}

	// 列齐全。
	rows, err := sqls.db.Query("SELECT * FROM assets LIMIT 0")
	if err != nil {
		t.Fatalf("assets 表应存在: %v", err)
	}
	cols, err := rows.Columns()
	rows.Close()
	if err != nil {
		t.Fatalf("assets 列: %v", err)
	}
	for _, want := range []string{"id", "sha256", "name", "mime", "size", "created_at"} {
		found := false
		for _, c := range cols {
			if strings.EqualFold(c, want) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("assets 缺列 %s（实际 %v）", want, cols)
		}
	}

	if !hasIndex(t, sqls.db, "assets", "uq_assets_sha256") {
		t.Fatal("uq_assets_sha256 应存在（内容去重唯一键）")
	}
	if !hasIndex(t, sqls.db, "assets", "idx_assets_created_at") {
		t.Fatal("idx_assets_created_at 应存在（列表排序）")
	}

	// 幂等：重复 Migrate 无副作用。
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("重复 Migrate: %v", err)
	}
	// 表已存在路径：删 v9 台账行重放（CREATE TABLE IF NOT EXISTS / 索引容忍重复）。
	if _, err := sqls.db.Exec("DELETE FROM schema_migrations WHERE version = 9"); err != nil {
		t.Fatalf("删 v9 台账: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("表/索引已存在时重放 v9: %v", err)
	}
	if !hasIndex(t, sqls.db, "assets", "uq_assets_sha256") {
		t.Fatal("重放后 uq_assets_sha256 应仍在")
	}
}

// TestMigrationV9AssetsPostgres 在真实 PG 上跑 v9 资产迁移（DSN: HERALD_TEST_PG_DSN）。
func TestMigrationV9AssetsPostgres(t *testing.T) {
	dsn := skipIfNoDSN(t, "HERALD_TEST_PG_DSN")
	migrateV9FreshAndIdempotent(t, "postgres", dsn, func(t *testing.T, db *sql.DB, table, name string) bool {
		var n int
		err := db.QueryRow(
			`SELECT COUNT(*) FROM pg_indexes
			 WHERE schemaname = current_schema() AND tablename = $1 AND indexname = $2`,
			table, name).Scan(&n)
		if err != nil {
			t.Fatalf("查 pg_indexes: %v", err)
		}
		return n >= 1
	})
}

// TestMigrationV9AssetsMySQL 在真实 MySQL 上跑 v9 资产迁移（DSN: HERALD_TEST_MYSQL_DSN）。
func TestMigrationV9AssetsMySQL(t *testing.T) {
	dsn := skipIfNoDSN(t, "HERALD_TEST_MYSQL_DSN")
	migrateV9FreshAndIdempotent(t, "mysql", dsn, func(t *testing.T, db *sql.DB, table, name string) bool {
		var n int
		err := db.QueryRow(
			`SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics
			 WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?`,
			table, name).Scan(&n)
		if err != nil {
			t.Fatalf("查 information_schema.statistics: %v", err)
		}
		return n >= 1
	})
}

// ---------------------------------------------------------------------------
// 资产库 + q 检索（真实库契约）
// ---------------------------------------------------------------------------

// TestAssetsAndSearchSQLPostgres 在真实 PG 上验证资产 CRUD/去重 与
// payload q 检索（大小写不敏感 + % 与 _ 字面量转义 + 过滤组合）。
func TestAssetsAndSearchSQLPostgres(t *testing.T) {
	dsn := skipIfNoDSN(t, "HERALD_TEST_PG_DSN")
	s := openTestStore(t, "postgres", dsn)
	cleanupTables(t, s)
	ctx := context.Background()

	t.Run("Assets", func(t *testing.T) {
		a1 := store.AssetRecord{
			ID: "ast_" + strings.Repeat("a", 32), SHA256: strings.Repeat("1", 64),
			Name: "chart.png", MIME: "image/png", Size: 1234, CreatedAt: time.Now(),
		}
		if rec, created, err := s.CreateAsset(ctx, a1); err != nil || !created || rec.ID != a1.ID {
			t.Fatalf("CreateAsset 首次: %+v created=%v err=%v", rec, created, err)
		}
		// 同内容重复 → 原条目、created=false、不改名。
		dup := a1
		dup.Name = "renamed.png"
		rec2, created2, err := s.CreateAsset(ctx, dup)
		if err != nil || created2 {
			t.Fatalf("重复上传: created=%v err=%v", created2, err)
		}
		if rec2.ID != a1.ID || rec2.Name != "chart.png" {
			t.Fatalf("重复上传应返回原条目, got %+v", rec2)
		}
		bySHA, err := s.GetAssetBySHA256(ctx, a1.SHA256)
		if err != nil || bySHA.ID != a1.ID {
			t.Fatalf("GetAssetBySHA256: %+v err=%v", bySHA, err)
		}
		if _, err := s.GetAsset(ctx, "ast_missing"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("缺失应 ErrNotFound, got %v", err)
		}
		// 分页 + total。
		a2 := store.AssetRecord{
			ID: "ast_" + strings.Repeat("b", 32), SHA256: strings.Repeat("2", 64),
			Name: "b.pdf", MIME: "application/pdf", Size: 9, CreatedAt: time.Now().Add(time.Second),
		}
		if _, created, err := s.CreateAsset(ctx, a2); err != nil || !created {
			t.Fatalf("CreateAsset a2: %v", err)
		}
		list, total, err := s.ListAssets(ctx, 1, 0)
		if err != nil || total != 2 || len(list) != 1 || list[0].ID != a2.ID {
			t.Fatalf("ListAssets: total=%d list=%+v err=%v", total, list, err)
		}
		// 删除。
		if err := s.DeleteAsset(ctx, a1.ID); err != nil {
			t.Fatalf("DeleteAsset: %v", err)
		}
		if err := s.DeleteAsset(ctx, a1.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("重复删除应 ErrNotFound, got %v", err)
		}
	})

	t.Run("QSearch", func(t *testing.T) {
		enqueueQ := func(id, routeID, status string, payload map[string]any) {
			t.Helper()
			msg := store.MessageRecord{
				ID: id, AppID: "_", RouteID: routeID, Status: status,
				Payload: payload, CreatedAt: time.Now(), UpdatedAt: time.Now(),
			}
			if _, err := s.Enqueue(ctx, msg, nil); err != nil {
				t.Fatalf("Enqueue %s: %v", id, err)
			}
		}
		enqueueQ("q1", "rq-a", core.MessageStatusQueued, map[string]any{
			"title": "Deploy Finished", "content": "progress at 100%_done",
		})
		enqueueQ("q2", "rq-a", core.MessageStatusSent, map[string]any{
			"title": "Disk Alert", "content": "disk usage 92%",
		})

		ids := func(f store.MessageFilter) []string {
			t.Helper()
			list, err := s.ListMessageSummaries(ctx, f)
			if err != nil {
				t.Fatalf("ListMessageSummaries: %v", err)
			}
			out := make([]string, 0, len(list))
			for _, m := range list {
				out = append(out, m.ID)
			}
			return out
		}

		// 大小写不敏感（PG 的 LIKE 敏感，走 LOWER 两侧）。
		if got := ids(store.MessageFilter{Q: "deploy fin"}); len(got) != 1 || got[0] != "q1" {
			t.Fatalf("q=deploy fin 应命中 q1, got %v", got)
		}
		// % 与 _ 转义为字面量。
		if got := ids(store.MessageFilter{Q: "100%_done"}); len(got) != 1 || got[0] != "q1" {
			t.Fatalf(`q=100%%_done 应字面量命中 q1, got %v`, got)
		}
		if got := ids(store.MessageFilter{Q: "92%x"}); len(got) != 0 {
			t.Fatalf("q=92%%x 不应命中（%% 非通配符）, got %v", got)
		}
		if got := ids(store.MessageFilter{Q: "usage 92%_"}); len(got) != 0 {
			t.Fatalf("q=usage 92%%_ 不应命中, got %v", got)
		}
		// 与 route_id / status 组合。
		if got := ids(store.MessageFilter{Q: "disk", RouteID: "rq-a", Status: core.MessageStatusSent}); len(got) != 1 || got[0] != "q2" {
			t.Fatalf("q+route+status 组合失败, got %v", got)
		}
		if got := ids(store.MessageFilter{Q: "disk", RouteID: "rq-zzz"}); len(got) != 0 {
			t.Fatalf("q+route 不匹配应为空, got %v", got)
		}
		// 全量 ListMessages 同语义。
		full, err := s.ListMessages(ctx, store.MessageFilter{Q: "DEPLOY"})
		if err != nil || len(full) != 1 || full[0].ID != "q1" {
			t.Fatalf("ListMessages q=DEPLOY: %+v err=%v", full, err)
		}
	})
}
