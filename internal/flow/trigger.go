// 工作流触发器（DSL §2）：把触发事件对齐为「启动工作流运行」。
// 本文件是 MQTT 触发器（收到订阅消息 → 执行后续流程）与 TriggerManager 主体；
// schedule 触发器（cron 到点 → 执行）见 scheduler.go，由同一 TriggerManager 的
// Reconcile/Shutdown 统一纳管。
//
// MQTT 语义要点：
//   - 每条消息 = 一次运行；为每次触发创建消息锚点（store.Enqueue(msg, nil) 同款，
//     再 StartRun 锚定 message_id），与 notify 工作流路径一致（回调/历史可查）；
//   - payload 映射：JSON object → 直接作 Input.Payload；JSON array/标量 → {"value": 解析值}；
//     非法 JSON → {"text": 原文}（解析失败不算错误）；variables 附带
//     mqtt_topic/mqtt_qos/mqtt_retain；
//   - QoS1 至少一次：重复消息不自动去重（与 notify 幂等键同理，业务自管）；
//   - 多实例：同一 topic 多实例订阅 = 负载竞争消费（QoS1 语义）；
//     同实例多路由同 topic = 各自独立订阅、运行各跑各的；
//   - ${ENV:NAME} 插值（password/username/topic）：解析不到 → 订阅失败并记日志；
//   - Reconcile：订阅增删与路由变更对齐（启动一次 + 每 60s 周期，管理面改路由自动生效）；
//   - panic 隔离：handler 内 recover，错误只记日志不影响订阅。
package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/mqtt"
	"github.com/hi-mr-wind/herald/internal/store"
)

const (
	// triggerMsgTimeout 是单条触发消息落库（消息锚点 + 运行）的处理时限。
	triggerMsgTimeout = 30 * time.Second
	// DefaultTriggerReconcilePeriod 是 Reconcile 周期（管理面改路由后的生效上限）。
	DefaultTriggerReconcilePeriod = 60 * time.Second
)

// envRef 匹配 ${ENV:NAME} 插值形式（DSL §2）。
var envRef = regexp.MustCompile(`\$\{ENV:([A-Za-z_][A-Za-z0-9_]*)\}`)

// resolveEnvRefs 把 s 中的 ${ENV:NAME} 全部替换为环境变量值。
// 任一变量未设置或为空 → 返回错误（调用方按订阅失败记日志）。
func resolveEnvRefs(field, s string) (string, error) {
	var err error
	out := envRef.ReplaceAllStringFunc(s, func(match string) string {
		name := envRef.FindStringSubmatch(match)[1]
		v, ok := os.LookupEnv(name)
		if !ok || v == "" {
			err = errors.Join(err, fmt.Errorf("字段 %s: 环境变量 %s 未设置或为空", field, name))
			return ""
		}
		return v
	})
	if err != nil {
		return "", err
	}
	return out, nil
}

