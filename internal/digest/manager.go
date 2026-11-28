package digest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// Sender 把合并后的摘要消息发到同路由（engine.Enqueuer 实现该接口，
// 避免 digest → engine 的反向依赖）。摘要消息走原链路：入 outbox、at-least-once。
type Sender interface {
	SendDigest(ctx context.Context, out Outbound) (digestMsgID string, err error)
}

// Outbound 是合并后的摘要消息（经 Enqueuer 入队的领域形态）：
// payload={title, content: 摘要行, count}、variables.digest=true。
type Outbound struct {
	AppID          string
	RouteID        string
	Format         string
	Targets        []core.Target
	Priority       core.Priority
	Payload        map[string]any
	Variables      map[string]string
	IdempotencyKey string
}

// Options 是 Manager 的装配参数。
type Options struct {
	Store  store.Store
	Sender Sender
	Log    *slog.Logger
	// FlushInterval / OrphanInterval 覆盖缺省周期（测试注入小值）；
	// 0 = FlushInterval 读设置 digest_flush_interval_seconds（缺省 30s）、
	// OrphanInterval 缺省 60s。
	FlushInterval  time.Duration
	OrphanInterval time.Duration
	// Now 时钟注入（测试用）；nil = time.Now。
	Now func() time.Time
}

// Manager 管理 trailing digest 的进程内存桶与定时器，并提供重启兜底扫描。
//
// 内存桶只保存归组账（消息 ID + 摘要行），挂起消息本身在库里（waiting）；
// 进程重启丢桶后由 ScanOrphans 按 digest 元数据兜底合并。
type Manager struct {
	store   store.Store
	sender  Sender
	log     *slog.Logger
	flush   time.Duration
	orphan  time.Duration
	nowFunc func() time.Time

	mu      sync.Mutex
	buckets map[bucketKey]*bucket // 活跃桶（首条已放行，窗口未结束）
	due     []*bucket             // 已到期待冲刷桶（换代/重试暂存）
}

type bucketKey struct{ app, route, group string }

type bucket struct {
	key      bucketKey
	deadline time.Time
	window   time.Duration
	template string
	keyValue string
	format   string
	priority core.Priority
	targets  []core.Target
	held     []item
}

type item struct {
	msgID string
	line  string
	at    time.Time // 消息到达时刻（兜底扫描按时间序排摘要行）
}

// Item 是进入归组的一条消息（引擎在入队路径上递交）。
type Item struct {
	Config    Config
	AppID     string
	RouteID   string
	MessageID string
	CreatedAt time.Time
	Payload   map[string]any
	Variables map[string]string
	Priority  core.Priority
	Targets   []core.Target
	Format    string
}

// Decision 是归组决定：
//   - Suspend=false：窗口首条，照常入队投递（不延迟实时性）；
//   - Suspend=true：挂起不投递（调用方以 waiting 形态落库），窗口结束由
//     Manager 合并；Deadline 为窗口结束时刻（waiting 行 NextAttemptAt/元数据）。
type Decision struct {
	Suspend  bool
	KeyValue string
	Line     string
	Deadline time.Time
}

// NewManager 创建聚合摘要管理器。Run(ctx) 启动定时合并与兜底扫描循环。
func NewManager(opts Options) *Manager {
	m := &Manager{
		store:   opts.Store,
		sender:  opts.Sender,
		log:     opts.Log,
		flush:   opts.FlushInterval,
		orphan:  opts.OrphanInterval,
		nowFunc: opts.Now,
		buckets: make(map[bucketKey]*bucket),
	}
	if m.log == nil {
		m.log = slog.Default()
	}
	if m.orphan <= 0 {
		m.orphan = 60 * time.Second
	}
	return m
}

func (m *Manager) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc()
	}
	return time.Now()
}

// Accumulate 处理一条带 digest 配置的入队请求：同 (app, route, 分组键) 窗口内
// 首条放行（Deliver），后续挂起并记入内存桶。桶已到期未冲刷时旧桶移入待冲刷
// 队列、本条开新窗（成为新窗首条）。
func (m *Manager) Accumulate(_ context.Context, it Item) (Decision, error) {
	keyValue, err := it.Config.GroupKey(it.Payload, it.Variables, it.Priority, it.Targets, it.RouteID)
	if err != nil {
		return Decision{}, err
	}
	line := SummaryLine(it.Payload)
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()

	bk := bucketKey{it.AppID, it.RouteID, keyValue}
	b := m.buckets[bk]
	if b != nil && !now.Before(b.deadline) {
		// 桶已到期未冲刷：移入待冲刷队列（本轮 FlushDue 处理），本条开新窗。
		m.due = append(m.due, b)
		delete(m.buckets, bk)
		b = nil
	}
	if b == nil {
		b = &bucket{
			key: bk, deadline: now.Add(it.Config.Window), window: it.Config.Window,
			template: it.Config.Template, keyValue: keyValue, format: it.Format,
			priority: it.Priority, targets: it.Targets,
		}
		m.buckets[bk] = b
		return Decision{Suspend: false, KeyValue: keyValue, Line: line, Deadline: b.deadline}, nil
	}
	b.held = append(b.held, item{it.MessageID, line, it.CreatedAt})
	return Decision{Suspend: true, KeyValue: keyValue, Line: line, Deadline: b.deadline}, nil
}

