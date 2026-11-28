// Package sqlstore 实现 store.Store 接口的 SQL 版本，兼容 PostgreSQL 与 MySQL >= 8.0。
//
// 方言差异（ADR-0003）收敛在本包内：
//   - 不用 RETURNING，insert 后回读或由调用方传 ID；
//   - 布尔以 0/1 INT 存储；时间以 Unix 毫秒 BIGINT 存储；JSON 以 TEXT 存储；
//   - SQL 模板统一使用 ? 占位符，postgres 执行前通过 rebind 转为 $1..$n；
//   - 唯一约束冲突映射为 store.ErrConflict（pgx 23505 / mysql 1062）。
package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// 驱动 / 方言标识。
const (
	dialectPostgres = "postgres"
	dialectMySQL    = "mysql"
)

// SQLStore 是基于 database/sql 的 store.Store 实现。
type SQLStore struct {
	db      *sql.DB
	dialect string // dialectPostgres | dialectMySQL
}

// 确保 SQLStore 实现 store.Store。
var _ store.Store = (*SQLStore)(nil)

// Open 打开数据库连接并 Ping，返回可用的 store.Store。
// driver ∈ {"postgres", "mysql"}。
func Open(driver, dsn string) (store.Store, error) {
	var dialect string
	switch driver {
	case "postgres", "pgx":
		dialect = dialectPostgres
	case "mysql":
		dialect = dialectMySQL
	default:
		return nil, fmt.Errorf("sqlstore: 不支持的驱动 %q（仅 postgres / mysql）", driver)
	}

	db, err := sql.Open(sqlDriverName(dialect), dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlstore: 打开数据库: %w", err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlstore: ping: %w", err)
	}
	return &SQLStore{db: db, dialect: dialect}, nil
}

// Ping 检查连接活性。
func (s *SQLStore) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// sqlDriverName 把方言映射为 database/sql 的驱动注册名：
// pgx/v5/stdlib 注册的名字是 "pgx"（不是 "postgres"）。
func sqlDriverName(dialect string) string {
	if dialect == dialectPostgres {
		return "pgx"
	}
	return dialectMySQL
}

// ---------------------------------------------------------------------------
// 辅助：占位符重绑与错误映射
// ---------------------------------------------------------------------------

// q 将 ? 占位符转为 postgres 的 $n 形式（mysql 原样返回）。
func (s *SQLStore) q(query string) string {
	if s.dialect == dialectPostgres {
		return rebind(query)
	}
	return query
}

// exec 执行写语句（自动 rebind）。
func (s *SQLStore) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, s.q(query), args...)
}

// queryRow 查询单行（自动 rebind）。
func (s *SQLStore) queryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.q(query), args...)
}

// query 查询多行（自动 rebind）。
func (s *SQLStore) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.q(query), args...)
}

// mapErr 将驱动层错误映射为 store 包错误。
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return fmt.Errorf("%w: %s", store.ErrConflict, pgErr.Detail)
	}
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) && myErr.Number == 1062 {
		return fmt.Errorf("%w: %s", store.ErrConflict, myErr.Message)
	}
	return err
}

// ---------------------------------------------------------------------------
// 时间 / 布尔 / JSON 辅助
// ---------------------------------------------------------------------------

// timeToMillis 将 time.Time 转为 Unix 毫秒。
func timeToMillis(t time.Time) int64 {
	return t.UnixMilli()
}

// millisToTime 将 Unix 毫秒转为 time.Time。
func millisToTime(ms int64) time.Time {
	return time.UnixMilli(ms)
}

// ptrTimeToMillis 将 *time.Time 转为 *int64（nil → nil）。
func ptrTimeToMillis(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	ms := t.UnixMilli()
	return &ms
}

// millisToPtrTime 将 *int64 转为 *time.Time（nil → nil）。
func millisToPtrTime(ms *int64) *time.Time {
	if ms == nil {
		return nil
	}
	t := time.UnixMilli(*ms)
	return &t
}

// boolToInt 将 bool 转为 0/1。
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// intToBool 将 0/1 转为 bool。
func intToBool(i int) bool {
	return i != 0
}

// marshalJSON 序列化为 JSON 字符串（nil → "null"）。
func marshalJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("序列化 JSON: %w", err)
	}
	return string(b), nil
}

