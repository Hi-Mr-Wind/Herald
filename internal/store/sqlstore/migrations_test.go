package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

// ---------------------------------------------------------------------------
// 幂等辅助（无需 DSN）
// ---------------------------------------------------------------------------

func TestIsCreateIndex(t *testing.T) {
	for _, tc := range []struct {
		stmt string
		want bool
	}{
		{"CREATE INDEX idx_a ON t (c)", true},
		{"CREATE UNIQUE INDEX idx_b ON t (c)", true},
		{"-- 注释\nCREATE INDEX idx_c ON t (c)", true},
		{"-- 迁移 v8：注释\n\nCREATE INDEX IF NOT EXISTS idx_d ON t (c)", true},
		{"CREATE TABLE t (id INT)", false},
		{"ALTER TABLE t ADD COLUMN c INT", false},
		{"DROP INDEX idx_a", false},
		{"-- 只有注释\n", false},
	} {
		if got := isCreateIndex(tc.stmt); got != tc.want {
			t.Errorf("isCreateIndex(%q) = %v, want %v", tc.stmt, got, tc.want)
		}
	}
}

func TestIsDuplicateIndexErr(t *testing.T) {
	// MySQL 1061 Duplicate key name → 索引已存在。
	if !isDuplicateIndexErr(&mysql.MySQLError{Number: 1061, Message: "Duplicate key name 'idx_a'"}) {
		t.Error("mysql 1061 应识别为索引已存在")
	}
	// PG 42P07 / 42710 → 已存在。
	if !isDuplicateIndexErr(&pgconn.PgError{Code: "42P07"}) {
		t.Error("pg 42P07 应识别为索引已存在")
	}
	if !isDuplicateIndexErr(&pgconn.PgError{Code: "42710"}) {
		t.Error("pg 42710 应识别为索引已存在")
	}
	// 行级唯一冲突绝不能放行（23505 / 1062）。
	if isDuplicateIndexErr(&pgconn.PgError{Code: "23505"}) {
		t.Error("pg 23505 行级唯一冲突不应被吞掉")
	}
	if isDuplicateIndexErr(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}) {
		t.Error("mysql 1062 行级唯一冲突不应被吞掉")
	}
	// 其他错误原样。
	if isDuplicateIndexErr(errors.New("boom")) || isDuplicateIndexErr(nil) {
		t.Error("普通错误/nil 不应识别为索引已存在")
	}
}

// ---------------------------------------------------------------------------
// v8 索引迁移（真实库集成；DSN 门控 + test 库名护栏复用 skipIfNoDSN）
// ---------------------------------------------------------------------------

// v8IndexWant 是 v8 迁移必须存在的索引（索引名 → 表名）。
// messages(app_id, idempotency_key) 唯一索引 idx_messages_app_idem 由 v6 建立，契约跳过。
var v8IndexWant = map[string]string{
	"idx_outbox_status_next":     "outbox",
	"idx_outbox_message_id":      "outbox",
	"idx_outbox_updated_at":      "outbox",
	"idx_messages_route_created": "messages",
	"idx_messages_status":        "messages",
	"idx_messages_created_at":    "messages",
	"idx_attempts_outbox_id":     "delivery_attempts",
	"idx_runs_route_created":     "runs",
	"idx_runs_created_at":        "runs",
	"idx_node_runs_run_id":       "node_runs",
	"idx_audit_events_at":        "audit_events",
	"idx_sessions_expires_at":    "sessions",
	// v6 幂等唯一索引（应持续存在，v8 跳过不重建）。
	"idx_messages_app_idem": "messages",
}

// allTables 是迁移建出的全部表（含台账），用于"全新库"路径重建。
var allTables = []string{
	"delivery_attempts", "outbox", "messages", "node_runs", "runs", "routes", "channels",
	"audit_events", "users", "sessions", "api_keys", "settings", "plugin_sources", "assets",
	"schema_migrations",
}

