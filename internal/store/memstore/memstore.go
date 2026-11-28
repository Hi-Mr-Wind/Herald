// Package memstore 提供 store.Store 的内存实现，用于测试与单机场景。
// 语义与 sqlstore 一致（幂等键、租约回收、聚合状态规则），互斥锁保证并发安全。
package memstore

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// MemStore 是基于内存的 store.Store 实现。
type MemStore struct {
	mu          sync.RWMutex
	messages    map[string]*store.MessageRecord
	outbox      map[string]*store.OutboxRecord
	attempts    map[string]*store.AttemptRecord
	channels    map[string]*store.ChannelRecord
	routes      map[string]*store.RouteRecord
	runs        map[string]*store.RunRecord
	nodeRuns    map[string]*store.NodeRunRecord // key: runID|nodeID|iteration
	audits      map[string]*store.AuditRecord
	users       map[string]*store.User         // key: username
	sessions    map[string]*store.Session      // key: tokenHash
	apiKeys     map[string]*store.APIKey       // key: id
	settings    map[string]*store.Setting      // key: key
	sources     map[string]*store.PluginSource // key: id
	assets      map[string]*store.AssetRecord  // key: id（内容寻址）
	assetsBySHA map[string]string              // sha256 → id（上传去重索引）
}

// 确保 MemStore 实现 store.Store。
var _ store.Store = (*MemStore)(nil)

// New 创建一个空的 MemStore。
func New() *MemStore {
	return &MemStore{
		messages:    make(map[string]*store.MessageRecord),
		outbox:      make(map[string]*store.OutboxRecord),
		attempts:    make(map[string]*store.AttemptRecord),
		channels:    make(map[string]*store.ChannelRecord),
		routes:      make(map[string]*store.RouteRecord),
		runs:        make(map[string]*store.RunRecord),
		nodeRuns:    make(map[string]*store.NodeRunRecord),
		audits:      make(map[string]*store.AuditRecord),
		users:       make(map[string]*store.User),
		sessions:    make(map[string]*store.Session),
		apiKeys:     make(map[string]*store.APIKey),
		settings:    make(map[string]*store.Setting),
		sources:     make(map[string]*store.PluginSource),
		assets:      make(map[string]*store.AssetRecord),
		assetsBySHA: make(map[string]string),
	}
}

// Migrate 内存存储无需迁移。
func (m *MemStore) Migrate(_ context.Context) error { return nil }

// Ping 内存存储始终可用。
func (m *MemStore) Ping(_ context.Context) error { return nil }

// ---------------------------------------------------------------------------
// Enqueue
// ---------------------------------------------------------------------------

// Enqueue 写入消息 + 全部 outbox 行。幂等键命中已有消息时返回已有 ID。
func (m *MemStore) Enqueue(_ context.Context, msg store.MessageRecord, outs []store.OutboxRecord) (store.EnqueueResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 幂等键检查（作用域 = app_id）。
	if msg.IdempotencyKey != "" {
		for _, existing := range m.messages {
			if existing.IdempotencyKey == msg.IdempotencyKey && existing.AppID == msg.AppID {
				return store.EnqueueResult{MessageID: existing.ID, Created: false}, nil
			}
		}
	}

	// 插入消息。
	m.messages[msg.ID] = &msg

	// 插入 outbox 行。
	for i := range outs {
		outs[i].MessageID = msg.ID // 确保关联
		ob := outs[i]
		m.outbox[ob.ID] = &ob
	}

	return store.EnqueueResult{MessageID: msg.ID, Created: true}, nil
}

// ---------------------------------------------------------------------------
// GetMessage
// ---------------------------------------------------------------------------

// GetMessage 返回消息聚合视图。
func (m *MemStore) GetMessage(_ context.Context, id string) (*store.MessageDetail, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	msg, ok := m.messages[id]
	if !ok {
		return nil, store.ErrNotFound
	}

	// 收集 outbox 行。
	var deliveries []store.OutboxRecord
	for _, ob := range m.outbox {
		if ob.MessageID == id {
			deliveries = append(deliveries, *ob)
		}
	}
	sort.Slice(deliveries, func(i, j int) bool {
		return deliveries[i].CreatedAt.Before(deliveries[j].CreatedAt)
	})

	// 收集 attempts（按 outbox ID 分组）。
	attempts := make(map[string][]store.AttemptRecord)
	for _, a := range m.attempts {
		attempts[a.OutboxID] = append(attempts[a.OutboxID], *a)
	}
	for k := range attempts {
		sort.Slice(attempts[k], func(i, j int) bool {
			return attempts[k][i].Attempt < attempts[k][j].Attempt
		})
	}

	return &store.MessageDetail{Message: *msg, Deliveries: deliveries, Attempts: attempts}, nil
}

// ---------------------------------------------------------------------------
// Claim
// ---------------------------------------------------------------------------