// parseMQTTTrigger 把 trigger.config 解析为已插值的订阅参数（DSL §2）。
// host/topic 必填；port 缺省 1883；qos 缺省 0（仅 0|1）；
// password/username/topic 做 ${ENV:NAME} 插值，解析不到返回错误（订阅失败并记日志）。
func parseMQTTTrigger(cfg json.RawMessage) (mqtt.SubscribeOpts, error) {
	if len(cfg) == 0 {
		return mqtt.SubscribeOpts{}, errors.New("mqtt 触发器缺少 config")
	}
	var c MQTTTriggerConfig
	if err := json.Unmarshal(cfg, &c); err != nil {
		return mqtt.SubscribeOpts{}, fmt.Errorf("mqtt 触发器 config 不是合法 JSON: %w", err)
	}
	if c.Host == "" {
		return mqtt.SubscribeOpts{}, errors.New("mqtt 触发器缺少 host")
	}
	if c.Port == 0 {
		c.Port = 1883
	}
	if c.Port < 0 || c.Port > 65535 {
		return mqtt.SubscribeOpts{}, fmt.Errorf("mqtt 触发器 port %d 非法（1-65535）", c.Port)
	}
	if c.QoS > 1 {
		return mqtt.SubscribeOpts{}, fmt.Errorf("mqtt 触发器 qos %d 非法（仅 0|1）", c.QoS)
	}
	var err error
	if c.Topic, err = resolveEnvRefs("topic", c.Topic); err != nil {
		return mqtt.SubscribeOpts{}, err
	}
	if c.Topic == "" {
		return mqtt.SubscribeOpts{}, errors.New("mqtt 触发器缺少 topic")
	}
	if c.Username, err = resolveEnvRefs("username", c.Username); err != nil {
		return mqtt.SubscribeOpts{}, err
	}
	if c.Password, err = resolveEnvRefs("password", c.Password); err != nil {
		return mqtt.SubscribeOpts{}, err
	}
	return mqtt.SubscribeOpts{
		Host:     c.Host,
		Port:     c.Port,
		ClientID: c.ClientID,
		Username: c.Username,
		Password: c.Password,
		TLS:      c.TLS,
		Topic:    c.Topic,
		QoS:      c.QoS,
	}, nil
}

// mapTriggerPayload 映射 MQTT payload 到运行输入（DSL §2「MQTT 触发器」）：
// JSON object → 直接作 payload；JSON array/标量 → {"value": 解析值}；
// 非法 JSON → {"text": 原文}。JSON 解析失败不算错误，按 text 入。
func mapTriggerPayload(raw string) map[string]any {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return map[string]any{"text": raw}
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{"value": v}
}

// triggerVars 是触发消息注入的变量（DSL §2）。
func triggerVars(msg mqtt.Message) map[string]string {
	return map[string]string{
		"mqtt_topic":  msg.Topic,
		"mqtt_qos":    strconv.Itoa(int(msg.QoS)),
		"mqtt_retain": strconv.FormatBool(msg.Retain),
	}
}

// triggerSub 是一条已建立的订阅（key: 路由 ID）。
type triggerSub struct {
	cancel func()
	opts   mqtt.SubscribeOpts // 已插值；变更即重建订阅
}

// TriggerManager 把「触发事件」对齐为「启动工作流运行」：
//   - MQTT：收到订阅消息 → 运行（见 onMessage）；
//   - schedule：cron 到点 → 运行（见 scheduler.go / onScheduleFire）。
//
// 启动时 Reconcile + 每 60s 周期 Reconcile（DefaultTriggerReconcilePeriod）：
// 扫描全部路由的 workflow，对 trigger.type=="mqtt" 的建立/更新订阅、
// 对 trigger.type=="schedule" 的建立/更新 cron 计时，
// 增删与路由变更对齐（删除/禁用/改走其他触发 → 取消）。
type TriggerManager struct {
	st     store.Store
	client mqtt.Client
	log    *slog.Logger

	mu     sync.Mutex
	subs   map[string]*triggerSub
	scheds map[string]*scheduleTimer
}

// NewTriggerManager 组装触发器管理器。log 为 nil 时用 slog.Default()。
func NewTriggerManager(st store.Store, client mqtt.Client, log *slog.Logger) *TriggerManager {
	if log == nil {
		log = slog.Default()
	}
	return &TriggerManager{
		st: st, client: client, log: log,
		subs:   map[string]*triggerSub{},
		scheds: map[string]*scheduleTimer{},
	}
}

// mqttTriggerOf 返回路由期望的 MQTT 订阅参数。
// 非工作流 / 非 mqtt 触发器 / 未启用 → (opts, false, nil)；
// 工作流定义损坏或触发器配置非法（含 ${ENV:NAME} 解析失败）→ 返回错误。
func mqttTriggerOf(rt store.RouteRecord) (mqtt.SubscribeOpts, bool, error) {
	if !rt.Enabled || len(rt.Workflow) == 0 {
		return mqtt.SubscribeOpts{}, false, nil
	}
	var spec core.PipelineSpec
	if err := json.Unmarshal(rt.Workflow, &spec); err != nil {
		return mqtt.SubscribeOpts{}, false, fmt.Errorf("工作流定义损坏: %w", err)
	}
	if spec.Trigger.Type != "mqtt" {
		return mqtt.SubscribeOpts{}, false, nil
	}
	opts, err := parseMQTTTrigger(spec.Trigger.Config)
	if err != nil {
		return mqtt.SubscribeOpts{}, false, err
	}
	return opts, true, nil
}