// FlushDue 冲刷到期桶：挂起消息合并为一条摘要经 Sender 发出，原消息置
// suppressed（last_error="已并入摘要 <digest_msg_id>"）。返回合并的摘要消息数。
// 发送失败的桶保留待下轮重试（摘要消息幂等键防重发）。
func (m *Manager) FlushDue(ctx context.Context) (int, error) {
	now := m.now()

	m.mu.Lock()
	var work []*bucket
	for bk, b := range m.buckets {
		if !now.Before(b.deadline) {
			work = append(work, b)
			delete(m.buckets, bk)
		}
	}
	work = append(work, m.due...)
	m.due = nil
	m.mu.Unlock()

	// 确定性冲刷顺序：按（到期时刻, app, route, 分组键）排序——摘要消息的产出
	// 顺序可复现（map 迭代序随机曾导致顺序不可预测、测试按序断言偶挂）。
	sort.SliceStable(work, func(i, j int) bool {
		if !work[i].deadline.Equal(work[j].deadline) {
			return work[i].deadline.Before(work[j].deadline)
		}
		if work[i].key.app != work[j].key.app {
			return work[i].key.app < work[j].key.app
		}
		if work[i].key.route != work[j].key.route {
			return work[i].key.route < work[j].key.route
		}
		return work[i].key.group < work[j].key.group
	})

	n := 0
	var firstErr error
	for _, b := range work {
		g := group{
			app: b.key.app, route: b.key.route, format: b.format, priority: b.priority,
			targets: b.targets, keyValue: b.keyValue, window: b.window,
			template: b.template, deadline: b.deadline,
		}
		// 回读校验：只合并仍在库且仍处挂起态的消息（防落库失败的幻影/重复合并）。
		for _, h := range b.held {
			d, err := m.store.GetMessage(ctx, h.msgID)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					m.log.Warn("digest 挂起消息缺失，跳过", "message", h.msgID)
					continue
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if d.Message.Status != StatusWaiting {
				continue
			}
			g.items = append(g.items, item{h.msgID, SummaryLine(d.Message.Payload), d.Message.CreatedAt})
		}
		if len(g.items) == 0 {
			continue
		}
		if _, err := m.mergeGroup(ctx, g, now); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			// 保留待下轮重试。
			m.mu.Lock()
			m.due = append(m.due, b)
			m.mu.Unlock()
			continue
		}
		n++
	}
	return n, firstErr
}

