package sqlstore

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// migration 定义一个按序执行的迁移版本。
// 每个版本对应 pgsql / mysql 两份 DDL 文件（方言差异只允许出现在 SQL 文件里）。
type migration struct {
	version int
	name    string
	pgFile  string
	myFile  string
}

// migrations 是有序迁移列表，按 version 升序执行；已应用的版本由台账跳过。
var migrations = []migration{
	{version: 1, name: "initial_schema", pgFile: "migrations/pgsql.sql", myFile: "migrations/mysql.sql"},
	{version: 2, name: "policy_seq", pgFile: "migrations/pgsql_v2.sql", myFile: "migrations/mysql_v2.sql"},
	{version: 3, name: "pipeline_runs", pgFile: "migrations/pgsql_v3.sql", myFile: "migrations/mysql_v3.sql"},
	{version: 4, name: "message_history_audit", pgFile: "migrations/pgsql_v4.sql", myFile: "migrations/mysql_v4.sql"},
	{version: 5, name: "admin_plane", pgFile: "migrations/pgsql_v5.sql", myFile: "migrations/mysql_v5.sql"},
	{version: 6, name: "message_content", pgFile: "migrations/pgsql_v6.sql", myFile: "migrations/mysql_v6.sql"},
	{version: 7, name: "delivery_callback", pgFile: "migrations/pgsql_v7.sql", myFile: "migrations/mysql_v7.sql"},
	{version: 8, name: "query_indexes", pgFile: "migrations/pgsql_v8.sql", myFile: "migrations/mysql_v8.sql"},
	{version: 9, name: "assets", pgFile: "migrations/pgsql_v9.sql", myFile: "migrations/mysql_v9.sql"},
	{version: 10, name: "plugin_source_plugins", pgFile: "migrations/pgsql_v10.sql", myFile: "migrations/mysql_v10.sql"},
}

// migrate 幂等建表：先建 schema_migrations 台账，再按序执行尚未应用的迁移语句。
func (s *SQLStore) migrate(ctx context.Context) error {
	// 建台账表（幂等）。
	createLedger := `CREATE TABLE IF NOT EXISTS schema_migrations (
		version   INT PRIMARY KEY,
		applied_at BIGINT NOT NULL
	)`
	if _, err := s.exec(ctx, createLedger); err != nil {
		return fmt.Errorf("建 schema_migrations 表: %w", err)
	}

	// 按序执行迁移，已应用的跳过。
	for _, m := range migrations {
		applied, err := s.migrationApplied(ctx, m.version)
		if err != nil {
			return fmt.Errorf("查迁移 %d 状态: %w", m.version, err)
		}
		if applied {
			continue
		}

		// 读取该版本对应方言的 DDL。
		file := m.myFile
		if s.dialect == dialectPostgres {
			file = m.pgFile
		}
		data, err := migrationFS.ReadFile(file)
		if err != nil {
			return fmt.Errorf("读 %s: %w", file, err)
		}

		// 逐条执行 DDL 语句（以 ; 分隔）。
		for _, stmt := range splitSQL(string(data)) {
			if _, err := s.exec(ctx, stmt); err != nil {
				// CREATE INDEX 撞同名索引（v1~v5 已建 / 手工库预建）→ 视为已存在跳过。
				// MySQL 8 的 CREATE INDEX 无 IF NOT EXISTS，靠这条兜幂等；PG 走
				// IF NOT EXISTS 不会触发，此处是双保险（42P07/42710）。
				if isCreateIndex(stmt) && isDuplicateIndexErr(err) {
					continue
				}
				return fmt.Errorf("执行迁移 %d (%s) 语句 %q: %w", m.version, m.name, truncate(stmt, 80), err)
			}
		}

		// 记录台账。
		now := time.Now().UnixMilli()
		if _, err := s.exec(ctx,
			"INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)", m.version, now); err != nil {
			return fmt.Errorf("记录迁移 %d: %w", m.version, err)
		}
	}
	return nil
}

// migrationApplied 检查指定版本是否已应用。
func (s *SQLStore) migrationApplied(ctx context.Context, version int) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, s.q("SELECT COUNT(*) FROM schema_migrations WHERE version = ?"), version).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// splitSQL 按 ; 分隔 SQL 脚本为独立语句，跳过空段。
func splitSQL(script string) []string {
	var stmts []string
	for _, part := range strings.Split(script, ";") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			stmts = append(stmts, trimmed)
		}
	}
	return stmts
}

// truncate 截断字符串用于错误信息。
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// isCreateIndex 判断语句是否为 CREATE [UNIQUE] INDEX（允许前置 -- 注释行）。
func isCreateIndex(stmt string) bool {
	for _, line := range strings.Split(stmt, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "--") {
			continue
		}
		return strings.HasPrefix(line, "CREATE INDEX") || strings.HasPrefix(line, "CREATE UNIQUE INDEX")
	}
	return false
}

// isDuplicateIndexErr 判断是否为"索引已存在"类错误：
// MySQL 1061 Duplicate key name；PG 42P07（relation already exists）/ 42710（duplicate object）。
// 仅配合 isCreateIndex 使用 —— 绝不能放行行级唯一冲突（23505/1062）。
func isDuplicateIndexErr(err error) bool {
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) {
		return myErr.Number == 1061
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "42P07" || pgErr.Code == "42710"
	}
	return false
}