// Reconcile 扫描全部路由并对齐订阅与 cron 计时：
//   - 新增（trigger.type=="mqtt"）→ Subscribe；（trigger.type=="schedule"）→ 建计时；
//   - 配置变更 → 取消旧订阅/旧计时、建立新的（schedule 先撤旧再建新）；
//   - 路由删除/禁用/改走其他触发 → 取消订阅/计时；
//   - 无变化 → 不动。
//
// 同 topic 多路由 = 各自独立订阅、运行各跑各的；同一 cron 多路由 = 各自独立计时。
// 单路由配置失败只记日志并聚合进返回错误，不影响其他路由。
// ctx 决定订阅/计时生命周期（请传应用主 ctx）。
func (m *TriggerManager) Reconcile(ctx context.Context) error {
	routes, err := m.st.ListRoutes(ctx)
	if err != nil {
		return fmt.Errorf("trigger: 列出路由失败: %w", err)
	}
	desired := make(map[string]mqtt.SubscribeOpts, len(routes))
	scheds := make(map[string]ScheduleTriggerConfig, len(routes))
	var errs []error
	for _, rt := range routes {
		opts, want, terr := mqttTriggerOf(rt)
		if terr != nil {
			errs = append(errs, fmt.Errorf("路由 %s: %w", rt.ID, terr))
			m.log.Error("mqtt 触发器配置非法，跳过订阅", "route", rt.ID, "err", terr)
			continue
		}
		if want {
			desired[rt.ID] = opts
		}
		cfg, swant, serr := scheduleTriggerOf(rt)
		if serr != nil {
			errs = append(errs, fmt.Errorf("路由 %s: %w", rt.ID, serr))
			m.log.Error("schedule 触发器配置非法，跳过计时", "route", rt.ID, "err", serr)
			continue
		}
		if swant {
			scheds[rt.ID] = cfg
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// 删除：已订阅/计时但不再期望（路由删除/禁用/改走其他触发）。
	for id, sub := range m.subs {
		if _, ok := desired[id]; !ok {
			sub.cancel()
			delete(m.subs, id)
			m.log.Info("mqtt 触发器订阅已取消", "route", id)
		}
	}
	for id, tm := range m.scheds {
		if _, ok := scheds[id]; !ok {
			tm.cancel()
			delete(m.scheds, id)
			m.log.Info("schedule 触发器计时已取消", "route", id)
		}
	}

	// 建立/更新（按路由 ID 排序，行为确定）。
	ids := make([]string, 0, len(desired))
	for id := range desired {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		opts := desired[id]
		if sub, ok := m.subs[id]; ok {
			if sub.opts == opts {
				continue // 无变化
			}
			sub.cancel()
			delete(m.subs, id)
			m.log.Info("mqtt 触发器订阅重建（配置变更）", "route", id, "topic", opts.Topic)
		}
		routeID := id
		cancel, serr := m.client.Subscribe(ctx, opts, func(msg mqtt.Message) {
			m.onMessage(routeID, msg)
		})
		if serr != nil {
			errs = append(errs, fmt.Errorf("路由 %s 订阅 %q 失败: %w", id, opts.Topic, serr))
			m.log.Error("mqtt 触发器订阅失败", "route", id, "topic", opts.Topic, "err", serr)
			continue
		}
		m.subs[id] = &triggerSub{cancel: cancel, opts: opts}
		m.log.Info("mqtt 触发器订阅已建立", "route", id, "topic", opts.Topic,
			"qos", opts.QoS, "host", opts.Host, "port", opts.Port)
	}

	sids := make([]string, 0, len(scheds))
	for id := range scheds {
		sids = append(sids, id)
	}
	sort.Strings(sids)
	for _, id := range sids {
		cfg := scheds[id]
		sig := scheduleSig(cfg)
		if tm, ok := m.scheds[id]; ok {
			if tm.sig == sig {
				continue // 无变化
			}
			tm.cancel() // 先撤旧
			delete(m.scheds, id)
			m.log.Info("schedule 触发器计时重建（配置变更）", "route", id, "cron", cfg.Cron)
		}
		m.scheds[id] = m.startSchedule(ctx, id, cfg)
		m.log.Info("schedule 触发器计时已建立", "route", id, "cron", cfg.Cron,
			"timezone", cfg.Timezone, "input_keys", len(cfg.Input))
	}
	return errors.Join(errs...)
}

// onMessage 处理一条订阅消息：创建消息锚点 + 启动工作流运行（每条消息 = 一次运行）。
// panic 隔离：recover 后只记日志，不影响订阅（在 mqtt 客户端回调内调用）。
func (m *TriggerManager) onMessage(routeID string, msg mqtt.Message) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("mqtt 触发器处理消息异常（已隔离，不影响订阅）",
				"route", routeID, "topic", msg.Topic, "panic", r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), triggerMsgTimeout)
	defer cancel()

	// 触发时读取路由最新 DSL 快照（与 notify 入队同语义；订阅只对齐触发配置）。
	rt, err := m.st.GetRoute(ctx, routeID)
	if err != nil {
		m.log.Error("mqtt 触发器读取路由失败，丢弃消息", "route", routeID, "topic", msg.Topic, "err", err)
		return
	}
	if !rt.Enabled {
		m.log.Warn("mqtt 触发器：路由已禁用，丢弃消息", "route", routeID, "topic", msg.Topic)
		return
	}
	var spec core.PipelineSpec
	if err := json.Unmarshal(rt.Workflow, &spec); err != nil {
		m.log.Error("mqtt 触发器：路由工作流定义损坏，丢弃消息", "route", routeID, "err", err)
		return
	}

	payload := mapTriggerPayload(msg.Payload)
	vars := triggerVars(msg)

	// 消息锚点：与 notify 工作流路径同款（Enqueue(msg, nil) → StartRun 锚定 message_id，
	// 回调/历史可查）。触发消息无幂等键——QoS1 重复投递不自动去重（业务自管）。
	now := time.Now()
	anchor := store.MessageRecord{
		ID:        core.NewID("msg"),
		AppID:     "_",
		RouteID:   routeID,
		Format:    "text",
		Payload:   payload,
		Variables: vars,
		Priority:  core.PriorityNormal,
		Status:    core.MessageStatusQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
	res, err := m.st.Enqueue(ctx, anchor, nil)
	if err != nil {
		m.log.Error("mqtt 触发器创建消息锚点失败", "route", routeID, "topic", msg.Topic, "err", err)
		return
	}
	run, err := StartRun(ctx, m.st, routeID, res.MessageID, spec, Input{Payload: payload, Variables: vars})
	if err != nil {
		m.log.Error("mqtt 触发器启动运行失败", "route", routeID, "message", res.MessageID, "err", err)
		return
	}
	m.log.Info("mqtt 触发器已启动运行", "route", routeID, "message", res.MessageID, "run", run.ID,
		"topic", msg.Topic, "qos", msg.QoS, "retain", msg.Retain)
}

// Shutdown 取消全部订阅与 cron 计时（幂等）。
// 连接生命周期由 mqtt.Client 的持有方管理。
func (m *TriggerManager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, sub := range m.subs {
		sub.cancel()
		delete(m.subs, id)
	}
	for id, tm := range m.scheds {
		tm.cancel()
		delete(m.scheds, id)
	}
	m.log.Info("mqtt 触发器已全部取消订阅，schedule 计时已全部停止")
	return nil
}