// Claim 认领一批待投递任务。excludeChannels 中的渠道跳过（限流/熔断拦截）。
func (m *MemStore) Claim(_ context.Context, owner string, now time.Time, lease time.Duration, limit int, excludeChannels []string) ([]store.OutboxRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if limit <= 0 {
		return nil, nil
	}
	excluded := make(map[string]bool, len(excludeChannels))
	for _, ch := range excludeChannels {
		excluded[ch] = true
	}

	// 收集候选行。
	type candidate struct {
		id string
		ob *store.OutboxRecord
	}
	var candidates []candidate
	for id, ob := range m.outbox {
		if excluded[ob.ChannelID] {
			continue
		}
		switch ob.Status {
		case core.OutboxStatusPending:
			if !ob.NextAttemptAt.After(now) {
				candidates = append(candidates, candidate{id, ob})
			}
		case core.OutboxStatusLeased:
			if ob.LeaseUntil != nil && ob.LeaseUntil.Before(now) {
				candidates = append(candidates, candidate{id, ob})
			}
		}
	}

	// 按 next_attempt_at 排序。
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].ob.NextAttemptAt.Before(candidates[j].ob.NextAttemptAt)
	})

	// 取 limit 条。
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	// 认领。
	result := make([]store.OutboxRecord, 0, len(candidates))
	leaseUntil := now.Add(lease)
	for _, c := range candidates {
		c.ob.Status = core.OutboxStatusLeased
		c.ob.Attempts++
		c.ob.LeaseOwner = owner
		c.ob.LeaseUntil = &leaseUntil
		c.ob.UpdatedAt = now
		result = append(result, *c.ob)
	}
	return result, nil
}

// ---------------------------------------------------------------------------
// Complete / Fail
// ---------------------------------------------------------------------------

// Complete 标记投递成功。
func (m *MemStore) Complete(_ context.Context, id, externalID string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	ob, ok := m.outbox[id]
	if !ok {
		return store.ErrNotFound
	}

	ob.Status = core.OutboxStatusSucceeded
	ob.ExternalID = externalID
	ob.UpdatedAt = now

	m.recalcMessageStatus(ob.MessageID, now)
	return nil
}

// Fail 落账一次失败。
func (m *MemStore) Fail(_ context.Context, id string, rec store.FailRecord, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	ob, ok := m.outbox[id]
	if !ok {
		return store.ErrNotFound
	}

	ob.LastError = rec.LastError
	ob.UpdatedAt = now
	if rec.RefundAttempt && ob.Attempts > 0 {
		ob.Attempts-- // 限流/熔断拦截不烧尝试次数
	}

	switch {
	case rec.Suppress:
		// 策略性抑制（如 quorum 已达标）：不算失败。
		ob.Status = core.OutboxStatusSuppressed
		ob.NextAttemptAt = time.UnixMilli(0)
		ob.LeaseOwner = ""
		ob.LeaseUntil = nil
	case rec.Retry:
		ob.Status = core.OutboxStatusPending
		ob.NextAttemptAt = rec.NextAttemptAt
		ob.LeaseOwner = ""
		ob.LeaseUntil = nil
	default:
		ob.Status = core.OutboxStatusDead
		ob.NextAttemptAt = time.UnixMilli(0) // 不再调度
		ob.LeaseOwner = ""
		ob.LeaseUntil = nil
	}

	m.recalcMessageStatus(ob.MessageID, now)
	return nil
}

// ActivateNext 把 (messageID, Seq>afterSeq) 中最小的 waiting 行转 pending。
func (m *MemStore) ActivateNext(_ context.Context, messageID string, afterSeq int, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var best *store.OutboxRecord
	for _, ob := range m.outbox {
		if ob.MessageID == messageID && ob.Status == core.OutboxStatusWaiting && ob.Seq > afterSeq {
			if best == nil || ob.Seq < best.Seq {
				best = ob
			}
		}
	}
	if best == nil {
		return false, nil
	}
	best.Status = core.OutboxStatusPending
	best.NextAttemptAt = now
	best.LeaseOwner = ""
	best.LeaseUntil = nil
	best.UpdatedAt = now
	m.recalcMessageStatus(messageID, now)
	return true, nil
}

// SuppressWaiting 把 waiting 行与未尝试的 pending 行转 suppressed。
func (m *MemStore) SuppressWaiting(_ context.Context, messageID string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	n := 0
	for _, ob := range m.outbox {
		if ob.MessageID != messageID {
			continue
		}
		if ob.Status == core.OutboxStatusWaiting ||
			(ob.Status == core.OutboxStatusPending && ob.Attempts == 0) {
			ob.Status = core.OutboxStatusSuppressed
			ob.NextAttemptAt = time.UnixMilli(0)
			ob.LeaseOwner = ""
			ob.LeaseUntil = nil
			ob.UpdatedAt = now
			n++
		}
	}
	if n > 0 {
		m.recalcMessageStatus(messageID, now)
	}
	return n, nil
}

// SuppressForDigest 把消息全部未终态投递行（waiting/pending/leased）转 suppressed
// 并写 last_error=note，消息状态置 "suppressed"（digest 归并专用：不走聚合重算，
// 归并不算失败；见 store.SuppressForDigest 契约）。
func (m *MemStore) SuppressForDigest(_ context.Context, messageID, note string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	msg, ok := m.messages[messageID]
	if !ok {
		return 0, store.ErrNotFound
	}
	n := 0
	for _, ob := range m.outbox {
		if ob.MessageID != messageID {
			continue
		}
		switch ob.Status {
		case core.OutboxStatusSucceeded, core.OutboxStatusDead, core.OutboxStatusSuppressed:
			continue // 终态不变
		}
		ob.Status = core.OutboxStatusSuppressed
		ob.LastError = note
		ob.NextAttemptAt = time.UnixMilli(0)
		ob.LeaseOwner = ""
		ob.LeaseUntil = nil
		ob.UpdatedAt = now
		n++
	}
	// 消息置 suppressed（"suppressed" 为 digest 归并态，policy-spec「聚合摘要」节）。
	msg.Status = "suppressed"
	msg.UpdatedAt = now
	return n, nil
}