// ScanOrphans 兜底扫描（默认每 60s）：处理 waiting 且 digest 元数据超窗的挂起
// 消息 —— 进程重启丢失内存桶后的恢复路径。选择**直接合并**（与内存桶同一
// 语义，不放行单发）：同 (app, route, 分组键, 窗口结束时刻) 的超窗挂起消息
// 合并为一条摘要，原消息置 suppressed。返回合并的摘要消息数。
func (m *Manager) ScanOrphans(ctx context.Context) (int, error) {
	now := m.now()
	n := 0
	var firstErr error
	// 始终取第一页：合并后挂起消息离开 waiting 集合，避免翻页跳空。
	for iter := 0; iter < 50; iter++ {
		msgs, err := m.store.ListMessages(ctx, store.MessageFilter{Status: StatusWaiting, Limit: 200})
		if err != nil {
			return n, fmt.Errorf("扫描 waiting 消息: %w", err)
		}
		groups := map[orphanKey]*group{}
		var order []orphanKey
		batch := 0
		for i := range msgs {
			msg := msgs[i]
			deadlineMs, ok := parseDeadline(msg.Metadata)
			if !ok {
				continue // 非 digest 挂起（或元数据损坏）：不归本兜底管
			}
			if deadlineMs > now.UnixMilli() {
				continue // 未超窗：窗口未结束，交给内存桶/下轮扫描
			}
			deadline := time.UnixMilli(deadlineMs)
			key := orphanKey{msg.AppID, msg.RouteID, msg.Metadata[MetaKey], deadlineMs}
			g, ok := groups[key]
			if !ok {
				g = &group{
					app: msg.AppID, route: msg.RouteID, format: msg.Format,
					priority: msg.Priority, targets: msg.Targets,
					keyValue: msg.Metadata[MetaKey], deadline: deadline,
					template: msg.Metadata[MetaTemplate],
				}
				if w, werr := time.ParseDuration(msg.Metadata[MetaWindow]); werr == nil {
					g.window = w
				}
				groups[key] = g
				order = append(order, key)
			}
			g.items = append(g.items, item{msg.ID, SummaryLine(msg.Payload), msg.CreatedAt})
			batch++
		}
		if batch == 0 {
			return n, firstErr
		}
		for _, k := range order {
			g := groups[k]
			// 摘要行按到达时间序（同刻按 ID），保证合并内容确定性。
			sort.SliceStable(g.items, func(i, j int) bool {
				if g.items[i].at.Equal(g.items[j].at) {
					return g.items[i].msgID < g.items[j].msgID
				}
				return g.items[i].at.Before(g.items[j].at)
			})
			if _, err := m.mergeGroup(ctx, *g, now); err != nil {
				m.log.Warn("兜底合并摘要失败，留待下轮", "route", g.route, "group", g.keyValue, "err", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			n++
		}
	}
	return n, firstErr
}

type orphanKey struct {
	app, route, group string
	deadlineMs        int64
}

// parseDeadline 解析挂起消息的窗口结束时刻（Unix 毫秒）。
func parseDeadline(meta map[string]string) (int64, bool) {
	if meta == nil {
		return 0, false
	}
	v, ok := meta[MetaDeadline]
	if !ok || v == "" {
		return 0, false
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false
	}
	return ms, true
}

// group 是一批待合并的挂起消息。
type group struct {
	app, route, format, keyValue string
	priority                     core.Priority
	targets                      []core.Target
	window                       time.Duration
	template                     string
	deadline                     time.Time
	items                        []item
}

// mergeGroup 把组合并为一条摘要消息经 Sender 发出，随后把原消息置 suppressed
// （last_error="已并入摘要 <digest_msg_id>"）。摘要消息带幂等键：部分失败重试
// 不会重复发出。
func (m *Manager) mergeGroup(ctx context.Context, g group, now time.Time) (string, error) {
	if len(g.items) == 0 {
		return "", nil
	}
	lines := make([]string, len(g.items))
	for i, it := range g.items {
		lines[i] = it.line
	}
	data := map[string]any{
		"key":     g.keyValue,
		"count":   len(g.items),
		"summary": strings.Join(lines, SummaryJoin),
		"lines":   lines,
		"route":   g.route,
		"window":  g.window.String(),
	}
	title, err := render(g.template, data)
	if err != nil {
		// 模板运行期失败兜底：回退内置文案（元数据被手工改坏时仍能发出摘要）。
		m.log.Warn("digest 模板渲染失败，回退内置文案", "err", err)
		title, _ = render("", data)
	}

	out := Outbound{
		AppID:          g.app,
		RouteID:        g.route,
		Format:         g.format,
		Targets:        g.targets,
		Priority:       g.priority,
		IdempotencyKey: IdempotencyKey(g.app, g.route, g.keyValue, g.deadline),
		Payload: map[string]any{
			"title":   title,
			"content": strings.Join(lines, "\n"),
			"count":   len(g.items),
		},
		Variables: map[string]string{VariableDigest: "true"},
	}
	id, err := m.sender.SendDigest(ctx, out)
	if err != nil {
		return "", fmt.Errorf("发送摘要消息: %w", err)
	}

	note := MergedNote(id)
	var firstErr error
	for _, it := range g.items {
		if _, err := m.store.SuppressForDigest(ctx, it.msgID, note, now); err != nil {
			m.log.Warn("标记原消息 suppressed 失败（幂等可重试）", "message", it.msgID, "err", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return id, firstErr
}

// Run 启动定时合并与兜底扫描循环（goroutine 里调用），ctx 取消退出：
//   - 每 flush 周期（设置 digest_flush_interval_seconds，缺省 30s，热读）
//     冲刷到期内存桶；
//   - 每 orphan 周期（缺省 60s）兜底扫描 waiting 超窗挂起消息。
func (m *Manager) Run(ctx context.Context) {
	flushEvery := m.flush
	if flushEvery <= 0 {
		flushEvery = EffectiveFlushInterval(ctx, m.store)
	}
	flushT := time.NewTicker(flushEvery)
	orphanT := time.NewTicker(m.orphan)
	defer flushT.Stop()
	defer orphanT.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-flushT.C:
			// 设置热更：每轮重读周期，变化即调整定时器。
			if m.flush <= 0 {
				if iv := EffectiveFlushInterval(ctx, m.store); iv != flushEvery {
					flushEvery = iv
					flushT.Reset(iv)
				}
			}
			if _, err := m.FlushDue(ctx); err != nil {
				m.log.Warn("digest 合并失败，留待下轮", "err", err)
			}
		case <-orphanT.C:
			if _, err := m.ScanOrphans(ctx); err != nil {
				m.log.Warn("digest 兜底扫描失败", "err", err)
			}
		}
	}
}