// migrateV8FreshAndIdempotent 在给定库上验证 v8 索引迁移：
//  1. DROP 全部表 → Migrate 全新建齐（v1..v8 逐版本执行，含 v8 索引）；
//  2. 台账 MAX(version)=迁移列表末版；
//  3. 逐一断言索引存在；
//  4. 重复 Migrate 幂等（台账跳过）；删 v8 台账行重放 → 索引已存在不报错（IF NOT EXISTS /
//     忽略重复错误路径），索引不重复。
func migrateV8FreshAndIdempotent(t *testing.T, driver, dsn string, check func(t *testing.T, db *sql.DB)) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(driver, dsn)
	if err != nil {
		t.Fatalf("Open(%s): %v", driver, err)
	}
	sqls := s.(*SQLStore)
	defer sqls.db.Close() //nolint:errcheck // 测试收尾

	// 全新库路径：整库重建。
	for _, table := range allTables {
		if _, err := sqls.db.Exec("DROP TABLE IF EXISTS " + table); err != nil {
			t.Fatalf("DROP %s: %v", table, err)
		}
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("全新库 Migrate: %v", err)
	}

	var maxVer int
	if err := sqls.db.QueryRow("SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&maxVer); err != nil {
		t.Fatalf("查迁移台账: %v", err)
	}
	// 期望等于迁移列表末版（当前 v10：plugin_source_plugins；新增迁移时同步推进）。
	if want := len(migrations); maxVer != want {
		t.Fatalf("台账 MAX(version) = %d, want %d", maxVer, want)
	}

	check(t, sqls.db)

	// 幂等：重复 Migrate 无副作用。
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("重复 Migrate: %v", err)
	}

	// 索引已存在路径：删掉 v8 台账行重放 v8（所有索引已建好）——
	// PG 走 IF NOT EXISTS；MySQL 走忽略 1061。两条路都不许报错、不许建出重复索引。
	if _, err := sqls.db.Exec("DELETE FROM schema_migrations WHERE version = 8"); err != nil {
		t.Fatalf("删 v8 台账: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("索引已存在时重放 v8: %v", err)
	}
	check(t, sqls.db)
}

// TestMigrationV8IndexesPostgres 在真实 PG 上跑 v8 索引迁移（DSN: HERALD_TEST_PG_DSN）。
func TestMigrationV8IndexesPostgres(t *testing.T) {
	dsn := skipIfNoDSN(t, "HERALD_TEST_PG_DSN")
	migrateV8FreshAndIdempotent(t, "postgres", dsn, func(t *testing.T, db *sql.DB) {
		for name, table := range v8IndexWant {
			var n int
			err := db.QueryRow(
				`SELECT COUNT(*) FROM pg_indexes
				 WHERE schemaname = current_schema() AND tablename = $1 AND indexname = $2`,
				table, name).Scan(&n)
			if err != nil {
				t.Fatalf("查 pg_indexes: %v", err)
			}
			if n != 1 {
				t.Fatalf("索引 %s(%s) 应恰好存在 1 个, got %d", name, table, n)
			}
		}
	})
}

// TestMigrationV8IndexesMySQL 在真实 MySQL 上跑 v8 索引迁移（DSN: HERALD_TEST_MYSQL_DSN）。
func TestMigrationV8IndexesMySQL(t *testing.T) {
	dsn := skipIfNoDSN(t, "HERALD_TEST_MYSQL_DSN")
	migrateV8FreshAndIdempotent(t, "mysql", dsn, func(t *testing.T, db *sql.DB) {
		for name, table := range v8IndexWant {
			var n int
			err := db.QueryRow(
				`SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics
				 WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?`,
				table, name).Scan(&n)
			if err != nil {
				t.Fatalf("查 information_schema.statistics: %v", err)
			}
			if n != 1 {
				t.Fatalf("索引 %s(%s) 应恰好存在 1 个, got %d", name, table, n)
			}
		}
	})
}