// jsonNull 序列化可空 JSON 列（metadata / attachments）：
// nil 或空 map / 空 slice 存 SQL NULL（读回 nil），否则与 Targets 同款 marshalJSON。
func jsonNull(v any) (sql.NullString, error) {
	if v == nil {
		return sql.NullString{}, nil
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Map || rv.Kind() == reflect.Slice {
		if rv.Len() == 0 {
			return sql.NullString{}, nil
		}
	}
	s, err := marshalJSON(v)
	if err != nil {
		return sql.NullString{}, err
	}
	return sql.NullString{String: s, Valid: true}, nil
}

// nullStr 将空字符串转为 sql.NullString。
func nullStr(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

// ---------------------------------------------------------------------------
// Migrate
// ---------------------------------------------------------------------------

// Migrate 幂等建表（内部有迁移台账，重复调用无副作用）。
func (s *SQLStore) Migrate(ctx context.Context) error {
	return s.migrate(ctx)
}

// ---------------------------------------------------------------------------
// Enqueue
// ---------------------------------------------------------------------------

// Enqueue 在同一事务内写入消息 + 全部 outbox 行。
// 幂等键按 (app_id, idempotency_key) 联合唯一作用域命中已有消息时返回 (已有ID, false, nil)；
// 不写入任何 outbox 行。
// DeliveryStatsSince 统计窗口内投递结果（告警联动用）：total=已终态（succeeded+dead）。
func (s *SQLStore) DeliveryStatsSince(ctx context.Context, since time.Time) (int, int, int, error) {
	row := s.db.QueryRowContext(ctx, s.q(`SELECT
		SUM(CASE WHEN status = ? OR status = ? THEN 1 ELSE 0 END),
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END),
		SUM(CASE WHEN status = ? THEN 1 ELSE 0 END)
		FROM outbox WHERE updated_at >= ?`),
		core.OutboxStatusSucceeded, core.OutboxStatusDead,
		core.OutboxStatusDead, core.OutboxStatusSuppressed, timeToMillis(since))
	var total, dead, suppressed sql.NullInt64
	if err := row.Scan(&total, &dead, &suppressed); err != nil {
		return 0, 0, 0, mapErr(err)
	}
	return int(total.Int64), int(dead.Int64), int(suppressed.Int64), nil
}

// DeliveryTimeline 为指标时序重启回填统计 since 以来的投递结果
// （近似口径见 store.Store 契约注释）。三条 SQL（? 占位符 + rebind；
// 聚合用 CASE WHEN，不用 FILTER —— MySQL 8 无此语法）：
//
//	① 尝试行 JOIN outbox 按 60s 桶聚合（sent/dead/retried + latSumMs）；
//	② 渠道聚合 GROUP BY channel_id, provider_id（同口径）；
//	③ suppressed 投递行（status='suppressed'，按 updated_at，无尝试行）——
//	   在 Go 侧并入桶与渠道视图（suppressed 计数，耗时记 0）。
//
// 桶键用整数运算取分钟起点毫秒（finished_at - finished_at % 60000）：
// MySQL 的 / 对整数返回小数，不能直接用来取整；% 两方言都是整数取余。
// 毫秒键在 Go 侧 /1000 转 TimelineBucket.T（桶起点 Unix 秒）。
func (s *SQLStore) DeliveryTimeline(ctx context.Context, since time.Time) ([]store.TimelineBucket, []store.TimelineChannel, error) {
	sinceMs := timeToMillis(since)

	// ① 尝试桶聚合 JOIN：ok=1→sent；ok=0 且 outbox.status='dead' 且
	// a.attempt=o.attempts（末次失败）→dead；ok=0 其余→retried；
	// LatSumMs += finished_at-started_at（毫秒）。
	rows, err := s.query(ctx, `SELECT a.finished_at - a.finished_at % 60000 AS bucket_ms,
		SUM(CASE WHEN a.ok = 1 THEN 1 ELSE 0 END),
		SUM(CASE WHEN a.ok = 0 AND NOT (o.status = ? AND a.attempt = o.attempts) THEN 1 ELSE 0 END),
		SUM(CASE WHEN a.ok = 0 AND o.status = ? AND a.attempt = o.attempts THEN 1 ELSE 0 END),
		SUM(a.finished_at - a.started_at)
		FROM delivery_attempts a JOIN outbox o ON a.outbox_id = o.id
		WHERE a.finished_at >= ?
		GROUP BY bucket_ms
		ORDER BY bucket_ms`,
		core.OutboxStatusDead, core.OutboxStatusDead, sinceMs)
	if err != nil {
		return nil, nil, fmt.Errorf("聚合投递尝试时序: %w", mapErr(err))
	}
	defer rows.Close()

	bucketIdx := map[int64]int{}
	var buckets []store.TimelineBucket
	chanIdx := map[string]int{}
	var chans []store.TimelineChannel

	bucketAt := func(t int64) *store.TimelineBucket {
		if i, ok := bucketIdx[t]; ok {
			return &buckets[i]
		}
		bucketIdx[t] = len(buckets)
		buckets = append(buckets, store.TimelineBucket{T: t})
		return &buckets[len(buckets)-1]
	}
	chanAt := func(channelID, providerID string) *store.TimelineChannel {
		key := channelID + "\x00" + providerID
		if i, ok := chanIdx[key]; ok {
			return &chans[i]
		}
		chanIdx[key] = len(chans)
		chans = append(chans, store.TimelineChannel{ChannelID: channelID, ProviderID: providerID})
		return &chans[len(chans)-1]
	}

	for rows.Next() {
		var (
			bucketMs int64
			sent     sql.NullInt64
			retried  sql.NullInt64
			dead     sql.NullInt64
			latSumMs sql.NullFloat64
		)
		if err := rows.Scan(&bucketMs, &sent, &retried, &dead, &latSumMs); err != nil {
			return nil, nil, fmt.Errorf("扫描尝试时序桶: %w", err)
		}
		b := bucketAt(bucketMs / 1000)
		b.Sent = int(sent.Int64)
		b.Retried = int(retried.Int64)
		b.Dead = int(dead.Int64)
		b.LatSumMs = latSumMs.Float64
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	// ② 渠道聚合：同口径 GROUP BY channel_id, provider_id。
	rows2, err := s.query(ctx, `SELECT o.channel_id, o.provider_id,
		SUM(CASE WHEN a.ok = 1 THEN 1 ELSE 0 END),
		SUM(CASE WHEN a.ok = 0 AND NOT (o.status = ? AND a.attempt = o.attempts) THEN 1 ELSE 0 END),
		SUM(CASE WHEN a.ok = 0 AND o.status = ? AND a.attempt = o.attempts THEN 1 ELSE 0 END),
		SUM(a.finished_at - a.started_at)
		FROM delivery_attempts a JOIN outbox o ON a.outbox_id = o.id
		WHERE a.finished_at >= ?
		GROUP BY o.channel_id, o.provider_id
		ORDER BY o.channel_id, o.provider_id`,
		core.OutboxStatusDead, core.OutboxStatusDead, sinceMs)
	if err != nil {
		return nil, nil, fmt.Errorf("聚合渠道时序: %w", mapErr(err))
	}
	defer rows2.Close()

	for rows2.Next() {
		var (
			c        store.TimelineChannel
			sent     sql.NullInt64
			retried  sql.NullInt64
			dead     sql.NullInt64
			latSumMs sql.NullFloat64
		)
		if err := rows2.Scan(&c.ChannelID, &c.ProviderID, &sent, &retried, &dead, &latSumMs); err != nil {
			return nil, nil, fmt.Errorf("扫描渠道时序: %w", err)
		}
		c.Sent = int(sent.Int64)
		c.Retried = int(retried.Int64)
		c.Dead = int(dead.Int64)
		c.LatSumMs = latSumMs.Float64
		chanIdx[c.ChannelID+"\x00"+c.ProviderID] = len(chans)
		chans = append(chans, c)
	}
	if err := rows2.Err(); err != nil {
		return nil, nil, err
	}

	// ③ suppressed 行（无尝试行）：按 updated_at 并入桶与渠道视图，耗时记 0。
	rows3, err := s.query(ctx, `SELECT updated_at, channel_id, provider_id FROM outbox
		WHERE status = ? AND updated_at >= ?
		ORDER BY updated_at`,
		core.OutboxStatusSuppressed, sinceMs)
	if err != nil {
		return nil, nil, fmt.Errorf("查询 suppressed 投递行: %w", mapErr(err))
	}
	defer rows3.Close()

	for rows3.Next() {
		var (
			updatedAt int64
			channelID string
			provID    string
		)
		if err := rows3.Scan(&updatedAt, &channelID, &provID); err != nil {
			return nil, nil, fmt.Errorf("扫描 suppressed 投递行: %w", err)
		}
		bucketAt(updatedAt/1000/60*60).Suppressed++
		chanAt(channelID, provID).Suppressed++
	}
	if err := rows3.Err(); err != nil {
		return nil, nil, err
	}

	sort.Slice(buckets, func(i, j int) bool { return buckets[i].T < buckets[j].T })
	sort.Slice(chans, func(i, j int) bool {
		if chans[i].ChannelID != chans[j].ChannelID {
			return chans[i].ChannelID < chans[j].ChannelID
		}
		return chans[i].ProviderID < chans[j].ProviderID
	})
	return buckets, chans, nil
}

// ListMessageRetentionCandidates：olderThan 非零按时间过滤；keepNewest>0 保留最新 N。
func (s *SQLStore) ListMessageRetentionCandidates(ctx context.Context, olderThan time.Time, keepNewest, limit int) ([]string, error) {
	return s.retentionIDs(ctx, "messages", olderThan, keepNewest, limit)
}

// ListRunRetentionCandidates 同上，针对 runs 表。
func (s *SQLStore) ListRunRetentionCandidates(ctx context.Context, olderThan time.Time, keepNewest, limit int) ([]string, error) {
	return s.retentionIDs(ctx, "runs", olderThan, keepNewest, limit)
}

// retentionIDs 通用保留候选查询（表名来自内部白名单；created_at 新→旧，跳过 keepNewest 条）。
func (s *SQLStore) retentionIDs(ctx context.Context, table string, olderThan time.Time, keepNewest, limit int) ([]string, error) {
	if table != "messages" && table != "runs" {
		return nil, fmt.Errorf("retentionIDs: 非法表 %q", table)
	}
	if keepNewest < 0 {
		keepNewest = 0
	}
	if limit <= 0 {
		limit = 500
	}
	args := []any{}
	where := ""
	if !olderThan.IsZero() {
		where = " WHERE created_at < ?"
		args = append(args, timeToMillis(olderThan))
	}
	q := fmt.Sprintf("SELECT id FROM %s%s ORDER BY created_at DESC LIMIT ? OFFSET ?", table, where)
	args = append(args, limit, keepNewest)
	rows, err := s.db.QueryContext(ctx, s.q(q), args...)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, mapErr(err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// DeleteMessageCascade 级联删除消息 + outbox + delivery_attempts。
func (s *SQLStore) DeleteMessageCascade(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return mapErr(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM delivery_attempts WHERE outbox_id IN (SELECT id FROM outbox WHERE message_id = ?)`), id); err != nil {
		return mapErr(err)
	}
	if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM outbox WHERE message_id = ?`), id); err != nil {
		return mapErr(err)
	}
	res, err := tx.ExecContext(ctx, s.q(`DELETE FROM messages WHERE id = ?`), id)
	if err != nil {
		return mapErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return tx.Commit()
}

// DeleteRunCascade 级联删除 runs + node_runs。
func (s *SQLStore) DeleteRunCascade(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return mapErr(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM node_runs WHERE run_id = ?`), id); err != nil {
		return mapErr(err)
	}
	res, err := tx.ExecContext(ctx, s.q(`DELETE FROM runs WHERE id = ?`), id)
	if err != nil {
		return mapErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return tx.Commit()
}

func (s *SQLStore) Enqueue(ctx context.Context, msg store.MessageRecord, outs []store.OutboxRecord) (store.EnqueueResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return store.EnqueueResult{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // commit 后 rollback 是 no-op

	// 序列化 JSON 字段。
	targetsJSON, err := marshalJSON(msg.Targets)
	if err != nil {
		return store.EnqueueResult{}, err
	}
	payloadJSON, err := marshalJSON(msg.Payload)
	if err != nil {
		return store.EnqueueResult{}, err
	}
	variablesJSON, err := marshalJSON(msg.Variables)
	if err != nil {
		return store.EnqueueResult{}, err
	}
	// metadata / attachments：空 nil 存 NULL（读回 nil），否则 JSON 文本。
	metadataNS, err := jsonNull(msg.Metadata)
	if err != nil {
		return store.EnqueueResult{}, err
	}
	attachmentsNS, err := jsonNull(msg.Attachments)
	if err != nil {
		return store.EnqueueResult{}, err
	}

	// 插入消息（app_id 原样存，engine 已做 appIDOr 归一）。
	_, err = tx.ExecContext(ctx, s.q(`INSERT INTO messages
		(id, app_id, route_id, idempotency_key, format, targets, payload, variables,
		 metadata, attachments, callback_url, callback_events, priority, ttl_s, schedule_at, policy, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		msg.ID, msg.AppID, msg.RouteID, nullStr(msg.IdempotencyKey), nullStr(msg.Format),
		targetsJSON, payloadJSON, variablesJSON, metadataNS, attachmentsNS,
		nullStr(msg.CallbackURL), callbacksNS(msg.CallbackEvents),
		string(msg.Priority), int64(msg.TTL/time.Second), ptrTimeToMillis(msg.ScheduleAt),
		nullStr(string(msg.Policy)), msg.Status, timeToMillis(msg.CreatedAt), timeToMillis(msg.UpdatedAt),
	)
	if err != nil {
		// 幂等键冲突：回滚并查出现有行。
		if isUniqueViolation(err) && msg.IdempotencyKey != "" {
			_ = tx.Rollback()
			existingID, qerr := s.findMessageByIdempotencyKey(ctx, msg.AppID, msg.IdempotencyKey)
			if qerr != nil {
				return store.EnqueueResult{}, fmt.Errorf("幂等键冲突后查询已有消息: %w", qerr)
			}
			return store.EnqueueResult{MessageID: existingID, Created: false}, nil
		}
		return store.EnqueueResult{}, fmt.Errorf("插入消息: %w", mapErr(err))
	}

	// 插入全部 outbox 行。
	for _, ob := range outs {
		cfgJSON := string(ob.ConfigSnapshot)
		_, err = tx.ExecContext(ctx, s.q(`INSERT INTO outbox
			(id, message_id, channel_id, provider_id, plugin_version, config_snapshot, target, seq,
			 status, attempts, max_attempts, next_attempt_at, lease_owner, lease_until,
			 last_error, external_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			ob.ID, ob.MessageID, ob.ChannelID, ob.ProviderID, ob.PluginVersion, cfgJSON, ob.Target, ob.Seq,
			ob.Status, ob.Attempts, ob.MaxAttempts, timeToMillis(ob.NextAttemptAt),
			nullStr(ob.LeaseOwner), ptrTimeToMillis(ob.LeaseUntil),
			nullStr(ob.LastError), nullStr(ob.ExternalID),
			timeToMillis(ob.CreatedAt), timeToMillis(ob.UpdatedAt),
		)
		if err != nil {
			return store.EnqueueResult{}, fmt.Errorf("插入 outbox %s: %w", ob.ID, mapErr(err))
		}
	}

	if err := tx.Commit(); err != nil {
		return store.EnqueueResult{}, fmt.Errorf("提交事务: %w", err)
	}
	return store.EnqueueResult{MessageID: msg.ID, Created: true}, nil
}

// findMessageByIdempotencyKey 在 (app_id, idempotency_key) 作用域内查找消息 ID。
func (s *SQLStore) findMessageByIdempotencyKey(ctx context.Context, appID, key string) (string, error) {
	var id string
	err := s.queryRow(ctx, "SELECT id FROM messages WHERE app_id = ? AND idempotency_key = ?", appID, key).Scan(&id)
	if err != nil {
		return "", mapErr(err)
	}
	return id, nil
}

// isUniqueViolation 判断是否为唯一约束冲突。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return true
	}
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) && myErr.Number == 1062 {
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// GetMessage
// ---------------------------------------------------------------------------

// GetMessage 返回消息聚合视图（消息 + 投递 + 尝试）。
func (s *SQLStore) GetMessage(ctx context.Context, id string) (*store.MessageDetail, error) {
	// 查消息。
	msg, err := s.getMessageRow(ctx, id)
	if err != nil {
		return nil, err
	}

	// 查 outbox 行。
	outs, err := s.getOutboxByMessage(ctx, id)
	if err != nil {
		return nil, err
	}

	// 查投递尝试（按 outbox_id 分组）。
	attempts := make(map[string][]store.AttemptRecord)
	for _, ob := range outs {
		rows, err := s.getAttemptsByOutbox(ctx, ob.ID)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			attempts[ob.ID] = rows
		}
	}

	return &store.MessageDetail{Message: *msg, Deliveries: outs, Attempts: attempts}, nil
}

// messageColumns 是 messages 表的查询列清单（scanMessageRow 对齐）。
const messageColumns = `id, app_id, route_id, idempotency_key, format, targets, payload, variables,
		metadata, attachments, callback_url, callback_events, priority, ttl_s, schedule_at, policy, status, created_at, updated_at`

// callbacksNS 序列化回调事件过滤（空/nil 存 NULL）。
func callbacksNS(events []string) any {
	if len(events) == 0 {
		return nil
	}
	b, err := json.Marshal(events)
	if err != nil {
		return nil
	}
	return string(b)
}

// scanMessageRow 扫描单行 messages（*sql.Row 或 *sql.Rows 都可用）。
func scanMessageRow(scanner interface{ Scan(...any) error }) (*store.MessageRecord, error) {
	var (
		m             store.MessageRecord
		appID         string
		idemKey       sql.NullString
		formatNS      sql.NullString
		targetsJSON   string
		payloadJSON   string
		varsJSON      sql.NullString
		metadataNS    sql.NullString
		attachmentsNS sql.NullString
		callbackURL   sql.NullString
		callbackEvNS  sql.NullString
		priority      string
		ttlS          int64
		scheduleAt    *int64
		policyNS      sql.NullString
		createdAt     int64
		updatedAt     int64
	)
	if err := scanner.Scan(&m.ID, &appID, &m.RouteID, &idemKey, &formatNS, &targetsJSON, &payloadJSON, &varsJSON,
		&metadataNS, &attachmentsNS, &callbackURL, &callbackEvNS, &priority, &ttlS, &scheduleAt, &policyNS, &m.Status, &createdAt, &updatedAt); err != nil {
		return nil, mapErr(err)
	}
	m.AppID = appID
	m.IdempotencyKey = idemKey.String
	m.Format = formatNS.String
	if err := json.Unmarshal([]byte(targetsJSON), &m.Targets); err != nil {
		return nil, fmt.Errorf("反序列化 targets: %w", err)
	}
	if err := json.Unmarshal([]byte(payloadJSON), &m.Payload); err != nil {
		return nil, fmt.Errorf("反序列化 payload: %w", err)
	}
	if varsJSON.Valid && varsJSON.String != "" && varsJSON.String != "null" {
		if err := json.Unmarshal([]byte(varsJSON.String), &m.Variables); err != nil {
			return nil, fmt.Errorf("反序列化 variables: %w", err)
		}
	}
	// metadata / attachments：NULL 或 "null" 读回 nil（空 nil 存 NULL 读回 nil）。
	if metadataNS.Valid && metadataNS.String != "" && metadataNS.String != "null" {
		if err := json.Unmarshal([]byte(metadataNS.String), &m.Metadata); err != nil {
			return nil, fmt.Errorf("反序列化 metadata: %w", err)
		}
	}
	if attachmentsNS.Valid && attachmentsNS.String != "" && attachmentsNS.String != "null" {
		if err := json.Unmarshal([]byte(attachmentsNS.String), &m.Attachments); err != nil {
			return nil, fmt.Errorf("反序列化 attachments: %w", err)
		}
	}
	m.CallbackURL = callbackURL.String
	if callbackEvNS.Valid && callbackEvNS.String != "" && callbackEvNS.String != "null" {
		if err := json.Unmarshal([]byte(callbackEvNS.String), &m.CallbackEvents); err != nil {
			return nil, fmt.Errorf("反序列化 callback_events: %w", err)
		}
	}
	m.Priority = core.Priority(priority)
	m.TTL = time.Duration(ttlS) * time.Second
	m.ScheduleAt = millisToPtrTime(scheduleAt)
	if policyNS.Valid {
		m.Policy = json.RawMessage(policyNS.String)
	}
	m.CreatedAt = millisToTime(createdAt)
	m.UpdatedAt = millisToTime(updatedAt)
	return &m, nil
}

func (s *SQLStore) getMessageRow(ctx context.Context, id string) (*store.MessageRecord, error) {
	return scanMessageRow(s.queryRow(ctx, "SELECT "+messageColumns+" FROM messages WHERE id = ?", id))
}

func (s *SQLStore) getOutboxByMessage(ctx context.Context, messageID string) ([]store.OutboxRecord, error) {
	rows, err := s.query(ctx, "SELECT "+outboxColumns+" FROM outbox WHERE message_id = ? ORDER BY created_at", messageID)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	return scanOutboxRows(rows)
}

func (s *SQLStore) getAttemptsByOutbox(ctx context.Context, outboxID string) ([]store.AttemptRecord, error) {
	rows, err := s.query(ctx, `SELECT id, outbox_id, attempt, started_at, finished_at,
		ok, retryable, error, external_id
		FROM delivery_attempts WHERE outbox_id = ? ORDER BY attempt`, outboxID)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var result []store.AttemptRecord
	for rows.Next() {
		var (
			a          store.AttemptRecord
			startedAt  int64
			finishedAt int64
			okInt      int
			retryInt   int
			errStr     sql.NullString
			extID      sql.NullString
		)
		if err := rows.Scan(&a.ID, &a.OutboxID, &a.Attempt, &startedAt, &finishedAt,
			&okInt, &retryInt, &errStr, &extID); err != nil {
			return nil, fmt.Errorf("扫描 delivery_attempt: %w", err)
		}
		a.StartedAt = millisToTime(startedAt)
		a.FinishedAt = millisToTime(finishedAt)
		a.OK = intToBool(okInt)
		a.Retryable = intToBool(retryInt)
		a.Error = errStr.String
		a.ExternalID = extID.String
		result = append(result, a)
	}
	return result, rows.Err()
}

// scanOutboxRows 从 sql.Rows 扫描 outbox 记录。
func scanOutboxRows(rows *sql.Rows) ([]store.OutboxRecord, error) {
	var result []store.OutboxRecord
	for rows.Next() {
		ob, err := scanOutboxRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *ob)
	}
	return result, rows.Err()
}

// scanOutboxRow 扫描单行 outbox（*sql.Row 或 *sql.Rows 都可用）。
func scanOutboxRow(scanner interface{ Scan(...any) error }) (*store.OutboxRecord, error) {
	var (
		ob         store.OutboxRecord
		cfgJSON    string
		nextAt     int64
		leaseOwner sql.NullString
		leaseUntil *int64
		lastErr    sql.NullString
		extID      sql.NullString
		createdAt  int64
		updatedAt  int64
	)
	if err := scanner.Scan(&ob.ID, &ob.MessageID, &ob.ChannelID, &ob.ProviderID, &ob.PluginVersion,
		&cfgJSON, &ob.Target, &ob.Seq, &ob.Status, &ob.Attempts, &ob.MaxAttempts, &nextAt,
		&leaseOwner, &leaseUntil, &lastErr, &extID, &createdAt, &updatedAt); err != nil {
		return nil, mapErr(err)
	}
	ob.ConfigSnapshot = json.RawMessage(cfgJSON)
	ob.NextAttemptAt = millisToTime(nextAt)
	ob.LeaseOwner = leaseOwner.String
	ob.LeaseUntil = millisToPtrTime(leaseUntil)
	ob.LastError = lastErr.String
	ob.ExternalID = extID.String
	ob.CreatedAt = millisToTime(createdAt)
	ob.UpdatedAt = millisToTime(updatedAt)
	return &ob, nil
}

// ---------------------------------------------------------------------------
// Claim
// ---------------------------------------------------------------------------

// Claim 认领一批待投递任务：pending 且 next_attempt_at<=now，或租约已过期的 leased。
// excludeChannels 中的渠道跳过（限流/熔断在认领前拦截，不烧尝试次数）。
// 单事务 SELECT ... FOR UPDATE SKIP LOCKED 后逐行 UPDATE，返回认领后的完整行。
func (s *SQLStore) Claim(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int, excludeChannels []string) ([]store.OutboxRecord, error) {
	if limit <= 0 {
		return nil, nil
	}
	nowMs := timeToMillis(now)
	leaseUntilMs := timeToMillis(now.Add(lease))

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	// SELECT ... FOR UPDATE SKIP LOCKED 锁定候选行。
	// 排除渠道走占位符拼接（空列表不加条件），杜绝 SQL 注入。
	query := `SELECT id, message_id, channel_id, provider_id, plugin_version,
		config_snapshot, target, seq, status, attempts, max_attempts, next_attempt_at,
		lease_owner, lease_until, last_error, external_id, created_at, updated_at
		FROM outbox
		WHERE ((status = 'pending' AND next_attempt_at <= ?)
		   OR (status = 'leased' AND lease_until IS NOT NULL AND lease_until < ?))`
	args := []any{nowMs, nowMs}
	if len(excludeChannels) > 0 {
		query += " AND channel_id NOT IN (" + placeholders(len(excludeChannels)) + ")"
		for _, ch := range excludeChannels {
			args = append(args, ch)
		}
	}
	query += " ORDER BY next_attempt_at LIMIT ? FOR UPDATE SKIP LOCKED"
	args = append(args, limit)

	rows, err := tx.QueryContext(ctx, s.q(query), args...)
	if err != nil {
		return nil, fmt.Errorf("查询待认领行: %w", mapErr(err))
	}

	var candidates []store.OutboxRecord
	for rows.Next() {
		ob, err := scanOutboxRow(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, *ob)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取候选行: %w", err)
	}

	// 逐行 UPDATE 置 leased。
	for i := range candidates {
		ob := &candidates[i]
		_, err = tx.ExecContext(ctx, s.q(`UPDATE outbox
			SET status = 'leased', attempts = attempts + 1,
			    lease_owner = ?, lease_until = ?, updated_at = ?
			WHERE id = ?`),
			owner, leaseUntilMs, nowMs, ob.ID)
		if err != nil {
			return nil, fmt.Errorf("认领 outbox %s: %w", ob.ID, mapErr(err))
		}
		// 更新本地副本。
		ob.Status = core.OutboxStatusLeased
		ob.Attempts++
		ob.LeaseOwner = owner
		until := now.Add(lease)
		ob.LeaseUntil = &until
		ob.UpdatedAt = now
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交认领: %w", err)
	}
	return candidates, nil
}

// ---------------------------------------------------------------------------
// Complete / Fail —— 更新 outbox 行 + 重算消息聚合状态
// ---------------------------------------------------------------------------

// Complete 标记投递成功。
func (s *SQLStore) Complete(ctx context.Context, id, externalID string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	nowMs := timeToMillis(now)

	// 更新 outbox 行。
	res, err := tx.ExecContext(ctx, s.q(`UPDATE outbox
		SET status = 'succeeded', external_id = ?, updated_at = ?
		WHERE id = ?`), nullStr(externalID), nowMs, id)
	if err != nil {
		return fmt.Errorf("更新 outbox %s: %w", id, mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}

	// 查 message_id 并重算状态。
	var messageID string
	if err := tx.QueryRowContext(ctx, s.q("SELECT message_id FROM outbox WHERE id = ?"), id).Scan(&messageID); err != nil {
		return fmt.Errorf("查 outbox %s 的 message_id: %w", id, mapErr(err))
	}
	if err := s.recalcMessageStatusTx(ctx, tx, messageID, nowMs); err != nil {
		return err
	}

	return tx.Commit()
}

// Fail 落账一次失败。
func (s *SQLStore) Fail(ctx context.Context, id string, rec store.FailRecord, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	nowMs := timeToMillis(now)

	// 根据 Suppress / Retry 决定状态（与 memstore 一致：Suppress 优先于 Retry）。
	var (
		newStatus  string
		nextAtMs   *int64
		leaseOwner sql.NullString
		leaseUntil *int64
	)
	switch {
	case rec.Suppress:
		// 策略性抑制（如 quorum 已达标）：不算失败，不再调度。
		newStatus = core.OutboxStatusSuppressed
		zeroMs := int64(0)
		nextAtMs = &zeroMs
		leaseOwner = sql.NullString{}
		leaseUntil = nil
	case rec.Retry:
		newStatus = core.OutboxStatusPending
		nextMs := timeToMillis(rec.NextAttemptAt)
		nextAtMs = &nextMs
		// Retry=true 时清空 lease。
		leaseOwner = sql.NullString{}
		leaseUntil = nil
	default:
		newStatus = core.OutboxStatusDead
		// dead 不再调度。
		zeroMs := int64(0)
		nextAtMs = &zeroMs
		leaseOwner = sql.NullString{}
		leaseUntil = nil
	}

	// RefundAttempt：限流/熔断拦截不烧尝试次数，回退认领时的 attempts+1。
	attemptsExpr := "attempts"
	if rec.RefundAttempt {
		attemptsExpr = "CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END"
	}

	res, err := tx.ExecContext(ctx, s.q(`UPDATE outbox
		SET status = ?, last_error = ?, next_attempt_at = ?,
		    lease_owner = ?, lease_until = ?, attempts = `+attemptsExpr+`, updated_at = ?
		WHERE id = ?`),
		newStatus, nullStr(rec.LastError), *nextAtMs,
		leaseOwner, leaseUntil, nowMs, id)
	if err != nil {
		return fmt.Errorf("更新 outbox %s: %w", id, mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}

	// 查 message_id 并重算状态。
	var messageID string
	if err := tx.QueryRowContext(ctx, s.q("SELECT message_id FROM outbox WHERE id = ?"), id).Scan(&messageID); err != nil {
		return fmt.Errorf("查 outbox %s 的 message_id: %w", id, mapErr(err))
	}
	if err := s.recalcMessageStatusTx(ctx, tx, messageID, nowMs); err != nil {
		return err
	}

	return tx.Commit()
}

// recalcMessageStatusTx 在事务内重算消息聚合状态并写回 messages.status。
// 规则（与 memstore / store.Store 注释同款）：
//   - suppressed 行不参与判定（策略性抑制）；
//   - 还有 pending / leased / waiting → sending；
//   - 全部 succeeded，或"成功且存在 suppressed"（failover/quorum 策略性成功）→ sent；
//   - 有成有死 → partially_sent；全死 → failed。
func (s *SQLStore) recalcMessageStatusTx(ctx context.Context, tx *sql.Tx, messageID string, nowMs int64) error {
	rows, err := tx.QueryContext(ctx, s.q("SELECT status FROM outbox WHERE message_id = ?"), messageID)
	if err != nil {
		return fmt.Errorf("查 outbox 状态: %w", mapErr(err))
	}
	defer rows.Close()

	var (
		hasInFlight   bool // pending / leased / waiting
		hasSucceeded  bool
		hasDead       bool
		hasSuppressed bool
	)
	for rows.Next() {
		var st string
		if err := rows.Scan(&st); err != nil {
			return fmt.Errorf("扫描 outbox 状态: %w", err)
		}
		switch st {
		case core.OutboxStatusSucceeded:
			hasSucceeded = true
		case core.OutboxStatusDead:
			hasDead = true
		case core.OutboxStatusSuppressed:
			hasSuppressed = true
		default: // pending / leased / waiting
			hasInFlight = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("读 outbox 状态: %w", err)
	}

	var newStatus string
	switch {
	case hasInFlight:
		newStatus = core.MessageStatusSending
	case hasSucceeded && (hasSuppressed || !hasDead):
		newStatus = core.MessageStatusSent
	case hasSucceeded:
		newStatus = core.MessageStatusPartiallySent
	default:
		newStatus = core.MessageStatusFailed
	}

	_, err = tx.ExecContext(ctx, s.q("UPDATE messages SET status = ?, updated_at = ? WHERE id = ?"),
		newStatus, nowMs, messageID)
	if err != nil {
		return fmt.Errorf("更新消息状态: %w", mapErr(err))
	}
	return nil
}

// ---------------------------------------------------------------------------
// ActivateNext / SuppressWaiting / CountSucceeded —— failover 链与 quorum
// ---------------------------------------------------------------------------

// ActivateNext 把 (messageID, seq>afterSeq) 中 seq 最小的 waiting 行转 pending
// （next_attempt_at=now、清 lease）。返回是否激活成功（false = 链上已无后备）。
// 单事务：SELECT ... FOR UPDATE 选中行后 UPDATE，随后重算消息状态。
func (s *SQLStore) ActivateNext(ctx context.Context, messageID string, afterSeq int, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	nowMs := timeToMillis(now)

	// 选中链上下一个 waiting 行并加锁（不支持 UPDATE 子查询同表引用，故两步走）。
	var id string
	err = tx.QueryRowContext(ctx, s.q(`SELECT id FROM outbox
		WHERE message_id = ? AND seq > ? AND status = 'waiting'
		ORDER BY seq LIMIT 1 FOR UPDATE`),
		messageID, afterSeq).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		// 链上已无后备。
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("查下一个 waiting 行: %w", mapErr(err))
	}

	_, err = tx.ExecContext(ctx, s.q(`UPDATE outbox
		SET status = 'pending', next_attempt_at = ?,
		    lease_owner = NULL, lease_until = NULL, updated_at = ?
		WHERE id = ?`), nowMs, nowMs, id)
	if err != nil {
		return false, fmt.Errorf("激活 outbox %s: %w", id, mapErr(err))
	}

	if err := s.recalcMessageStatusTx(ctx, tx, messageID, nowMs); err != nil {
		return false, err
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("提交激活: %w", err)
	}
	return true, nil
}

// SuppressWaiting 把该消息所有 waiting 行与未尝试（attempts=0）的 pending 行
// 转 suppressed（next_attempt_at=0、清 lease）。返回抑制条数。
// failover 成功 / quorum 达标时调用。单事务并重算消息状态。
func (s *SQLStore) SuppressWaiting(ctx context.Context, messageID string, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	nowMs := timeToMillis(now)

	res, err := tx.ExecContext(ctx, s.q(`UPDATE outbox
		SET status = 'suppressed', next_attempt_at = 0,
		    lease_owner = NULL, lease_until = NULL, updated_at = ?
		WHERE message_id = ?
		  AND (status = 'waiting' OR (status = 'pending' AND attempts = 0))`),
		nowMs, messageID)
	if err != nil {
		return 0, fmt.Errorf("抑制 waiting 行: %w", mapErr(err))
	}
	n, _ := res.RowsAffected()

	if n > 0 {
		if err := s.recalcMessageStatusTx(ctx, tx, messageID, nowMs); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交抑制: %w", err)
	}
	return int(n), nil
}

// SuppressForDigest 把消息全部未终态投递行（waiting/pending/leased）转 suppressed
// 并写 last_error=note，消息状态置 "suppressed"（digest 归并专用：不走聚合重算，
// 归并不算失败；见 store.SuppressForDigest 契约）。单事务；幂等可重试。
func (s *SQLStore) SuppressForDigest(ctx context.Context, messageID, note string, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	nowMs := timeToMillis(now)

	// 消息必须存在（不存在报 ErrNotFound）。
	var cnt int
	if err := tx.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM messages WHERE id = ?`), messageID).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("查消息: %w", mapErr(err))
	}
	if cnt == 0 {
		return 0, store.ErrNotFound
	}

	res, err := tx.ExecContext(ctx, s.q(`UPDATE outbox
		SET status = 'suppressed', last_error = ?, next_attempt_at = 0,
		    lease_owner = NULL, lease_until = NULL, updated_at = ?
		WHERE message_id = ?
		  AND status IN ('waiting', 'pending', 'leased')`),
		nullStr(note), nowMs, messageID)
	if err != nil {
		return 0, fmt.Errorf("抑制投递行: %w", mapErr(err))
	}
	n, _ := res.RowsAffected()

	// 消息置 suppressed（"suppressed" 为 digest 归并态，policy-spec「聚合摘要」节）。
	if _, err := tx.ExecContext(ctx, s.q(`UPDATE messages SET status = 'suppressed', updated_at = ? WHERE id = ?`),
		nowMs, messageID); err != nil {
		return 0, fmt.Errorf("更新消息状态: %w", mapErr(err))
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交归并: %w", mapErr(err))
	}
	return int(n), nil
}

// CountSucceeded 统计该消息已成功的投递数（quorum 判定用）。
func (s *SQLStore) CountSucceeded(ctx context.Context, messageID string) (int, error) {
	var n int
	if err := s.queryRow(ctx,
		"SELECT COUNT(*) FROM outbox WHERE message_id = ? AND status = 'succeeded'",
		messageID).Scan(&n); err != nil {
		return 0, fmt.Errorf("统计成功投递: %w", mapErr(err))
	}
	return n, nil
}

// ---------------------------------------------------------------------------
// InsertAttempt
// ---------------------------------------------------------------------------

// InsertAttempt 插入审计行。
func (s *SQLStore) InsertAttempt(ctx context.Context, a store.AttemptRecord) error {
	_, err := s.exec(ctx, `INSERT INTO delivery_attempts
		(id, outbox_id, attempt, started_at, finished_at, ok, retryable, error, external_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.OutboxID, a.Attempt,
		timeToMillis(a.StartedAt), timeToMillis(a.FinishedAt),
		boolToInt(a.OK), boolToInt(a.Retryable),
		nullStr(a.Error), nullStr(a.ExternalID),
	)
	if err != nil {
		return fmt.Errorf("插入 delivery_attempt: %w", mapErr(err))
	}
	return nil
}

// ---------------------------------------------------------------------------
// ReplayDead
// ---------------------------------------------------------------------------

// ReplayDead 把一条消息的全部死信投递重置为 pending（attempts 清零）。
func (s *SQLStore) ReplayDead(ctx context.Context, messageID string, now time.Time) (int, error) {
	// 先查消息是否存在。
	var count int
	if err := s.queryRow(ctx, "SELECT COUNT(*) FROM messages WHERE id = ?", messageID).Scan(&count); err != nil {
		return 0, fmt.Errorf("查消息: %w", mapErr(err))
	}
	if count == 0 {
		return 0, store.ErrNotFound
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	nowMs := timeToMillis(now)

	// 重置 dead → pending。
	res, err := tx.ExecContext(ctx, s.q(`UPDATE outbox
		SET status = 'pending', attempts = 0, next_attempt_at = ?,
		    last_error = NULL, lease_owner = NULL, lease_until = NULL, updated_at = ?
		WHERE message_id = ? AND status = 'dead'`),
		nowMs, nowMs, messageID)
	if err != nil {
		return 0, fmt.Errorf("重置死信: %w", mapErr(err))
	}
	n, _ := res.RowsAffected()

	// 重算消息状态。
	if err := s.recalcMessageStatusTx(ctx, tx, messageID, nowMs); err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交: %w", err)
	}
	return int(n), nil
}

// ---------------------------------------------------------------------------
// AppendDeliveries（工作流 send 节点动态展开）
// ---------------------------------------------------------------------------

// AppendDeliveries 给已有消息动态追加 outbox 行（工作流 send 节点运行时展开）。
// 不新建消息行；outbox 行的 message_id 强制为参数值；追加后重算消息聚合状态。
// 消息不存在返回 ErrNotFound。单事务。
func (s *SQLStore) AppendDeliveries(ctx context.Context, messageID string, outs []store.OutboxRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	// 消息必须存在；取当前 updated_at（与 memstore 一致：重算不推进 updated_at）。
	var msgUpdatedAt int64
	err = tx.QueryRowContext(ctx, s.q("SELECT updated_at FROM messages WHERE id = ?"), messageID).Scan(&msgUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("查消息 %s: %w", messageID, mapErr(err))
	}

	// 逐行插入 outbox（message_id 强制为参数值，不信任调用方副本）。
	for _, ob := range outs {
		cfgJSON := string(ob.ConfigSnapshot)
		_, err = tx.ExecContext(ctx, s.q(`INSERT INTO outbox
			(id, message_id, channel_id, provider_id, plugin_version, config_snapshot, target, seq,
			 status, attempts, max_attempts, next_attempt_at, lease_owner, lease_until,
			 last_error, external_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			ob.ID, messageID, ob.ChannelID, ob.ProviderID, ob.PluginVersion, cfgJSON, ob.Target, ob.Seq,
			ob.Status, ob.Attempts, ob.MaxAttempts, timeToMillis(ob.NextAttemptAt),
			nullStr(ob.LeaseOwner), ptrTimeToMillis(ob.LeaseUntil),
			nullStr(ob.LastError), nullStr(ob.ExternalID),
			timeToMillis(ob.CreatedAt), timeToMillis(ob.UpdatedAt),
		)
		if err != nil {
			return fmt.Errorf("追加 outbox %s: %w", ob.ID, mapErr(err))
		}
	}

	// 重算消息聚合状态。
	if err := s.recalcMessageStatusTx(ctx, tx, messageID, msgUpdatedAt); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交事务: %w", err)
	}
	return nil
}

// UpdateMessageContext 把 apply 后的消息上下文写回消息行（契约见
// store.Store.UpdateMessageContext，语义与 memstore 一致）：
// payload/variables 整体替换、首次原值快照幂等保留、并发 last-write-wins、
// 消息不存在 → ErrNotFound。单事务：SELECT ... FOR UPDATE 行锁读 metadata →
// 合并快照（键缺失才写）→ 整体替换并刷新 updated_at。
func (s *SQLStore) UpdateMessageContext(ctx context.Context, id string, payload map[string]any, variables map[string]string, original *store.OriginalContext) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // commit 后 rollback 是 no-op

	// 行锁读当前 metadata（并发 apply 的快照合并原子化）。
	var metadataNS sql.NullString
	err = tx.QueryRowContext(ctx, s.q("SELECT metadata FROM messages WHERE id = ? FOR UPDATE"), id).Scan(&metadataNS)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("查消息 %s: %w", id, mapErr(err))
	}
	meta := map[string]string{}
	if metadataNS.Valid && metadataNS.String != "" && metadataNS.String != "null" {
		if err := json.Unmarshal([]byte(metadataNS.String), &meta); err != nil {
			return fmt.Errorf("反序列化 metadata: %w", err)
		}
	}

	// 首次 apply 原值快照：键缺失才写（幂等保留，可审计恢复）。
	if original != nil {
		if _, ok := meta[store.MetadataOriginalPayload]; !ok {
			b, err := json.Marshal(original.Payload)
			if err != nil {
				return fmt.Errorf("序列化原值 payload: %w", err)
			}
			meta[store.MetadataOriginalPayload] = string(b)
		}
		if _, ok := meta[store.MetadataOriginalVariables]; !ok {
			b, err := json.Marshal(original.Variables)
			if err != nil {
				return fmt.Errorf("序列化原值 variables: %w", err)
			}
			meta[store.MetadataOriginalVariables] = string(b)
		}
	}

	// payload / variables 整体替换（nil 按空 map，与 memstore 同型读回）。
	if payload == nil {
		payload = map[string]any{}
	}
	if variables == nil {
		variables = map[string]string{}
	}
	payloadJSON, err := marshalJSON(payload)
	if err != nil {
		return err
	}
	variablesJSON, err := marshalJSON(variables)
	if err != nil {
		return err
	}
	metadataOut, err := jsonNull(meta)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, s.q("UPDATE messages SET payload = ?, variables = ?, metadata = ?, updated_at = ? WHERE id = ?"),
		payloadJSON, variablesJSON, metadataOut, timeToMillis(time.Now()), id)
	if err != nil {
		return fmt.Errorf("更新消息 %s 上下文: %w", id, mapErr(err))
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交事务: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 消息历史与审计
// ---------------------------------------------------------------------------

// ListMessages 按条件列消息（created_at 新→旧，不含投递明细；消息历史页用）。
// route_id / status 各自可空（空 = 不过滤）；limit<=0 取 50；offset 越界返回空。
// 动态条件走占位符拼接，杜绝 SQL 注入。
// escapeLikePattern 转义 LIKE 模式里的特殊字符（反斜杠 / % / _），使其按字面量匹配。
// PG 与 MySQL 的 LIKE 默认转义符都是反斜杠，参数化传入同样生效。
func escapeLikePattern(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '%', '_':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// qCondition 返回 payload 全文子串过滤条件与参数（空 q 不过滤）。
// 大小写不敏感：两侧取小写（PG 的 LIKE 大小写敏感，LOWER 统一两方言语义）；
// % 与 _ 经 escapeLikePattern 转义为字面量。
// 这是慢检索（CAST(payload AS TEXT) 全表扫描）：生产大数据量建议外部检索，
// 勿依赖它做长列表（契约见 store.MessageFilter.Q）。
func qCondition(q string) (string, string) {
	return "LOWER(CAST(payload AS TEXT)) LIKE ?", "%" + escapeLikePattern(strings.ToLower(q)) + "%"
}

func (s *SQLStore) ListMessages(ctx context.Context, f store.MessageFilter) ([]store.MessageRecord, error) {
	query := "SELECT " + messageColumns + " FROM messages"
	var args []any
	var conds []string
	if f.RouteID != "" {
		conds = append(conds, "route_id = ?")
		args = append(args, f.RouteID)
	}
	if f.Status != "" {
		toks := store.StatusFilter(f.Status)
		ph := strings.Repeat("?,", len(toks))
		conds = append(conds, "status IN ("+strings.TrimSuffix(ph, ",")+")")
		for _, tk := range toks {
			args = append(args, tk)
		}
	}
	if f.Q != "" {
		cond, pat := qCondition(f.Q)
		conds = append(conds, cond)
		args = append(args, pat)
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at DESC LIMIT ? OFFSET ?"

	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0 // 与 memstore 一致：负 offset 视为 0
	}
	args = append(args, limit, offset)

	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var result []store.MessageRecord
	for rows.Next() {
		m, err := scanMessageRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 与 memstore 一致：offset 越界返回空切片（而非 nil）。
	if len(result) == 0 && f.Offset > 0 {
		return []store.MessageRecord{}, nil
	}
	return result, nil
}

// messageSummaryColumns 是消息列表摘要的专用列清单（scanMessageSummaryRow 对齐）：
// 只取 messageSummaryDTO 用到的轻量列，不载 payload/targets/metadata/attachments/
// policy/callback_events 等大 TEXT（长列表性能；内容明细走 GetMessage 全列）。
const messageSummaryColumns = `id, route_id, idempotency_key, status, priority, created_at, updated_at`

// scanMessageSummaryRow 扫描单行消息摘要（*sql.Row 或 *sql.Rows 都可用）。
func scanMessageSummaryRow(scanner interface{ Scan(...any) error }) (*store.MessageSummary, error) {
	var (
		sm        store.MessageSummary
		idemKey   sql.NullString
		priority  string
		createdAt int64
		updatedAt int64
	)
	if err := scanner.Scan(&sm.ID, &sm.RouteID, &idemKey, &sm.Status, &priority, &createdAt, &updatedAt); err != nil {
		return nil, mapErr(err)
	}
	sm.IdempotencyKey = idemKey.String
	sm.Priority = core.Priority(priority)
	sm.CreatedAt = millisToTime(createdAt)
	sm.UpdatedAt = millisToTime(updatedAt)
	return &sm, nil
}

// ListMessageSummaries 按条件列消息摘要（created_at 新→旧）：轻量列专用查询，
// 过滤/排序/分页语义与 ListMessages 一致。
func (s *SQLStore) ListMessageSummaries(ctx context.Context, f store.MessageFilter) ([]store.MessageSummary, error) {
	query := "SELECT " + messageSummaryColumns + " FROM messages"
	var args []any
	var conds []string
	if f.RouteID != "" {
		conds = append(conds, "route_id = ?")
		args = append(args, f.RouteID)
	}
	if f.Status != "" {
		toks := store.StatusFilter(f.Status)
		ph := strings.Repeat("?,", len(toks))
		conds = append(conds, "status IN ("+strings.TrimSuffix(ph, ",")+")")
		for _, tk := range toks {
			args = append(args, tk)
		}
	}
	if f.Q != "" {
		cond, pat := qCondition(f.Q)
		conds = append(conds, cond)
		args = append(args, pat)
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at DESC LIMIT ? OFFSET ?"

	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0 // 与 memstore 一致：负 offset 视为 0
	}
	args = append(args, limit, offset)

	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var result []store.MessageSummary
	for rows.Next() {
		sm, err := scanMessageSummaryRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *sm)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 与 memstore 一致：offset 越界返回空切片（而非 nil）。
	if len(result) == 0 && f.Offset > 0 {
		return []store.MessageSummary{}, nil
	}
	return result, nil
}

// auditColumns 是 audit_events 表的查询列清单（scanAuditRow 对齐）。
const auditColumns = `id, at, actor, action, target_type, target_id, detail`

// scanAuditRow 扫描单行 audit_events（*sql.Row 或 *sql.Rows 都可用）。
func scanAuditRow(scanner interface{ Scan(...any) error }) (*store.AuditRecord, error) {
	var (
		a        store.AuditRecord
		atMs     int64
		detailNS sql.NullString
	)
	if err := scanner.Scan(&a.ID, &atMs, &a.Actor, &a.Action, &a.TargetType, &a.TargetID, &detailNS); err != nil {
		return nil, mapErr(err)
	}
	a.At = millisToTime(atMs)
	a.Detail = detailNS.String
	return &a, nil
}

// AppendAudit 追加审计记录（at 以 Unix 毫秒落库）。
func (s *SQLStore) AppendAudit(ctx context.Context, a store.AuditRecord) error {
	_, err := s.exec(ctx, `INSERT INTO audit_events
		(id, at, actor, action, target_type, target_id, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ID, timeToMillis(a.At), a.Actor, a.Action, a.TargetType, a.TargetID,
		nullStr(a.Detail),
	)
	if err != nil {
		return fmt.Errorf("追加审计记录: %w", mapErr(err))
	}
	return nil
}

// ListAudit 分页列审计记录（at 新→旧）。limit<=0 取 50，offset<0 视为 0，
// offset 越界返回空切片；total 为审计总条数（语义与 memstore 一致）。
func (s *SQLStore) ListAudit(ctx context.Context, limit, offset int) ([]store.AuditRecord, int, error) {
	var total int
	if err := s.queryRow(ctx, "SELECT COUNT(*) FROM audit_events").Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计审计记录: %w", mapErr(err))
	}

	limit, offset = pageParams(limit, offset)
	rows, err := s.query(ctx, "SELECT "+auditColumns+" FROM audit_events ORDER BY at DESC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, 0, mapErr(err)
	}
	defer rows.Close()
	result := make([]store.AuditRecord, 0) // 与 memstore 一致：空页返回空切片
	for rows.Next() {
		a, err := scanAuditRow(rows)
		if err != nil {
			return nil, 0, err
		}
		result = append(result, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return result, total, nil
}

// pageParams 统一分页语义（与 memstore.paginate 对齐）：
// limit<=0 取 50，offset<0 视为 0。
func pageParams(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// outboxColumns 是 outbox 表的查询列清单（scanOutboxRow 对齐）。
const outboxColumns = `id, message_id, channel_id, provider_id, plugin_version,
		config_snapshot, target, seq, status, attempts, max_attempts, next_attempt_at,
		lease_owner, lease_until, last_error, external_id, created_at, updated_at`

// outboxSummaryColumns 是 outbox 列表摘要的专用列清单（scanOutboxSummaryRow 对齐）：
// 死信列表页用，不载 config_snapshot（渠道配置快照 TEXT，全量行走 GetMessage / Claim）。
const outboxSummaryColumns = `id, message_id, channel_id, provider_id,
		status, attempts, max_attempts, last_error, created_at, updated_at`

// scanOutboxSummaryRow 扫描单行 outbox 摘要（*sql.Row 或 *sql.Rows 都可用）。
func scanOutboxSummaryRow(scanner interface{ Scan(...any) error }) (*store.OutboxSummary, error) {
	var (
		os        store.OutboxSummary
		lastErr   sql.NullString
		createdAt int64
		updatedAt int64
	)
	if err := scanner.Scan(&os.ID, &os.MessageID, &os.ChannelID, &os.ProviderID,
		&os.Status, &os.Attempts, &os.MaxAttempts, &lastErr, &createdAt, &updatedAt); err != nil {
		return nil, mapErr(err)
	}
	os.LastError = lastErr.String
	os.CreatedAt = millisToTime(createdAt)
	os.UpdatedAt = millisToTime(updatedAt)
	return &os, nil
}

// ListDeadDeliveries 分页列死信投递（status=dead，updated_at 新→旧）。
// limit<=0 取 50，offset<0 视为 0；total 为死信总条数（语义与 memstore 一致）。
// 摘要列查询（不含 config_snapshot 大 TEXT）；count 走 idx_outbox_status_next。
func (s *SQLStore) ListDeadDeliveries(ctx context.Context, limit, offset int) ([]store.OutboxSummary, int, error) {
	var total int
	if err := s.queryRow(ctx, "SELECT COUNT(*) FROM outbox WHERE status = ?", core.OutboxStatusDead).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计死信投递: %w", mapErr(err))
	}

	limit, offset = pageParams(limit, offset)
	rows, err := s.query(ctx, "SELECT "+outboxSummaryColumns+" FROM outbox WHERE status = ? ORDER BY updated_at DESC LIMIT ? OFFSET ?",
		core.OutboxStatusDead, limit, offset)
	if err != nil {
		return nil, 0, mapErr(err)
	}
	defer rows.Close()
	result := make([]store.OutboxSummary, 0) // 与 memstore 一致：空页返回空切片
	for rows.Next() {
		ob, err := scanOutboxSummaryRow(rows)
		if err != nil {
			return nil, 0, err
		}
		result = append(result, *ob)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return result, total, nil
}

// ---------------------------------------------------------------------------
// Pipeline 运行持久化（断点续跑）
// ---------------------------------------------------------------------------

// CreateRun 原子写入运行行。ID 冲突返回 ErrConflict。
func (s *SQLStore) CreateRun(ctx context.Context, r store.RunRecord) error {
	_, err := s.exec(ctx, `INSERT INTO runs
		(id, route_id, message_id, spec, input, status, error, wake_at,
		 lease_owner, lease_until, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.RouteID, r.MessageID,
		nullStr(string(r.Spec)), nullStr(string(r.Input)),
		r.Status, nullStr(r.Error), ptrTimeToMillis(r.WakeAt),
		nullStr(r.LeaseOwner), ptrTimeToMillis(r.LeaseUntil),
		timeToMillis(r.CreatedAt), timeToMillis(r.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("创建运行: %w", mapErr(err))
	}
	return nil
}

// scanRunRow 扫描单行 runs（*sql.Row 或 *sql.Rows 都可用）。
func scanRunRow(scanner interface{ Scan(...any) error }) (*store.RunRecord, error) {
	var (
		r          store.RunRecord
		specNS     sql.NullString
		inputNS    sql.NullString
		errNS      sql.NullString
		wakeAt     *int64
		leaseOwner sql.NullString
		leaseUntil *int64
		createdAt  int64
		updatedAt  int64
	)
	if err := scanner.Scan(&r.ID, &r.RouteID, &r.MessageID, &specNS, &inputNS, &r.Status, &errNS,
		&wakeAt, &leaseOwner, &leaseUntil, &createdAt, &updatedAt); err != nil {
		return nil, mapErr(err)
	}
	if specNS.Valid {
		r.Spec = json.RawMessage(specNS.String)
	}
	if inputNS.Valid {
		r.Input = json.RawMessage(inputNS.String)
	}
	r.Error = errNS.String
	r.WakeAt = millisToPtrTime(wakeAt)
	r.LeaseOwner = leaseOwner.String
	r.LeaseUntil = millisToPtrTime(leaseUntil)
	r.CreatedAt = millisToTime(createdAt)
	r.UpdatedAt = millisToTime(updatedAt)
	return &r, nil
}

// runColumns 是 runs 表的查询列清单（scanRunRow 对齐）。
const runColumns = `id, route_id, message_id, spec, input, status, error,
		wake_at, lease_owner, lease_until, created_at, updated_at`

// GetRun 按 ID 获取运行。
func (s *SQLStore) GetRun(ctx context.Context, id string) (*store.RunRecord, error) {
	row := s.queryRow(ctx, "SELECT "+runColumns+" FROM runs WHERE id = ?", id)
	r, err := scanRunRow(row)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// scanNodeRunRow 扫描单行 node_runs（*sql.Row 或 *sql.Rows 都可用）。
func scanNodeRunRow(scanner interface{ Scan(...any) error }) (*store.NodeRunRecord, error) {
	var (
		n          store.NodeRunRecord
		outputNS   sql.NullString
		errNS      sql.NullString
		startedAt  *int64
		finishedAt *int64
		updatedAt  int64
	)
	if err := scanner.Scan(&n.ID, &n.RunID, &n.NodeID, &n.Status, &outputNS, &errNS, &n.Iteration,
		&startedAt, &finishedAt, &updatedAt); err != nil {
		return nil, mapErr(err)
	}
	if outputNS.Valid {
		n.Output = json.RawMessage(outputNS.String)
	}
	n.Error = errNS.String
	n.StartedAt = millisToPtrTime(startedAt)
	n.FinishedAt = millisToPtrTime(finishedAt)
	n.UpdatedAt = millisToTime(updatedAt)
	return &n, nil
}

// nodeRunColumns 是 node_runs 表的查询列清单（scanNodeRunRow 对齐）。
const nodeRunColumns = `id, run_id, node_id, status, output, error,
		iteration, started_at, finished_at, updated_at`

// GetRunDetail 返回运行 + 全部节点运行记录（按 iteration, node_id 排序）。
func (s *SQLStore) GetRunDetail(ctx context.Context, id string) (*store.RunRecord, []store.NodeRunRecord, error) {
	r, err := s.GetRun(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	nodes, err := s.listNodeRuns(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return r, nodes, nil
}

// listNodeRuns 查询运行的节点记录（按 iteration, node_id 排序），不校验运行存在。
func (s *SQLStore) listNodeRuns(ctx context.Context, runID string) ([]store.NodeRunRecord, error) {
	rows, err := s.query(ctx, "SELECT "+nodeRunColumns+" FROM node_runs WHERE run_id = ? ORDER BY iteration, node_id", runID)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var result []store.NodeRunRecord
	for rows.Next() {
		n, err := scanNodeRunRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *n)
	}
	return result, rows.Err()
}

// UpdateRun 整行覆盖（状态/唤醒/错误/租约续期都走它）。运行不存在返回 ErrNotFound。
func (s *SQLStore) UpdateRun(ctx context.Context, r store.RunRecord) error {
	res, err := s.exec(ctx, `UPDATE runs
		SET route_id = ?, message_id = ?, spec = ?, input = ?, status = ?, error = ?,
		    wake_at = ?, lease_owner = ?, lease_until = ?, created_at = ?, updated_at = ?
		WHERE id = ?`,
		r.RouteID, r.MessageID,
		nullStr(string(r.Spec)), nullStr(string(r.Input)),
		r.Status, nullStr(r.Error), ptrTimeToMillis(r.WakeAt),
		nullStr(r.LeaseOwner), ptrTimeToMillis(r.LeaseUntil),
		timeToMillis(r.CreatedAt), timeToMillis(r.UpdatedAt), r.ID,
	)
	if err != nil {
		return fmt.Errorf("更新运行: %w", mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// MySQL 默认按"变更行数"计数：整行覆盖值完全未变时也返回 0。
		// 回查确认行是否存在，不存在才算 ErrNotFound。
		var one int
		err := s.queryRow(ctx, "SELECT 1 FROM runs WHERE id = ?", r.ID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("查运行 %s: %w", r.ID, mapErr(err))
		}
	}
	return nil
}

// ClaimRuns 认领到期的可执行运行：queued/running 且租约空闲或过期，或
// waiting 且 wake_at 到期并同样满足租约条件（崩溃回收）。语义同 Claim：
// 单事务 SELECT ... FOR UPDATE SKIP LOCKED 后逐行 UPDATE 置 running + 租约，
// ORDER BY updated_at（最旧优先），返回认领后的完整行。
func (s *SQLStore) ClaimRuns(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int) ([]store.RunRecord, error) {
	if limit <= 0 {
		return nil, nil
	}
	nowMs := timeToMillis(now)
	leaseUntilMs := timeToMillis(now.Add(lease))

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	// SELECT ... FOR UPDATE SKIP LOCKED 锁定候选行。
	rows, err := tx.QueryContext(ctx, s.q(`SELECT `+runColumns+`
		FROM runs
		WHERE ((status IN ('queued','running') AND (lease_until IS NULL OR lease_until < ?))
		   OR (status = 'waiting' AND wake_at IS NOT NULL AND wake_at <= ?
		       AND (lease_until IS NULL OR lease_until < ?)))
		ORDER BY updated_at
		LIMIT ? FOR UPDATE SKIP LOCKED`),
		nowMs, nowMs, nowMs, limit)
	if err != nil {
		return nil, fmt.Errorf("查询待认领运行: %w", mapErr(err))
	}

	var candidates []store.RunRecord
	for rows.Next() {
		r, err := scanRunRow(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, *r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取候选运行: %w", err)
	}

	// 逐行 UPDATE 置 running + 租约。
	for i := range candidates {
		r := &candidates[i]
		_, err = tx.ExecContext(ctx, s.q(`UPDATE runs
			SET status = 'running', lease_owner = ?, lease_until = ?, updated_at = ?
			WHERE id = ?`),
			owner, leaseUntilMs, nowMs, r.ID)
		if err != nil {
			return nil, fmt.Errorf("认领运行 %s: %w", r.ID, mapErr(err))
		}
		// 更新本地副本。
		r.Status = core.RunStatusRunning
		r.LeaseOwner = owner
		until := now.Add(lease)
		r.LeaseUntil = &until
		r.UpdatedAt = now
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交认领: %w", err)
	}
	return candidates, nil
}

// UpsertNodeRun 按 (run_id, node_id, iteration) 幂等写入/更新节点记录。
// 两步写法（先查后写，单事务）：命中唯一键则 UPDATE，保留原 id，
// started_at 为 nil 时沿用原值（更新不重置开始时间）；未命中则 INSERT。
// 并发插入撞唯一键时回滚重试一次走 UPDATE 分支。
func (s *SQLStore) UpsertNodeRun(ctx context.Context, n store.NodeRunRecord) error {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		retry, err := s.upsertNodeRunOnce(ctx, n)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retry {
			return err
		}
	}
	return lastErr
}

// upsertNodeRunOnce 单次 upsert。retry=true 表示 INSERT 撞唯一键（并发插入），
// 需要重试走 UPDATE 分支。
func (s *SQLStore) upsertNodeRunOnce(ctx context.Context, n store.NodeRunRecord) (retry bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	outputNS := nullStr(string(n.Output))

	// 按唯一键查现有行。
	var existingID string
	var existingStarted *int64
	qerr := tx.QueryRowContext(ctx, s.q(
		"SELECT id, started_at FROM node_runs WHERE run_id = ? AND node_id = ? AND iteration = ?"),
		n.RunID, n.NodeID, n.Iteration).Scan(&existingID, &existingStarted)

	switch {
	case qerr == nil:
		// 命中唯一键 → UPDATE：保留原 id；started_at 用 COALESCE(新值, 原值)。
		_, err = tx.ExecContext(ctx, s.q(`UPDATE node_runs
			SET status = ?, output = ?, error = ?, iteration = ?,
			    started_at = COALESCE(?, started_at), finished_at = ?, updated_at = ?
			WHERE run_id = ? AND node_id = ? AND iteration = ?`),
			n.Status, outputNS, nullStr(n.Error), n.Iteration,
			ptrTimeToMillis(n.StartedAt), ptrTimeToMillis(n.FinishedAt), timeToMillis(n.UpdatedAt),
			n.RunID, n.NodeID, n.Iteration)
		if err != nil {
			return false, fmt.Errorf("更新 node_run: %w", mapErr(err))
		}
	case errors.Is(qerr, sql.ErrNoRows):
		// 未命中 → INSERT。
		_, err = tx.ExecContext(ctx, s.q(`INSERT INTO node_runs
			(id, run_id, node_id, status, output, error, iteration, started_at, finished_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			n.ID, n.RunID, n.NodeID, n.Status, outputNS, nullStr(n.Error), n.Iteration,
			ptrTimeToMillis(n.StartedAt), ptrTimeToMillis(n.FinishedAt), timeToMillis(n.UpdatedAt))
		if err != nil {
			if isUniqueViolation(err) {
				// 并发插入撞唯一键：回滚后重试走 UPDATE 分支。
				return true, nil
			}
			return false, fmt.Errorf("插入 node_run: %w", mapErr(err))
		}
	default:
		return false, fmt.Errorf("查 node_run: %w", mapErr(qerr))
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("提交: %w", err)
	}
	return false, nil
}

// ListNodeRuns 返回运行的全部节点记录（按 iteration, node_id 排序）。
// 运行不存在返回 ErrNotFound（与 memstore 一致）。
func (s *SQLStore) ListNodeRuns(ctx context.Context, runID string) ([]store.NodeRunRecord, error) {
	var one int
	if err := s.queryRow(ctx, "SELECT 1 FROM runs WHERE id = ?", runID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, fmt.Errorf("查运行 %s: %w", runID, mapErr(err))
	}
	return s.listNodeRuns(ctx, runID)
}

// ListRuns 按路由列出运行（新→旧）。routeID 为空 = 全部；limit<=0 = 不限量。
// 分页 + total 请用 ListRunsPage。
func (s *SQLStore) ListRuns(ctx context.Context, routeID string, limit int) ([]store.RunRecord, error) {
	query := "SELECT " + runColumns + " FROM runs"
	var args []any
	if routeID != "" {
		query += " WHERE route_id = ?"
		args = append(args, routeID)
	}
	query += " ORDER BY created_at DESC"
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := s.query(ctx, query, args...)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var result []store.RunRecord
	for rows.Next() {
		r, err := scanRunRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *r)
	}
	return result, rows.Err()
}

// ListRunsPage 按路由分页列运行（created_at 新→旧）。
// limit<=0 取 50，offset<0 视为 0；total 为该路由下的运行总数（routeID 为空 = 全部）。
// count / 列表分别走 idx_runs_route_created（route_id 前缀）与 created_at 排序。
func (s *SQLStore) ListRunsPage(ctx context.Context, routeID string, limit, offset int) ([]store.RunRecord, int, error) {
	where := ""
	var countArgs []any
	if routeID != "" {
		where = " WHERE route_id = ?"
		countArgs = append(countArgs, routeID)
	}
	var total int
	if err := s.queryRow(ctx, "SELECT COUNT(*) FROM runs"+where, countArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计运行: %w", mapErr(err))
	}

	limit, offset = pageParams(limit, offset)
	args := append([]any(nil), countArgs...)
	args = append(args, limit, offset)
	rows, err := s.query(ctx, "SELECT "+runColumns+" FROM runs"+where+" ORDER BY created_at DESC LIMIT ? OFFSET ?", args...)
	if err != nil {
		return nil, 0, mapErr(err)
	}
	defer rows.Close()
	result := make([]store.RunRecord, 0) // 空页返回空切片（语义同 ListAudit）
	for rows.Next() {
		r, err := scanRunRow(rows)
		if err != nil {
			return nil, 0, err
		}
		result = append(result, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return result, total, nil
}

// QueueDepth 返回投递队列深度快照（一条 SQL：COUNT + MIN(next_attempt_at)）。
// depth = status ∈ (pending, waiting) 的行数；oldestAgeSeconds = now - MIN(next_attempt_at)
// （秒，已到期才计；未来调度/空队列按 0）。
func (s *SQLStore) QueueDepth(ctx context.Context) (int, int64, error) {
	row := s.queryRow(ctx, `SELECT COUNT(*), MIN(next_attempt_at) FROM outbox
		WHERE status = ? OR status = ?`,
		core.OutboxStatusPending, core.OutboxStatusWaiting)
	var depth int
	var minNext sql.NullInt64
	if err := row.Scan(&depth, &minNext); err != nil {
		return 0, 0, fmt.Errorf("查询队列深度: %w", mapErr(err))
	}
	return depth, oldestAgeSeconds(minNext.Int64, minNext.Valid), nil
}

// oldestAgeSeconds 换算最老待发行的排队时长（秒）：now - minNext，负值（未来调度）按 0。
func oldestAgeSeconds(minNextMs int64, valid bool) int64 {
	if !valid {
		return 0
	}
	age := (time.Now().UnixMilli() - minNextMs) / 1000
	if age < 0 {
		return 0
	}
	return age
}

// ---------------------------------------------------------------------------
// 管理面：用户 / 会话 / API Key / 设置 / 插件市场源
// ---------------------------------------------------------------------------

// userColumns 是 users 表的查询列清单（scanUserRow 对齐）。
const userColumns = `username, password_hash, must_change_password, created_at, updated_at`

// scanUserRow 扫描单行 users（*sql.Row 或 *sql.Rows 都可用）。
func scanUserRow(scanner interface{ Scan(...any) error }) (*store.User, error) {
	var (
		u         store.User
		must      int
		createdAt int64
		updatedAt int64
	)
	if err := scanner.Scan(&u.Username, &u.PasswordHash, &must, &createdAt, &updatedAt); err != nil {
		return nil, mapErr(err)
	}
	u.MustChangePassword = intToBool(must)
	u.CreatedAt = millisToTime(createdAt)
	u.UpdatedAt = millisToTime(updatedAt)
	return &u, nil
}

// UpsertUser 创建或覆盖用户：存在即整行覆盖（含密码哈希与 must_change 标志，与 memstore 一致）。
// 两步查写（不用 ON CONFLICT / ON DUPLICATE KEY 方言 upsert）：
// 先查命中 → UPDATE，未命中 → INSERT；并发插入撞主键时转 UPDATE 分支。
func (s *SQLStore) UpsertUser(ctx context.Context, u store.User) error {
	must := boolToInt(u.MustChangePassword)
	createdAt := timeToMillis(u.CreatedAt)
	updatedAt := timeToMillis(u.UpdatedAt)

	var one int
	err := s.queryRow(ctx, "SELECT 1 FROM users WHERE username = ?", u.Username).Scan(&one)
	switch {
	case err == nil:
		_, err = s.exec(ctx, `UPDATE users
			SET password_hash = ?, must_change_password = ?, created_at = ?, updated_at = ?
			WHERE username = ?`,
			u.PasswordHash, must, createdAt, updatedAt, u.Username)
		if err != nil {
			return fmt.Errorf("覆盖用户: %w", mapErr(err))
		}
	case errors.Is(err, sql.ErrNoRows):
		_, err = s.exec(ctx, `INSERT INTO users
			(username, password_hash, must_change_password, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?)`,
			u.Username, u.PasswordHash, must, createdAt, updatedAt)
		if err != nil && isUniqueViolation(err) {
			// 并发插入撞主键：转 UPDATE 整行覆盖。
			_, err = s.exec(ctx, `UPDATE users
				SET password_hash = ?, must_change_password = ?, created_at = ?, updated_at = ?
				WHERE username = ?`,
				u.PasswordHash, must, createdAt, updatedAt, u.Username)
		}
		if err != nil {
			return fmt.Errorf("写入用户: %w", mapErr(err))
		}
	default:
		return fmt.Errorf("查用户: %w", mapErr(err))
	}
	return nil
}

// GetUser 按用户名取用户；不存在返回 ErrNotFound。
func (s *SQLStore) GetUser(ctx context.Context, username string) (*store.User, error) {
	return scanUserRow(s.queryRow(ctx, "SELECT "+userColumns+" FROM users WHERE username = ?", username))
}

// sessionColumns 是 sessions 表的查询列清单（scanSessionRow 对齐）。
const sessionColumns = `token_hash, username, expires_at, created_at`

// scanSessionRow 扫描单行 sessions（*sql.Row 或 *sql.Rows 都可用）。
func scanSessionRow(scanner interface{ Scan(...any) error }) (*store.Session, error) {
	var (
		sess      store.Session
		expiresAt int64
		createdAt int64
	)
	if err := scanner.Scan(&sess.TokenHash, &sess.Username, &expiresAt, &createdAt); err != nil {
		return nil, mapErr(err)
	}
	sess.ExpiresAt = millisToTime(expiresAt)
	sess.CreatedAt = millisToTime(createdAt)
	return &sess, nil
}

// CreateSession 写入会话。与 memstore 一致：token_hash 已存在时覆盖整行。
// 两步查写（不用方言 upsert），并发插入撞主键时转 UPDATE 分支。
func (s *SQLStore) CreateSession(ctx context.Context, sess store.Session) error {
	expiresAt := timeToMillis(sess.ExpiresAt)
	createdAt := timeToMillis(sess.CreatedAt)

	var one int
	err := s.queryRow(ctx, "SELECT 1 FROM sessions WHERE token_hash = ?", sess.TokenHash).Scan(&one)
	switch {
	case err == nil:
		_, err = s.exec(ctx, `UPDATE sessions
			SET username = ?, expires_at = ?, created_at = ?
			WHERE token_hash = ?`,
			sess.Username, expiresAt, createdAt, sess.TokenHash)
		if err != nil {
			return fmt.Errorf("覆盖会话: %w", mapErr(err))
		}
	case errors.Is(err, sql.ErrNoRows):
		_, err = s.exec(ctx, `INSERT INTO sessions (token_hash, username, expires_at, created_at)
			VALUES (?, ?, ?, ?)`,
			sess.TokenHash, sess.Username, expiresAt, createdAt)
		if err != nil && isUniqueViolation(err) {
			// 并发插入撞主键：转 UPDATE 整行覆盖。
			_, err = s.exec(ctx, `UPDATE sessions
				SET username = ?, expires_at = ?, created_at = ?
				WHERE token_hash = ?`,
				sess.Username, expiresAt, createdAt, sess.TokenHash)
		}
		if err != nil {
			return fmt.Errorf("写入会话: %w", mapErr(err))
		}
	default:
		return fmt.Errorf("查会话: %w", mapErr(err))
	}
	return nil
}

// GetSession 按 token 哈希查会话；不存在或已过期返回 ErrNotFound（与 memstore 一致）。
func (s *SQLStore) GetSession(ctx context.Context, tokenHash string) (*store.Session, error) {
	sess, err := scanSessionRow(s.queryRow(ctx, "SELECT "+sessionColumns+" FROM sessions WHERE token_hash = ?", tokenHash))
	if err != nil {
		return nil, err
	}
	// 与 memstore 一致：过期视同不存在。
	if time.Now().After(sess.ExpiresAt) {
		return nil, store.ErrNotFound
	}
	return sess, nil
}

// DeleteSession 删除会话；不存在也返回 nil（幂等，与 memstore 一致）。
func (s *SQLStore) DeleteSession(ctx context.Context, tokenHash string) error {
	if _, err := s.exec(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash); err != nil {
		return fmt.Errorf("删除会话: %w", mapErr(err))
	}
	return nil
}

// apiKeyColumns 是 api_keys 表的查询列清单（scanAPIKeyRow 对齐）。
const apiKeyColumns = `id, name, key_hash, key_prefix, revoked, created_at, last_used_at`

// scanAPIKeyRow 扫描单行 api_keys（*sql.Row 或 *sql.Rows 都可用）。
func scanAPIKeyRow(scanner interface{ Scan(...any) error }) (*store.APIKey, error) {
	var (
		k          store.APIKey
		revoked    int
		createdAt  int64
		lastUsedAt *int64
	)
	if err := scanner.Scan(&k.ID, &k.Name, &k.KeyHash, &k.KeyPrefix, &revoked, &createdAt, &lastUsedAt); err != nil {
		return nil, mapErr(err)
	}
	k.Revoked = intToBool(revoked)
	k.CreatedAt = millisToTime(createdAt)
	k.LastUsedAt = millisToPtrTime(lastUsedAt)
	return &k, nil
}

// CreateAPIKey 写入 API Key 记录。ID 或 key_hash 唯一冲突返回 ErrConflict。
func (s *SQLStore) CreateAPIKey(ctx context.Context, k store.APIKey) error {
	_, err := s.exec(ctx, `INSERT INTO api_keys
		(id, name, key_hash, key_prefix, revoked, created_at, last_used_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		k.ID, k.Name, k.KeyHash, k.KeyPrefix, boolToInt(k.Revoked),
		timeToMillis(k.CreatedAt), ptrTimeToMillis(k.LastUsedAt),
	)
	if err != nil {
		return fmt.Errorf("创建 API Key: %w", mapErr(err))
	}
	return nil
}

// ListAPIKeys 列出全部 API Key（created_at 新→旧，与 memstore 一致）。
func (s *SQLStore) ListAPIKeys(ctx context.Context) ([]store.APIKey, error) {
	rows, err := s.query(ctx, "SELECT "+apiKeyColumns+" FROM api_keys ORDER BY created_at DESC")
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	result := make([]store.APIKey, 0) // 与 memstore 一致：空表返回空切片
	for rows.Next() {
		k, err := scanAPIKeyRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *k)
	}
	return result, rows.Err()
}

// GetAPIKeyByHash 按密钥哈希查（含已吊销的也返回，由调用方判 Revoked）。
func (s *SQLStore) GetAPIKeyByHash(ctx context.Context, keyHash string) (*store.APIKey, error) {
	return scanAPIKeyRow(s.queryRow(ctx, "SELECT "+apiKeyColumns+" FROM api_keys WHERE key_hash = ?", keyHash))
}

// RevokeAPIKey 吊销（置 revoked=1）。不存在返回 ErrNotFound；已吊销再吊销返回 nil（幂等，与 memstore 一致）。
// MySQL 默认按"变更行数"计数：值未变时 UPDATE 也返回 0，故回查确认（同 UpdateRun）。
func (s *SQLStore) RevokeAPIKey(ctx context.Context, id string) error {
	res, err := s.exec(ctx, "UPDATE api_keys SET revoked = 1 WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("吊销 API Key: %w", mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return s.checkAPIKeyExists(ctx, id)
	}
	return nil
}

// checkAPIKeyExists 回查 API Key 是否存在（MySQL 变更行数为 0 时区分"不存在"与"值未变"）。
func (s *SQLStore) checkAPIKeyExists(ctx context.Context, id string) error {
	var one int
	err := s.queryRow(ctx, "SELECT 1 FROM api_keys WHERE id = ?", id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("查 API Key %s: %w", id, mapErr(err))
	}
	return nil
}

// TouchAPIKey 记录最近使用时间；不存在时静默忽略（与 memstore 一致）。
func (s *SQLStore) TouchAPIKey(ctx context.Context, id string, at time.Time) error {
	if _, err := s.exec(ctx, "UPDATE api_keys SET last_used_at = ? WHERE id = ?", timeToMillis(at), id); err != nil {
		return fmt.Errorf("触达 API Key: %w", mapErr(err))
	}
	return nil
}

// settingColumns 是 settings 表的查询列清单（scanSettingRow 对齐）。
// key / value 是 MySQL 保留字，用反引号引用（rebind 转 postgres 双引号形式）。
const settingColumns = "`key`, `value`, updated_at"

// scanSettingRow 扫描单行 settings（*sql.Row 或 *sql.Rows 都可用）。
func scanSettingRow(scanner interface{ Scan(...any) error }) (*store.Setting, error) {
	var (
		st        store.Setting
		updatedAt int64
	)
	if err := scanner.Scan(&st.Key, &st.Value, &updatedAt); err != nil {
		return nil, mapErr(err)
	}
	st.UpdatedAt = millisToTime(updatedAt)
	return &st, nil
}

// GetSetting 取设置；缺失返回 (nil, nil)（与 memstore 一致，不是 ErrNotFound）。
func (s *SQLStore) GetSetting(ctx context.Context, key string) (*store.Setting, error) {
	var (
		st        store.Setting
		updatedAt int64
	)
	err := s.queryRow(ctx, "SELECT "+settingColumns+" FROM settings WHERE `key` = ?", key).
		Scan(&st.Key, &st.Value, &updatedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("查设置: %w", mapErr(err))
	}
	st.UpdatedAt = millisToTime(updatedAt)
	return &st, nil
}

// ListSettings 列出全部设置（按 key 升序，与 memstore 一致）。
func (s *SQLStore) ListSettings(ctx context.Context) ([]store.Setting, error) {
	rows, err := s.query(ctx, "SELECT "+settingColumns+" FROM settings ORDER BY `key`")
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	result := make([]store.Setting, 0) // 与 memstore 一致：空表返回空切片
	for rows.Next() {
		st, err := scanSettingRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *st)
	}
	return result, rows.Err()
}

// SetSetting 写入/覆盖设置。两步查写 upsert（不用 ON CONFLICT / ON DUPLICATE KEY 方言 upsert）：
// 先查命中 → UPDATE 整行，未命中 → INSERT；并发插入撞主键时转 UPDATE 分支。
func (s *SQLStore) SetSetting(ctx context.Context, st store.Setting) error {
	updatedAt := timeToMillis(st.UpdatedAt)

	var one int
	err := s.queryRow(ctx, "SELECT 1 FROM settings WHERE `key` = ?", st.Key).Scan(&one)
	switch {
	case err == nil:
		_, err = s.exec(ctx, "UPDATE settings SET `value` = ?, updated_at = ? WHERE `key` = ?",
			st.Value, updatedAt, st.Key)
		if err != nil {
			return fmt.Errorf("覆盖设置: %w", mapErr(err))
		}
	case errors.Is(err, sql.ErrNoRows):
		_, err = s.exec(ctx, "INSERT INTO settings (`key`, `value`, updated_at) VALUES (?, ?, ?)",
			st.Key, st.Value, updatedAt)
		if err != nil && isUniqueViolation(err) {
			// 并发插入撞主键：转 UPDATE 整行覆盖。
			_, err = s.exec(ctx, "UPDATE settings SET `value` = ?, updated_at = ? WHERE `key` = ?",
				st.Value, updatedAt, st.Key)
		}
		if err != nil {
			return fmt.Errorf("写入设置: %w", mapErr(err))
		}
	default:
		return fmt.Errorf("查设置: %w", mapErr(err))
	}
	return nil
}

// pluginSourceColumns 是 plugin_sources 表的查询列清单（scanPluginSourceRow 对齐）。
const pluginSourceColumns = `id, url, host, owner, repo, last_error, last_checked_at, plugins_json, created_at`

// scanPluginSourceRow 扫描单行 plugin_sources（*sql.Row 或 *sql.Rows 都可用）。
func scanPluginSourceRow(scanner interface{ Scan(...any) error }) (*store.PluginSource, error) {
	var (
		p           store.PluginSource
		lastChecked *int64
		pluginsJSON sql.NullString
		createdAt   int64
	)
	if err := scanner.Scan(&p.ID, &p.URL, &p.Host, &p.Owner, &p.Repo, &p.LastError, &lastChecked, &pluginsJSON, &createdAt); err != nil {
		return nil, mapErr(err)
	}
	p.LastCheckedAt = millisToPtrTime(lastChecked)
	p.PluginsJSON = pluginsJSON.String
	p.CreatedAt = millisToTime(createdAt)
	return &p, nil
}

// CreatePluginSource 写入插件市场源。ID 冲突返回 ErrConflict（与 memstore 一致）。
func (s *SQLStore) CreatePluginSource(ctx context.Context, p store.PluginSource) error {
	_, err := s.exec(ctx, `INSERT INTO plugin_sources
		(id, url, host, owner, repo, last_error, last_checked_at, plugins_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.URL, p.Host, p.Owner, p.Repo, p.LastError,
		ptrTimeToMillis(p.LastCheckedAt), nullStr(p.PluginsJSON), timeToMillis(p.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("创建源: %w", mapErr(err))
	}
	return nil
}

// ListPluginSources 列出全部源（created_at 新→旧，与 memstore 一致）。
func (s *SQLStore) ListPluginSources(ctx context.Context) ([]store.PluginSource, error) {
	rows, err := s.query(ctx, "SELECT "+pluginSourceColumns+" FROM plugin_sources ORDER BY created_at DESC")
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	result := make([]store.PluginSource, 0) // 与 memstore 一致：空表返回空切片
	for rows.Next() {
		p, err := scanPluginSourceRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *p)
	}
	return result, rows.Err()
}

// GetPluginSource 按 ID 取源；不存在返回 ErrNotFound。
func (s *SQLStore) GetPluginSource(ctx context.Context, id string) (*store.PluginSource, error) {
	return scanPluginSourceRow(s.queryRow(ctx, "SELECT "+pluginSourceColumns+" FROM plugin_sources WHERE id = ?", id))
}

// UpdatePluginSource 整行覆盖（与 memstore 一致）。不存在返回 ErrNotFound。
// MySQL 默认按"变更行数"计数：整行覆盖值完全未变时也返回 0，故回查确认（同 UpdateRun）。
func (s *SQLStore) UpdatePluginSource(ctx context.Context, p store.PluginSource) error {
	res, err := s.exec(ctx, `UPDATE plugin_sources
		SET url = ?, host = ?, owner = ?, repo = ?, last_error = ?, last_checked_at = ?, plugins_json = ?, created_at = ?
		WHERE id = ?`,
		p.URL, p.Host, p.Owner, p.Repo, p.LastError,
		ptrTimeToMillis(p.LastCheckedAt), nullStr(p.PluginsJSON), timeToMillis(p.CreatedAt), p.ID,
	)
	if err != nil {
		return fmt.Errorf("更新源: %w", mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// 回查确认行是否存在（MySQL 值未变 → 0 行）。
		var one int
		err := s.queryRow(ctx, "SELECT 1 FROM plugin_sources WHERE id = ?", p.ID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("查源 %s: %w", p.ID, mapErr(err))
		}
	}
	return nil
}

// DeletePluginSource 删除源；不存在返回 ErrNotFound（与 memstore 一致）。
func (s *SQLStore) DeletePluginSource(ctx context.Context, id string) error {
	res, err := s.exec(ctx, "DELETE FROM plugin_sources WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("删除源: %w", mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// ---------------------------------------------------------------------------
// 渠道 CRUD
// ---------------------------------------------------------------------------

// CreateChannel 创建渠道，ID 冲突返回 ErrConflict。
func (s *SQLStore) CreateChannel(ctx context.Context, c store.ChannelRecord) error {
	cfgStr := string(c.Config)
	_, err := s.exec(ctx, `INSERT INTO channels
		(id, provider_id, name, config, enabled, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.ProviderID, c.Name, cfgStr,
		boolToInt(c.Enabled), c.Version,
		timeToMillis(c.CreatedAt), timeToMillis(c.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("创建渠道: %w", mapErr(err))
	}
	return nil
}

// GetChannel 按 ID 获取渠道。
func (s *SQLStore) GetChannel(ctx context.Context, id string) (*store.ChannelRecord, error) {
	var (
		c         store.ChannelRecord
		cfgStr    string
		enabledI  int
		createdAt int64
		updatedAt int64
	)
	err := s.queryRow(ctx, `SELECT id, provider_id, name, config, enabled, version, created_at, updated_at
		FROM channels WHERE id = ?`, id).Scan(
		&c.ID, &c.ProviderID, &c.Name, &cfgStr, &enabledI, &c.Version, &createdAt, &updatedAt,
	)
	if err != nil {
		return nil, mapErr(err)
	}
	c.Config = json.RawMessage(cfgStr)
	c.Enabled = intToBool(enabledI)
	c.CreatedAt = millisToTime(createdAt)
	c.UpdatedAt = millisToTime(updatedAt)
	return &c, nil
}

// ListChannels 列出全部渠道。
func (s *SQLStore) ListChannels(ctx context.Context) ([]store.ChannelRecord, error) {
	rows, err := s.query(ctx, `SELECT id, provider_id, name, config, enabled, version, created_at, updated_at
		FROM channels ORDER BY id`)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var result []store.ChannelRecord
	for rows.Next() {
		var (
			c         store.ChannelRecord
			cfgStr    string
			enabledI  int
			createdAt int64
			updatedAt int64
		)
		if err := rows.Scan(&c.ID, &c.ProviderID, &c.Name, &cfgStr, &enabledI, &c.Version, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("扫描渠道: %w", err)
		}
		c.Config = json.RawMessage(cfgStr)
		c.Enabled = intToBool(enabledI)
		c.CreatedAt = millisToTime(createdAt)
		c.UpdatedAt = millisToTime(updatedAt)
		result = append(result, c)
	}
	return result, rows.Err()
}

// UpdateChannel 整行覆盖并 version+1、updated_at=now。
func (s *SQLStore) UpdateChannel(ctx context.Context, c store.ChannelRecord) error {
	cfgStr := string(c.Config)
	res, err := s.exec(ctx, `UPDATE channels
		SET provider_id = ?, name = ?, config = ?, enabled = ?, version = version + 1, updated_at = ?
		WHERE id = ?`,
		c.ProviderID, c.Name, cfgStr, boolToInt(c.Enabled),
		timeToMillis(c.UpdatedAt), c.ID,
	)
	if err != nil {
		return fmt.Errorf("更新渠道: %w", mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// DeleteChannel 删除渠道；被路由引用时返回 ErrConflict。
func (s *SQLStore) DeleteChannel(ctx context.Context, id string) error {
	// 检查路由引用。
	routes, err := s.ListRoutes(ctx)
	if err != nil {
		return fmt.Errorf("查路由引用: %w", err)
	}
	for _, r := range routes {
		for _, cid := range r.ChannelIDs {
			if cid == id {
				return fmt.Errorf("%w: 渠道 %s 被路由 %s 引用", store.ErrConflict, id, r.ID)
			}
		}
	}

	res, err := s.exec(ctx, "DELETE FROM channels WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("删除渠道: %w", mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// ---------------------------------------------------------------------------
// 路由 CRUD
// ---------------------------------------------------------------------------

// CreateRoute 创建路由，ID 冲突返回 ErrConflict。
func (s *SQLStore) CreateRoute(ctx context.Context, r store.RouteRecord) error {
	chIDsJSON, err := marshalJSON(r.ChannelIDs)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO routes
		(id, name, strategy, workflow, channel_ids, enabled, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Name, string(r.StrategyJSON), nullStr(string(r.Workflow)), chIDsJSON,
		boolToInt(r.Enabled), r.Version,
		timeToMillis(r.CreatedAt), timeToMillis(r.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("创建路由: %w", mapErr(err))
	}
	return nil
}

// GetRoute 按 ID 获取路由。
func (s *SQLStore) GetRoute(ctx context.Context, id string) (*store.RouteRecord, error) {
	var (
		r           store.RouteRecord
		strategyStr string
		workflowNS  sql.NullString
		chIDsJSON   string
		enabledI    int
		createdAt   int64
		updatedAt   int64
	)
	err := s.queryRow(ctx, `SELECT id, name, strategy, workflow, channel_ids, enabled, version, created_at, updated_at
		FROM routes WHERE id = ?`, id).Scan(
		&r.ID, &r.Name, &strategyStr, &workflowNS, &chIDsJSON, &enabledI, &r.Version, &createdAt, &updatedAt,
	)
	if err != nil {
		return nil, mapErr(err)
	}
	// strategy TEXT 列原样读出（旧字符串行如 "fanout" 照读，core.ParseStrategy 兼容）。
	r.StrategyJSON = json.RawMessage(strategyStr)
	// workflow NULL ↔ nil（非空为 PipelineSpec JSON）。
	if workflowNS.Valid {
		r.Workflow = json.RawMessage(workflowNS.String)
	}
	if err := json.Unmarshal([]byte(chIDsJSON), &r.ChannelIDs); err != nil {
		return nil, fmt.Errorf("反序列化 channel_ids: %w", err)
	}
	r.Enabled = intToBool(enabledI)
	r.CreatedAt = millisToTime(createdAt)
	r.UpdatedAt = millisToTime(updatedAt)
	return &r, nil
}

// ListRoutes 列出全部路由。
func (s *SQLStore) ListRoutes(ctx context.Context) ([]store.RouteRecord, error) {
	rows, err := s.query(ctx, `SELECT id, name, strategy, workflow, channel_ids, enabled, version, created_at, updated_at
		FROM routes ORDER BY id`)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var result []store.RouteRecord
	for rows.Next() {
		var (
			r           store.RouteRecord
			strategyStr string
			workflowNS  sql.NullString
			chIDsJSON   string
			enabledI    int
			createdAt   int64
			updatedAt   int64
		)
		if err := rows.Scan(&r.ID, &r.Name, &strategyStr, &workflowNS, &chIDsJSON, &enabledI, &r.Version, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("扫描路由: %w", err)
		}
		r.StrategyJSON = json.RawMessage(strategyStr)
		if workflowNS.Valid {
			r.Workflow = json.RawMessage(workflowNS.String)
		}
		if err := json.Unmarshal([]byte(chIDsJSON), &r.ChannelIDs); err != nil {
			return nil, fmt.Errorf("反序列化 channel_ids: %w", err)
		}
		r.Enabled = intToBool(enabledI)
		r.CreatedAt = millisToTime(createdAt)
		r.UpdatedAt = millisToTime(updatedAt)
		result = append(result, r)
	}
	return result, rows.Err()
}

// UpdateRoute 整行覆盖并 version+1、updated_at=now。
func (s *SQLStore) UpdateRoute(ctx context.Context, r store.RouteRecord) error {
	chIDsJSON, err := marshalJSON(r.ChannelIDs)
	if err != nil {
		return err
	}
	res, err := s.exec(ctx, `UPDATE routes
		SET name = ?, strategy = ?, workflow = ?, channel_ids = ?, enabled = ?, version = version + 1, updated_at = ?
		WHERE id = ?`,
		r.Name, string(r.StrategyJSON), nullStr(string(r.Workflow)), chIDsJSON, boolToInt(r.Enabled),
		timeToMillis(r.UpdatedAt), r.ID,
	)
	if err != nil {
		return fmt.Errorf("更新路由: %w", mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// DeleteRoute 直接删除路由。
func (s *SQLStore) DeleteRoute(ctx context.Context, id string) error {
	res, err := s.exec(ctx, "DELETE FROM routes WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("删除路由: %w", mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// ---------------------------------------------------------------------------
// 附件资产库（内容寻址）
// ---------------------------------------------------------------------------

// assetColumns 是 assets 表的查询列清单（scanAssetRow 对齐）。
const assetColumns = `id, sha256, name, mime, size, created_at`

// scanAssetRow 扫描单行资产（*sql.Row 或 *sql.Rows 都可用）。
func scanAssetRow(scanner interface{ Scan(...any) error }) (*store.AssetRecord, error) {
	var (
		a         store.AssetRecord
		createdAt int64
	)
	if err := scanner.Scan(&a.ID, &a.SHA256, &a.Name, &a.MIME, &a.Size, &createdAt); err != nil {
		return nil, mapErr(err)
	}
	a.CreatedAt = millisToTime(createdAt)
	return &a, nil
}

// CreateAsset 写入资产元数据。同内容（sha256）重复写入返回已有条目与
// created=false（不新建行、不改名）；并发重复上传靠 sha256 唯一约束兜底
// （冲突 → 回读已有条目）。ID 冲突但内容不同（理论不可达）→ ErrConflict。
func (s *SQLStore) CreateAsset(ctx context.Context, a store.AssetRecord) (store.AssetRecord, bool, error) {
	_, err := s.exec(ctx, `INSERT INTO assets
		(id, sha256, name, mime, size, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		a.ID, a.SHA256, a.Name, a.MIME, a.Size, timeToMillis(a.CreatedAt),
	)
	if err != nil {
		if isUniqueViolation(err) {
			// 冲突：按 sha256 回读 —— 命中即同内容重复上传（返回原条目）。
			if old, gerr := s.GetAssetBySHA256(ctx, a.SHA256); gerr == nil {
				return *old, false, nil
			}
			return store.AssetRecord{}, false, store.ErrConflict
		}
		return store.AssetRecord{}, false, fmt.Errorf("写入资产: %w", mapErr(err))
	}
	return a, true, nil
}

// GetAsset 按 ID 取资产元数据。
func (s *SQLStore) GetAsset(ctx context.Context, id string) (*store.AssetRecord, error) {
	row := s.queryRow(ctx, "SELECT "+assetColumns+" FROM assets WHERE id = ?", id)
	a, err := scanAssetRow(row)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// GetAssetBySHA256 按内容指纹取资产元数据（上传去重用）。
func (s *SQLStore) GetAssetBySHA256(ctx context.Context, sha string) (*store.AssetRecord, error) {
	row := s.queryRow(ctx, "SELECT "+assetColumns+" FROM assets WHERE sha256 = ?", sha)
	a, err := scanAssetRow(row)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// ListAssets 分页列资产（created_at 新→旧）。语义同 ListAudit（total=总数）。
func (s *SQLStore) ListAssets(ctx context.Context, limit, offset int) ([]store.AssetRecord, int, error) {
	limit, offset = pageParams(limit, offset)
	var total int
	if err := s.queryRow(ctx, "SELECT COUNT(*) FROM assets").Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计资产: %w", mapErr(err))
	}
	rows, err := s.query(ctx, "SELECT "+assetColumns+" FROM assets ORDER BY created_at DESC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("列资产: %w", mapErr(err))
	}
	defer rows.Close()
	var result []store.AssetRecord
	for rows.Next() {
		a, err := scanAssetRow(rows)
		if err != nil {
			return nil, 0, err
		}
		result = append(result, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(result) == 0 && offset > 0 {
		result = []store.AssetRecord{}
	}
	return result, total, nil
}

// DeleteAsset 删除资产元数据。
func (s *SQLStore) DeleteAsset(ctx context.Context, id string) error {
	res, err := s.exec(ctx, "DELETE FROM assets WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("删除资产: %w", mapErr(err))
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}
