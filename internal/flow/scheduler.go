// schedule 工作流触发器（DSL §2「schedule 触发器」）：
// cron 到点 → 启动工作流运行，"定时执行流程"成为 DSL 一等能力（真调度，不是摆设）。
//
// 语义要点：
//   - cron 5 段，robfig/cron 标准解析（含 @every/@hourly 等描述符）；
//     timezone 为 IANA 时区名，缺省系统时区；input 为每次运行的 payload（可空={}）；
//   - 每到点 = 一次运行：消息锚点同 MQTT 触发器（Enqueue(msg, nil) 建消息 +
//     StartRun 锚定 message_id），payload=input，variables 注入
//     schedule_fired_at（cron 计划触发时刻，RFC3339）；
//   - 错过不补跑：计时每次只排「当前时刻之后的下一个触发点」，进程重启 /
//     停机期间错过的触发点不补，只按 cron 计算下一次；
//   - Reconcile：计时增删与路由变更对齐（启动一次 + 周期，同 MQTT 订阅）；
//     运行中改 cron/timezone/input → 先撤旧计时再建新；
//   - 同一 cron 多路由 = 各自独立计时、运行各跑各的；
//   - panic 隔离：fire handler 内 recover，错误只记日志不影响计时。
package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	// 内嵌 IANA 时区库：保证 timezone 字段（如 "Asia/Shanghai"）在无系统 tzdata
	// 的环境（Windows）也能解析；系统自带 tzdata 时优先用系统库。
	_ "time/tzdata"

	"github.com/robfig/cron/v3"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// parseScheduleTrigger 把 trigger.config 解析为 schedule 计时参数（DSL §2）。
// cron 必填且可解析（5 段，robfig/cron 标准解析）；timezone 非法 → 错误；
// input 必须是 JSON object（可空/缺省 = {}）。
func parseScheduleTrigger(cfg json.RawMessage) (ScheduleTriggerConfig, error) {
	if len(cfg) == 0 {
		return ScheduleTriggerConfig{}, errors.New("schedule 触发器缺少 config")
	}
	var c ScheduleTriggerConfig
	if err := json.Unmarshal(cfg, &c); err != nil {
		return ScheduleTriggerConfig{}, fmt.Errorf("schedule 触发器 config 不是合法 JSON: %w", err)
	}
	if _, err := compileSchedule(c); err != nil {
		return ScheduleTriggerConfig{}, err
	}
	if c.Input == nil {
		c.Input = map[string]any{}
	}
	return c, nil
}

// compileSchedule 把 config 编译为 cron 计划（robfig/cron 标准解析：5 段 + 描述符）。
// timezone 生效方式：把求值时区挂到 SpecSchedule.Location（@every 等相对描述符
// 与时区无关，仅校验 timezone 合法性）。
func compileSchedule(c ScheduleTriggerConfig) (cron.Schedule, error) {
	if strings.TrimSpace(c.Cron) == "" {
		return nil, errors.New("schedule 触发器缺少 cron")
	}
	sched, err := cron.ParseStandard(c.Cron)
	if err != nil {
		return nil, fmt.Errorf("schedule 触发器 cron 无法解析: %w", err)
	}
	if c.Timezone != "" {
		loc, lerr := time.LoadLocation(c.Timezone)
		if lerr != nil {
			return nil, fmt.Errorf("schedule 触发器 timezone 非法: %w", lerr)
		}
		if ss, ok := sched.(*cron.SpecSchedule); ok {
			ss.Location = loc
		}
	}
	return sched, nil
}

// scheduleSig 是配置签名（变更检测用）：cron|timezone|input 的确定性拼接。
func scheduleSig(c ScheduleTriggerConfig) string {
	in, _ := json.Marshal(c.Input) // map 编码键序确定
	return c.Cron + "\x00" + c.Timezone + "\x00" + string(in)
}

// scheduleTriggerOf 返回路由期望的 schedule 计时配置。
// 非工作流 / 非 schedule 触发器 / 未启用 → (cfg, false, nil)；
// 工作流定义损坏或触发器配置非法（cron/timezone/input）→ 返回错误。
func scheduleTriggerOf(rt store.RouteRecord) (ScheduleTriggerConfig, bool, error) {
	if !rt.Enabled || len(rt.Workflow) == 0 {
		return ScheduleTriggerConfig{}, false, nil
	}
	var spec core.PipelineSpec
	if err := json.Unmarshal(rt.Workflow, &spec); err != nil {
		return ScheduleTriggerConfig{}, false, fmt.Errorf("工作流定义损坏: %w", err)
	}
	if spec.Trigger.Type != "schedule" {
		return ScheduleTriggerConfig{}, false, nil
	}
	cfg, err := parseScheduleTrigger(spec.Trigger.Config)
	if err != nil {
		return ScheduleTriggerConfig{}, false, err
	}
	return cfg, true, nil
}