// CountSucceeded 统计已成功投递数。
func (m *MemStore) CountSucceeded(_ context.Context, messageID string) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	n := 0
	for _, ob := range m.outbox {
		if ob.MessageID == messageID && ob.Status == core.OutboxStatusSucceeded {
			n++
		}
	}
	return n, nil
}

// recalcMessageStatus 重算消息聚合状态（调用方必须已持有写锁）。
// 规则（store.Store 注释同款）：suppressed 不参与判定；还有 pending/leased/waiting → sending；
// 全部 succeeded 或"成功且存在 suppressed"（failover/quorum 策略性成功）→ sent；
// 有成有死 → partially_sent；全死 → failed。
func (m *MemStore) recalcMessageStatus(messageID string, now time.Time) {
	msg, ok := m.messages[messageID]
	if !ok {
		return
	}

	var (
		hasInFlight   bool
		hasSucceeded  bool
		hasDead       bool
		hasSuppressed bool
	)
	for _, ob := range m.outbox {
		if ob.MessageID != messageID {
			continue
		}
		switch ob.Status {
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

	switch {
	case hasInFlight:
		msg.Status = core.MessageStatusSending
	case hasSucceeded && (hasSuppressed || !hasDead):
		msg.Status = core.MessageStatusSent
	case hasSucceeded:
		msg.Status = core.MessageStatusPartiallySent
	default:
		msg.Status = core.MessageStatusFailed
	}
	msg.UpdatedAt = now
}

// ---------------------------------------------------------------------------
// InsertAttempt
// ---------------------------------------------------------------------------

// InsertAttempt 插入审计行。
func (m *MemStore) InsertAttempt(_ context.Context, a store.AttemptRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	cp := a
	m.attempts[a.ID] = &cp
	return nil
}

// ---------------------------------------------------------------------------
// ReplayDead
// ---------------------------------------------------------------------------

// ReplayDead 把一条消息的全部死信投递重置为 pending。
func (m *MemStore) ReplayDead(_ context.Context, messageID string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.messages[messageID]; !ok {
		return 0, store.ErrNotFound
	}

	count := 0
	for _, ob := range m.outbox {
		if ob.MessageID == messageID && ob.Status == core.OutboxStatusDead {
			ob.Status = core.OutboxStatusPending
			ob.Attempts = 0
			ob.NextAttemptAt = now
			ob.LastError = ""
			ob.LeaseOwner = ""
			ob.LeaseUntil = nil
			ob.UpdatedAt = now
			count++
		}
	}

	m.recalcMessageStatus(messageID, now)
	return count, nil
}

// ---------------------------------------------------------------------------
// 渠道 CRUD
// ---------------------------------------------------------------------------

// CreateChannel 创建渠道，ID 冲突返回 ErrConflict。
func (m *MemStore) CreateChannel(_ context.Context, c store.ChannelRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.channels[c.ID]; ok {
		return fmt.Errorf("%w: 渠道 %s 已存在", store.ErrConflict, c.ID)
	}
	cp := c
	m.channels[c.ID] = &cp
	return nil
}

// GetChannel 按 ID 获取渠道。
func (m *MemStore) GetChannel(_ context.Context, id string) (*store.ChannelRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	c, ok := m.channels[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *c
	return &cp, nil
}

// ListChannels 列出全部渠道。
func (m *MemStore) ListChannels(_ context.Context) ([]store.ChannelRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]store.ChannelRecord, 0, len(m.channels))
	for _, c := range m.channels {
		result = append(result, *c)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

// UpdateChannel 整行覆盖并 version+1、updated_at=now。
func (m *MemStore) UpdateChannel(_ context.Context, c store.ChannelRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing, ok := m.channels[c.ID]
	if !ok {
		return store.ErrNotFound
	}
	existing.ProviderID = c.ProviderID
	existing.Name = c.Name
	existing.Config = c.Config
	existing.Enabled = c.Enabled
	existing.Version++
	existing.UpdatedAt = c.UpdatedAt
	return nil
}

// DeleteChannel 删除渠道；被路由引用时返回 ErrConflict。
func (m *MemStore) DeleteChannel(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.channels[id]; !ok {
		return store.ErrNotFound
	}

	// 检查路由引用。
	for _, r := range m.routes {
		for _, cid := range r.ChannelIDs {
			if cid == id {
				return fmt.Errorf("%w: 渠道 %s 被路由 %s 引用", store.ErrConflict, id, r.ID)
			}
		}
	}

	delete(m.channels, id)
	return nil
}

// ---------------------------------------------------------------------------
// 路由 CRUD
// ---------------------------------------------------------------------------

// CreateRoute 创建路由，ID 冲突返回 ErrConflict。
func (m *MemStore) CreateRoute(_ context.Context, r store.RouteRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.routes[r.ID]; ok {
		return fmt.Errorf("%w: 路由 %s 已存在", store.ErrConflict, r.ID)
	}
	cp := r
	m.routes[r.ID] = &cp
	return nil
}

// GetRoute 按 ID 获取路由。
func (m *MemStore) GetRoute(_ context.Context, id string) (*store.RouteRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	r, ok := m.routes[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

// ListRoutes 列出全部路由。
func (m *MemStore) ListRoutes(_ context.Context) ([]store.RouteRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]store.RouteRecord, 0, len(m.routes))
	for _, r := range m.routes {
		result = append(result, *r)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}

// UpdateRoute 整行覆盖并 version+1、updated_at=now。
func (m *MemStore) UpdateRoute(_ context.Context, r store.RouteRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing, ok := m.routes[r.ID]
	if !ok {
		return store.ErrNotFound
	}
	existing.Name = r.Name
	existing.StrategyJSON = r.StrategyJSON
	existing.Workflow = r.Workflow
	existing.ChannelIDs = r.ChannelIDs
	existing.Enabled = r.Enabled
	existing.Version++
	existing.UpdatedAt = r.UpdatedAt
	return nil
}

// DeleteRoute 直接删除路由。
func (m *MemStore) DeleteRoute(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.routes[id]; !ok {
		return store.ErrNotFound
	}
	delete(m.routes, id)
	return nil
}

// ---------------------------------------------------------------------------
// AppendDeliveries（工作流 send 节点动态展开）
// ---------------------------------------------------------------------------

// DeliveryStatsSince 统计窗口内投递结果（告警联动用）。
func (m *MemStore) DeliveryStatsSince(_ context.Context, since time.Time) (int, int, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	total, dead, suppressed := 0, 0, 0
	for _, ob := range m.outbox {
		if ob.UpdatedAt.Before(since) {
			continue
		}
		switch ob.Status {
		case core.OutboxStatusSucceeded:
			total++
		case core.OutboxStatusDead:
			total++
			dead++
		case core.OutboxStatusSuppressed:
			suppressed++
		}
	}
	return total, dead, suppressed, nil
}

// DeliveryTimeline 为指标时序重启回填统计 since 以来的投递结果
// （近似口径见 store.Store 契约注释）：内存联接 attempts × outbox 分类入 60s 桶，
// 语义与 sqlstore 的聚合 SQL 一致：
//   - 尝试行按 finished_at 入桶：ok=1→sent；ok=0 且 outbox.status=dead 且
//     a.attempt=o.attempts（末次失败）→dead；ok=0 其余→retried；
//     LatSumMs += finished_at-started_at（毫秒）；
//   - suppressed 投递行按 updated_at 入桶→suppressed（无尝试行，耗时记 0）；
//   - 渠道维度同口径聚合 (channel_id, provider_id)。
//
// 桶按 T 升序、渠道按 (channel_id, provider_id) 升序返回。
func (m *MemStore) DeliveryTimeline(_ context.Context, since time.Time) ([]store.TimelineBucket, []store.TimelineChannel, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	sinceMs := since.UnixMilli()
	bucketIdx := map[int64]int{} // 桶起点 T → buckets 下标
	var buckets []store.TimelineBucket
	chanIdx := map[string]int{} // channelID\0providerID → chans 下标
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

	// 尝试行联 outbox 分类（与 SQL JOIN 同口径；孤儿尝试行跳过）。
	for _, a := range m.attempts {
		ob, ok := m.outbox[a.OutboxID]
		if !ok {
			continue
		}
		finMs := a.FinishedAt.UnixMilli()
		if finMs < sinceMs {
			continue
		}
		var sent, retried, dead int
		switch {
		case a.OK:
			sent = 1
		case ob.Status == core.OutboxStatusDead && a.Attempt == ob.Attempts:
			dead = 1
		default:
			retried = 1
		}
		latMs := float64(finMs - a.StartedAt.UnixMilli())

		b := bucketAt(finMs / 1000 / 60 * 60)
		b.Sent += sent
		b.Retried += retried
		b.Dead += dead
		b.LatSumMs += latMs
		c := chanAt(ob.ChannelID, ob.ProviderID)
		c.Sent += sent
		c.Retried += retried
		c.Dead += dead
		c.LatSumMs += latMs
	}

	// suppressed 投递行（无尝试行）：按 updated_at 入桶，耗时记 0。
	for _, ob := range m.outbox {
		if ob.Status != core.OutboxStatusSuppressed {
			continue
		}
		upMs := ob.UpdatedAt.UnixMilli()
		if upMs < sinceMs {
			continue
		}
		bucketAt(upMs/1000/60*60).Suppressed++
		chanAt(ob.ChannelID, ob.ProviderID).Suppressed++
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

// ListMessageRetentionCandidates：olderThan 非零按时间过滤；keepNewest>0 保留最新 N 条。
func (m *MemStore) ListMessageRetentionCandidates(_ context.Context, olderThan time.Time, keepNewest, limit int) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var rows []*store.MessageRecord
	for _, msg := range m.messages {
		if !olderThan.IsZero() && !msg.CreatedAt.Before(olderThan) {
			continue
		}
		rows = append(rows, msg)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].CreatedAt.After(rows[j].CreatedAt) })
	if keepNewest > 0 && keepNewest < len(rows) {
		rows = rows[keepNewest:]
	} else if keepNewest > 0 {
		rows = nil
	}
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids, nil
}

// ListRunRetentionCandidates 同 ListMessageRetentionCandidates，针对运行。
func (m *MemStore) ListRunRetentionCandidates(_ context.Context, olderThan time.Time, keepNewest, limit int) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var rows []*store.RunRecord
	for _, r := range m.runs {
		if !olderThan.IsZero() && !r.CreatedAt.Before(olderThan) {
			continue
		}
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].CreatedAt.After(rows[j].CreatedAt) })
	if keepNewest > 0 && keepNewest < len(rows) {
		rows = rows[keepNewest:]
	} else if keepNewest > 0 {
		rows = nil
	}
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids, nil
}

// DeleteMessageCascade 级联删除消息 + outbox + attempts。
func (m *MemStore) DeleteMessageCascade(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.messages[id]; !ok {
		return store.ErrNotFound
	}
	delete(m.messages, id)
	for oid, ob := range m.outbox {
		if ob.MessageID == id {
			delete(m.outbox, oid)
			for aid, a := range m.attempts {
				if a.OutboxID == oid {
					delete(m.attempts, aid)
				}
			}
		}
	}
	return nil
}

// DeleteRunCascade 级联删除运行 + 节点记录。
func (m *MemStore) DeleteRunCascade(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.runs[id]; !ok {
		return store.ErrNotFound
	}
	delete(m.runs, id)
	for k, n := range m.nodeRuns {
		if n.RunID == id {
			delete(m.nodeRuns, k)
		}
	}
	return nil
}

// AppendDeliveries 给已有消息动态追加 outbox 行并重算状态。
func (m *MemStore) AppendDeliveries(_ context.Context, messageID string, outs []store.OutboxRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	msg, ok := m.messages[messageID]
	if !ok {
		return store.ErrNotFound
	}
	for i := range outs {
		outs[i].MessageID = messageID
		ob := outs[i]
		m.outbox[ob.ID] = &ob
	}
	m.recalcMessageStatus(messageID, msg.UpdatedAt)
	return nil
}