// scheduleTimer 是一条已建立的 cron 计时（key: 路由 ID，同 triggerSub）。
type scheduleTimer struct {
	cfg     ScheduleTriggerConfig // 已解析；变更即先撤旧再建新
	sig     string                // 配置签名，无变化不动
	stop    chan struct{}
	once    sync.Once
	stopped atomic.Bool
}

// cancel 停止计时（幂等）。在途的 fire handler 不受影响（与 MQTT 取消订阅同语义）。
func (t *scheduleTimer) cancel() {
	t.once.Do(func() {
		t.stopped.Store(true)
		close(t.stop)
	})
}

// startSchedule 为一条 schedule 触发器建立 cron 计时。
//
// 计时 goroutine：算「当前时刻之后的下一个触发点」→ 睡到点 → 触发一次 → 重算。
// cron.Next 严格指向未来，所以停机/重启期间错过的触发点**不补跑**；
// 到点触发走独立 goroutine（panic 隔离 + 时限），慢存储不阻塞后续触发。
// ctx 决定计时生命周期（请传应用主 ctx）；返回的 timer 可先撤旧再建新。
func (m *TriggerManager) startSchedule(ctx context.Context, routeID string, cfg ScheduleTriggerConfig) *scheduleTimer {
	sched, err := compileSchedule(cfg)
	if err != nil {
		// Reconcile 已校验过，这里只兜底：不建计时。
		m.log.Error("schedule 触发器编译失败", "route", routeID, "cron", cfg.Cron, "err", err)
		return &scheduleTimer{cfg: cfg, sig: scheduleSig(cfg), stop: make(chan struct{})}
	}
	tm := &scheduleTimer{cfg: cfg, sig: scheduleSig(cfg), stop: make(chan struct{})}
	go func() {
		for {
			now := time.Now()
			next := sched.Next(now)
			if next.IsZero() {
				m.log.Warn("schedule 触发器 cron 不会再触发", "route", routeID, "cron", cfg.Cron)
				return
			}
			timer := time.NewTimer(next.Sub(now))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-tm.stop:
				timer.Stop()
				return
			case <-timer.C:
			}
			firedAt := next
			input := cfg.Input
			go m.onScheduleFire(routeID, firedAt, input)
		}
	}()
	return tm
}

// onScheduleFire 处理一次 cron 到点：创建消息锚点 + 启动工作流运行
// （每到点 = 一次运行，锚点语义同 MQTT 触发器 onMessage）。
// payload=config.input（空={}）；variables 注入 schedule_fired_at（计划触发时刻 RFC3339）。
// panic 隔离：recover 后只记日志，不影响计时。
func (m *TriggerManager) onScheduleFire(routeID string, firedAt time.Time, input map[string]any) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("schedule 触发器处理到点异常（已隔离，不影响计时）",
				"route", routeID, "cron_fired_at", firedAt.Format(time.RFC3339), "panic", r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), triggerMsgTimeout)
	defer cancel()

	// 触发时读取路由最新 DSL 快照（与 notify 入队同语义；计时只对齐触发配置）。
	rt, err := m.st.GetRoute(ctx, routeID)
	if err != nil {
		m.log.Error("schedule 触发器读取路由失败，丢弃本次触发", "route", routeID, "err", err)
		return
	}
	if !rt.Enabled {
		m.log.Warn("schedule 触发器：路由已禁用，丢弃本次触发", "route", routeID)
		return
	}
	var spec core.PipelineSpec
	if err := json.Unmarshal(rt.Workflow, &spec); err != nil {
		m.log.Error("schedule 触发器：路由工作流定义损坏，丢弃本次触发", "route", routeID, "err", err)
		return
	}

	payload := input
	if payload == nil {
		payload = map[string]any{}
	}
	vars := map[string]string{"schedule_fired_at": firedAt.Format(time.RFC3339)}

	// 消息锚点：与 MQTT 触发器同款（Enqueue(msg, nil) → StartRun 锚定 message_id）。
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
		m.log.Error("schedule 触发器创建消息锚点失败", "route", routeID, "err", err)
		return
	}
	run, err := StartRun(ctx, m.st, routeID, res.MessageID, spec, Input{Payload: payload, Variables: vars})
	if err != nil {
		m.log.Error("schedule 触发器启动运行失败", "route", routeID, "message", res.MessageID, "err", err)
		return
	}
	m.log.Info("schedule 触发器已启动运行", "route", routeID, "message", res.MessageID, "run", run.ID,
		"schedule_fired_at", vars["schedule_fired_at"])
}