// UpdateMessageContext 把 apply 后的消息上下文写回消息行（契约见
// store.Store.UpdateMessageContext：payload/variables 整体替换、首次原值快照幂等
// 保留、并发 last-write-wins、消息不存在 → ErrNotFound）。
//
// 值经 JSON 往返深拷贝后存入：与 sqlstore 的 TEXT 落库-读回同型（数字统一
// float64），保证两实现 GetMessage 读回完全一致，且与调用方副本解耦。
func (m *MemStore) UpdateMessageContext(_ context.Context, id string, payload map[string]any, variables map[string]string, original *store.OriginalContext) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	msg, ok := m.messages[id]
	if !ok {
		return store.ErrNotFound
	}

	// payload / variables 整体替换（nil 按空 map，与 sqlstore 写 "{}" 读回一致）。
	// JSON 往返深拷贝：数字统一 float64（与 sqlstore TEXT 读回同型），且与调用方解耦。
	if payload == nil {
		payload = map[string]any{}
	}
	if variables == nil {
		variables = map[string]string{}
	}
	pb, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("拷贝 payload: %w", err)
	}
	var p map[string]any
	if err := json.Unmarshal(pb, &p); err != nil {
		return fmt.Errorf("拷贝 payload: %w", err)
	}
	vb, err := json.Marshal(variables)
	if err != nil {
		return fmt.Errorf("拷贝 variables: %w", err)
	}
	var v map[string]string
	if err := json.Unmarshal(vb, &v); err != nil {
		return fmt.Errorf("拷贝 variables: %w", err)
	}
	msg.Payload = p
	msg.Variables = v

	// 首次 apply 原值快照：键缺失才写（幂等保留，可审计恢复）。
	if original != nil {
		if msg.Metadata == nil {
			msg.Metadata = map[string]string{}
		}
		if _, ok := msg.Metadata[store.MetadataOriginalPayload]; !ok {
			b, err := json.Marshal(original.Payload)
			if err != nil {
				return fmt.Errorf("序列化原值 payload: %w", err)
			}
			msg.Metadata[store.MetadataOriginalPayload] = string(b)
		}
		if _, ok := msg.Metadata[store.MetadataOriginalVariables]; !ok {
			b, err := json.Marshal(original.Variables)
			if err != nil {
				return fmt.Errorf("序列化原值 variables: %w", err)
			}
			msg.Metadata[store.MetadataOriginalVariables] = string(b)
		}
	}
	msg.UpdatedAt = time.Now()
	return nil
}

// ---------------------------------------------------------------------------
// 消息历史与审计
// ---------------------------------------------------------------------------

// statusMatches：filter 为单个状态或逗号分隔多状态（store.StatusFilter）。
func statusMatches(filter, status string) bool {
	for _, t := range store.StatusFilter(filter) {
		if t == status {
			return true
		}
	}
	return false
}

// payloadContainsQ 在 payload JSON 文本上做大小写不敏感子串匹配。
// 与 SQL 版（LOWER(CAST(payload AS TEXT)) LIKE ?，% 与 _ 转义为字面量）等价：
// q 整体按字面量子串匹配（子串匹配天然不含通配符语义）。
// 序列化用 json.Marshal（键排序），与 sqlstore 落库的 payload 文本同形。
func payloadContainsQ(payload map[string]any, q string) bool {
	if q == "" {
		return true
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(b)), strings.ToLower(q))
}

// ListMessages 按条件列消息（created_at 新→旧）。
func (m *MemStore) ListMessages(_ context.Context, f store.MessageFilter) ([]store.MessageRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var result []store.MessageRecord
	for _, msg := range m.messages {
		if f.RouteID != "" && msg.RouteID != f.RouteID {
			continue
		}
		if f.Status != "" && !statusMatches(f.Status, msg.Status) {
			continue
		}
		if !payloadContainsQ(msg.Payload, f.Q) {
			continue
		}
		result = append(result, *msg)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.After(result[j].CreatedAt) })
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if f.Offset > 0 {
		if f.Offset >= len(result) {
			return []store.MessageRecord{}, nil
		}
		result = result[f.Offset:]
	}
	if len(result) > limit {
		result = result[:limit]
	}
	return result, nil
}

// ListMessageSummaries 按条件列消息摘要（created_at 新→旧）：轻量列视图，
// 过滤/排序/分页语义与 ListMessages 一致（SQL 版为专用瘦身列清单）。
func (m *MemStore) ListMessageSummaries(_ context.Context, f store.MessageFilter) ([]store.MessageSummary, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var result []store.MessageSummary
	for _, msg := range m.messages {
		if f.RouteID != "" && msg.RouteID != f.RouteID {
			continue
		}
		if f.Status != "" && !statusMatches(f.Status, msg.Status) {
			continue
		}
		if !payloadContainsQ(msg.Payload, f.Q) {
			continue
		}
		result = append(result, store.MessageSummary{
			ID:             msg.ID,
			RouteID:        msg.RouteID,
			IdempotencyKey: msg.IdempotencyKey,
			Status:         msg.Status,
			Priority:       msg.Priority,
			CreatedAt:      msg.CreatedAt,
			UpdatedAt:      msg.UpdatedAt,
		})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.After(result[j].CreatedAt) })
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if f.Offset > 0 {
		if f.Offset >= len(result) {
			return []store.MessageSummary{}, nil
		}
		result = result[f.Offset:]
	}
	if len(result) > limit {
		result = result[:limit]
	}
	return result, nil
}

// AppendAudit 追加审计记录。
func (m *MemStore) AppendAudit(_ context.Context, a store.AuditRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	cp := a
	m.audits[a.ID] = &cp
	return nil
}

// ListAudit 分页列审计记录（at 新→旧）。limit<=0 取 50，offset<0 视为 0，
// offset 越界返回空切片；total 为审计总条数（见 store.Store 契约）。
func (m *MemStore) ListAudit(_ context.Context, limit, offset int) ([]store.AuditRecord, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]store.AuditRecord, 0, len(m.audits))
	for _, a := range m.audits {
		result = append(result, *a)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].At.After(result[j].At) })
	return paginate(result, limit, offset), len(result), nil
}

// ListDeadDeliveries 分页列死信投递（status=dead，updated_at 新→旧）。
// 返回摘要列（不含 config_snapshot，与 sqlstore 瘦身查询一致）。
func (m *MemStore) ListDeadDeliveries(_ context.Context, limit, offset int) ([]store.OutboxSummary, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var result []store.OutboxSummary
	for _, ob := range m.outbox {
		if ob.Status == core.OutboxStatusDead {
			result = append(result, store.OutboxSummary{
				ID:          ob.ID,
				MessageID:   ob.MessageID,
				ChannelID:   ob.ChannelID,
				ProviderID:  ob.ProviderID,
				Status:      ob.Status,
				Attempts:    ob.Attempts,
				MaxAttempts: ob.MaxAttempts,
				LastError:   ob.LastError,
				CreatedAt:   ob.CreatedAt,
				UpdatedAt:   ob.UpdatedAt,
			})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].UpdatedAt.After(result[j].UpdatedAt) })
	return paginate(result, limit, offset), len(result), nil
}

// paginate 统一分页语义（与 sqlstore 的 LIMIT/OFFSET 行为对齐）：
// limit<=0 取 50，offset<0 视为 0，offset 越界返回空切片。
func paginate[T any](in []T, limit, offset int) []T {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= len(in) {
		return []T{}
	}
	out := in[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ---------------------------------------------------------------------------
// Pipeline 运行持久化（断点续跑）
// ---------------------------------------------------------------------------

// CreateRun 写入运行行。
func (m *MemStore) CreateRun(_ context.Context, r store.RunRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.runs[r.ID]; ok {
		return fmt.Errorf("%w: 运行 %s 已存在", store.ErrConflict, r.ID)
	}
	cp := r
	m.runs[r.ID] = &cp
	return nil
}

// GetRun 按 ID 获取运行。
func (m *MemStore) GetRun(_ context.Context, id string) (*store.RunRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	r, ok := m.runs[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

// GetRunDetail 返回运行 + 节点记录。
func (m *MemStore) GetRunDetail(_ context.Context, id string) (*store.RunRecord, []store.NodeRunRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	r, ok := m.runs[id]
	if !ok {
		return nil, nil, store.ErrNotFound
	}
	var nodes []store.NodeRunRecord
	for _, n := range m.nodeRuns {
		if n.RunID == id {
			nodes = append(nodes, *n)
		}
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Iteration != nodes[j].Iteration {
			return nodes[i].Iteration < nodes[j].Iteration
		}
		return nodes[i].NodeID < nodes[j].NodeID
	})
	cp := *r
	return &cp, nodes, nil
}

// UpdateRun 整行覆盖。
func (m *MemStore) UpdateRun(_ context.Context, r store.RunRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.runs[r.ID]; !ok {
		return store.ErrNotFound
	}
	cp := r
	m.runs[r.ID] = &cp
	return nil
}

// ClaimRuns 认领到期运行（语义同 Claim：租约过期可回收）。
func (m *MemStore) ClaimRuns(_ context.Context, owner string, now time.Time, lease time.Duration, limit int) ([]store.RunRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if limit <= 0 {
		return nil, nil
	}
	type cand struct {
		id string
		r  *store.RunRecord
	}
	var candidates []cand
	for id, r := range m.runs {
		switch r.Status {
		case core.RunStatusQueued, core.RunStatusRunning:
			if r.LeaseUntil == nil || r.LeaseUntil.Before(now) {
				candidates = append(candidates, cand{id, r})
			}
		case core.RunStatusWaiting:
			if r.WakeAt != nil && !r.WakeAt.After(now) && (r.LeaseUntil == nil || r.LeaseUntil.Before(now)) {
				candidates = append(candidates, cand{id, r})
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].r.UpdatedAt.Before(candidates[j].r.UpdatedAt) })
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	leaseUntil := now.Add(lease)
	result := make([]store.RunRecord, 0, len(candidates))
	for _, c := range candidates {
		c.r.Status = core.RunStatusRunning
		c.r.LeaseOwner = owner
		c.r.LeaseUntil = &leaseUntil
		c.r.UpdatedAt = now
		result = append(result, *c.r)
	}
	return result, nil
}

// nodeRunKey 幂等键：run|node|iteration。
func nodeRunKey(runID, nodeID string, iteration int) string {
	return fmt.Sprintf("%s|%s|%d", runID, nodeID, iteration)
}

// UpsertNodeRun 按 (run_id, node_id, iteration) 写入/更新。
func (m *MemStore) UpsertNodeRun(_ context.Context, n store.NodeRunRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := nodeRunKey(n.RunID, n.NodeID, n.Iteration)
	if existing, ok := m.nodeRuns[key]; ok {
		// 保留 ID 与 StartedAt（更新不重置开始时间）。
		n.ID = existing.ID
		if n.StartedAt == nil {
			n.StartedAt = existing.StartedAt
		}
	}
	cp := n
	m.nodeRuns[key] = &cp
	return nil
}

// ListNodeRuns 返回运行的节点记录。
func (m *MemStore) ListNodeRuns(_ context.Context, runID string) ([]store.NodeRunRecord, error) {
	_, nodes, err := m.GetRunDetail(context.Background(), runID)
	return nodes, err
}

// ListRuns 按路由列出运行（新→旧）。
func (m *MemStore) ListRuns(_ context.Context, routeID string, limit int) ([]store.RunRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var result []store.RunRecord
	for _, r := range m.runs {
		if routeID == "" || r.RouteID == routeID {
			result = append(result, *r)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.After(result[j].CreatedAt) })
	if limit > 0 && len(result) > limit {
		result = result[:limit]
	}
	return result, nil
}

// ListRunsPage 按路由分页列运行（created_at 新→旧）。
// limit<=0 取 50，offset<0 视为 0；total 为该路由下的运行总数。
func (m *MemStore) ListRunsPage(_ context.Context, routeID string, limit, offset int) ([]store.RunRecord, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var result []store.RunRecord
	for _, r := range m.runs {
		if routeID == "" || r.RouteID == routeID {
			result = append(result, *r)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.After(result[j].CreatedAt) })
	return paginate(result, limit, offset), len(result), nil
}

// QueueDepth 返回投递队列深度快照（语义与 sqlstore 一致）：
// depth = pending+waiting 行数；oldestAgeSeconds = now - MIN(next_attempt_at)（负值按 0）。
func (m *MemStore) QueueDepth(_ context.Context) (int, int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	depth := 0
	var minNext time.Time
	for _, ob := range m.outbox {
		if ob.Status != core.OutboxStatusPending && ob.Status != core.OutboxStatusWaiting {
			continue
		}
		depth++
		if minNext.IsZero() || ob.NextAttemptAt.Before(minNext) {
			minNext = ob.NextAttemptAt
		}
	}
	if depth == 0 {
		return 0, 0, nil
	}
	age := int64(time.Since(minNext).Seconds())
	if age < 0 {
		return depth, 0, nil
	}
	return depth, age, nil
}

// ---------------------------------------------------------------------------
// 管理面：用户 / 会话 / API Key / 设置 / 插件市场源
// ---------------------------------------------------------------------------

// UpsertUser 创建或覆盖用户。
func (m *MemStore) UpsertUser(_ context.Context, u store.User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := u
	m.users[u.Username] = &cp
	return nil
}

// GetUser 按用户名取用户。
func (m *MemStore) GetUser(_ context.Context, username string) (*store.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[username]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *u
	return &cp, nil
}

// CreateSession 写入会话。
func (m *MemStore) CreateSession(_ context.Context, s store.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := s
	m.sessions[s.TokenHash] = &cp
	return nil
}

// GetSession 按 token 哈希查会话；过期视同不存在。
func (m *MemStore) GetSession(_ context.Context, tokenHash string) (*store.Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[tokenHash]
	if !ok || time.Now().After(s.ExpiresAt) {
		return nil, store.ErrNotFound
	}
	cp := *s
	return &cp, nil
}

// DeleteSession 删除会话。
func (m *MemStore) DeleteSession(_ context.Context, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, tokenHash)
	return nil
}

// CreateAPIKey 写入 API Key 记录。
func (m *MemStore) CreateAPIKey(_ context.Context, k store.APIKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.apiKeys[k.ID]; ok {
		return fmt.Errorf("%w: API key %s 已存在", store.ErrConflict, k.ID)
	}
	cp := k
	m.apiKeys[k.ID] = &cp
	return nil
}

// ListAPIKeys 列出全部 API Key（创建时间新→旧）。
func (m *MemStore) ListAPIKeys(_ context.Context) ([]store.APIKey, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]store.APIKey, 0, len(m.apiKeys))
	for _, k := range m.apiKeys {
		result = append(result, *k)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.After(result[j].CreatedAt) })
	return result, nil
}

// GetAPIKeyByHash 按密钥哈希查。
func (m *MemStore) GetAPIKeyByHash(_ context.Context, keyHash string) (*store.APIKey, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, k := range m.apiKeys {
		if k.KeyHash == keyHash {
			cp := *k
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

// RevokeAPIKey 吊销。
func (m *MemStore) RevokeAPIKey(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.apiKeys[id]
	if !ok {
		return store.ErrNotFound
	}
	k.Revoked = true
	return nil
}

// TouchAPIKey 记录最近使用时间。
func (m *MemStore) TouchAPIKey(_ context.Context, id string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if k, ok := m.apiKeys[id]; ok {
		k.LastUsedAt = &at
	}
	return nil
}

// GetSetting 取设置；缺失返回 (nil, nil)。
func (m *MemStore) GetSetting(_ context.Context, key string) (*store.Setting, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.settings[key]
	if !ok {
		return nil, nil
	}
	cp := *s
	return &cp, nil
}

// ListSettings 列出全部设置。
func (m *MemStore) ListSettings(_ context.Context) ([]store.Setting, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]store.Setting, 0, len(m.settings))
	for _, s := range m.settings {
		result = append(result, *s)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Key < result[j].Key })
	return result, nil
}

// SetSetting 写入/覆盖设置。
func (m *MemStore) SetSetting(_ context.Context, s store.Setting) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := s
	m.settings[s.Key] = &cp
	return nil
}

// CreatePluginSource 写入插件市场源。
func (m *MemStore) CreatePluginSource(_ context.Context, p store.PluginSource) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sources[p.ID]; ok {
		return fmt.Errorf("%w: 源 %s 已存在", store.ErrConflict, p.ID)
	}
	cp := p
	m.sources[p.ID] = &cp
	return nil
}

// ListPluginSources 列出全部源。
func (m *MemStore) ListPluginSources(_ context.Context) ([]store.PluginSource, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]store.PluginSource, 0, len(m.sources))
	for _, p := range m.sources {
		result = append(result, *p)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.After(result[j].CreatedAt) })
	return result, nil
}

// GetPluginSource 按 ID 取源。
func (m *MemStore) GetPluginSource(_ context.Context, id string) (*store.PluginSource, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.sources[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *p
	return &cp, nil
}

// UpdatePluginSource 整行覆盖。
func (m *MemStore) UpdatePluginSource(_ context.Context, p store.PluginSource) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sources[p.ID]; !ok {
		return store.ErrNotFound
	}
	cp := p
	m.sources[p.ID] = &cp
	return nil
}

// DeletePluginSource 删除源。
func (m *MemStore) DeletePluginSource(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sources[id]; !ok {
		return store.ErrNotFound
	}
	delete(m.sources, id)
	return nil
}

// ---------------------------------------------------------------------------
// 附件资产库（内容寻址）
// ---------------------------------------------------------------------------

// CreateAsset 写入资产元数据。同内容（sha256）重复写入返回已有条目与
// created=false（不新建行、不改名、不刷新创建时间）。
func (m *MemStore) CreateAsset(_ context.Context, a store.AssetRecord) (store.AssetRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 内容去重：同 sha256 返回原条目。
	if id, ok := m.assetsBySHA[a.SHA256]; ok {
		return *m.assets[id], false, nil
	}
	// ID 与既有不同内容冲突（理论不可达）→ ErrConflict。
	if old, ok := m.assets[a.ID]; ok && old.SHA256 != a.SHA256 {
		return store.AssetRecord{}, false, store.ErrConflict
	}
	cp := a
	m.assets[a.ID] = &cp
	m.assetsBySHA[a.SHA256] = a.ID
	return a, true, nil
}

// GetAsset 按 ID 取资产元数据。
func (m *MemStore) GetAsset(_ context.Context, id string) (*store.AssetRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.assets[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *a
	return &cp, nil
}

// GetAssetBySHA256 按内容指纹取资产元数据（上传去重用）。
func (m *MemStore) GetAssetBySHA256(_ context.Context, sha string) (*store.AssetRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	id, ok := m.assetsBySHA[sha]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *m.assets[id]
	return &cp, nil
}

// ListAssets 分页列资产（created_at 新→旧）。
func (m *MemStore) ListAssets(_ context.Context, limit, offset int) ([]store.AssetRecord, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]store.AssetRecord, 0, len(m.assets))
	for _, a := range m.assets {
		result = append(result, *a)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].CreatedAt.After(result[j].CreatedAt) })
	return paginate(result, limit, offset), len(result), nil
}

// DeleteAsset 删除资产元数据。
func (m *MemStore) DeleteAsset(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.assets[id]
	if !ok {
		return store.ErrNotFound
	}
	delete(m.assetsBySHA, a.SHA256)
	delete(m.assets, id)
	return nil
}
