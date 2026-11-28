// Package flow 实现 Pipeline DSL 执行器（M4a：工作流引擎，docs/specs/pipeline-dsl.md）。
//
// 能力：
//   - Validate：静态结构校验（不查库）；
//   - StartRun / Runner.Run / Runner.Execute：可断点续跑的运行执行
//     （节点输出与状态全持久化，delay/send-await 跨重启等待）；
//   - DryRun：内存模拟执行，产出每节点预览（不落库、不真实投递）。
//
// 执行语义（要点，详见汇报）：
//   - 节点在全部前驱终态后判定：任一入边激活则执行，否则 skipped（跳过传播）；
//   - condition/switch 按出边标签放行分支；loop 按 with.body 串行迭代并按迭代落记录；
//   - delay/wait-until/send-await 使运行挂起（run=waiting + WakeAt），由 ClaimRuns 到期唤醒续跑；
//   - 节点失败且无 error 边 → 运行失败；有 error 边 → 沿 error 分支兜底。
package flow

import (
	"encoding/json"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
)

// Input 是一次运行的触发输入。
type Input struct {
	Payload   map[string]any
	Variables map[string]string
	// Params 是显式控制参数：覆盖同名 payload 派生值，再由 spec.params 默认值补缺。
	Params   map[string]any
	Targets  []core.Target
	Priority string
}

// M4a 已实现的节点类型白名单。
const (
	TypeCondition    = "condition"
	TypeSwitch       = "switch"
	TypeLoop         = "loop"
	TypeBreak        = "break"
	TypeTransform    = "transform"
	TypeTemplate     = "template"
	TypeScript       = "script"
	TypeDelay        = "delay"
	TypeWaitUntil    = "wait-until"
	TypeSend         = "send"
	TypeFanout       = "fanout"
	TypeMerge        = "merge"
	TypeErrorHandler = "error-handler"
)

// 缺省护栏（DSL §5：缺省由引擎配置，DSL 只能收紧不能放宽）。
const (
	defaultMaxIterations = 100
	defaultDeadline      = 10 * time.Minute
	defaultMaxAttempts   = 5
	defaultPoll          = 200 * time.Millisecond

	// runLease 是运行租约时长（多实例互斥，语义同 outbox 认领）。
	runLease = 2 * time.Minute
	// renewEvery 是长执行中的续租间隔。
	renewEvery = 30 * time.Second
	// awaitPoll 是 send await 等待节点的轮询唤醒间隔。
	awaitPoll = 2 * time.Second
	// outputPreviewLimit 是 DryRun 输出预览的最大字节数。
	outputPreviewLimit = 512
	// claimBatch 是 Run 每轮认领的运行数上限。
	claimBatch = 8
)

// Preview 是 DryRun 的结果：每节点一条虚拟推演预览（顺序同 spec.Nodes）。
type Preview struct {
	Nodes []NodePreview `json:"nodes"`
}

// NodePreview 是单节点的虚拟推演结果（snake_case 与前端契约一致）。
type NodePreview struct {
	ID            string   `json:"id"`
	Type          string   `json:"type"`
	Status        string   `json:"status"`
	OutputPreview string   `json:"output_preview,omitempty"` // 截断到 512 字节的输出预览
	Error         string   `json:"error,omitempty"`
	WouldSend     []string `json:"would_send,omitempty"` // send 节点：将投递的渠道 ID
	// Simulated 标记该节点的结果是干跑注入的模拟结果："fail" | "success"；
	// 为空表示按真实逻辑推演（前端据此显示「模拟」徽标）。
	Simulated string `json:"simulated,omitempty"`
}

// NodeOverride 是干跑时对单个节点的模拟结果注入（不执行节点真实逻辑）：
//   - Mode="fail"：节点直接失败（Error 为失败原因，缺省给默认文案），
//     用于验证 error 边 / 兜底分支是否按预期接线；
//   - Mode="success"：节点直接成功，Output 为模拟输出（JSON，可省略：
//     condition 缺省 {"result":true}、switch 缺省 {"value":""}、其余
//     {"mock":true}）；send 节点成功时仍登记 WouldSend（按 with.channel）。
//
// 注入只影响干跑，不改变工作流定义；Mode 大小写不敏感。
type NodeOverride struct {
	Mode   string          `json:"mode"`
	Error  string          `json:"error,omitempty"`
	Output json.RawMessage `json:"output,omitempty"`
}

// DryRunOptions 是 DryRunWith 的入参：触发输入 + 可选的节点模拟结果。
type DryRunOptions struct {
	Input     Input
	Overrides map[string]NodeOverride // nodeID → 模拟结果；为空即纯推演
}

// —— 各节点 with 字段形状（DSL §3）——

type conditionWith struct {
	Expr string `json:"expr"`
}

type switchWith struct {
	Expr string `json:"expr"`
}

type transformWith struct {
	Expr string `json:"expr"`
}

type templateWith struct {
	Template string `json:"template"`
}

// scriptWith 是 script 节点的 with 形状（DSL §3「script 节点」）。
// Source 为 JS 函数体（可 return），TimeoutMs 为单次执行超时：
// 0=取缺省 2s；合法区间 0..30s；可被 limits.maxScriptMs 进一步收紧。
//
// Apply 为 true 时启用「应用到消息」语义：返回值含 payload / variables 键则
// 应用为**消息上下文**（后续节点表达式/脚本绑定与 send 出站内容都用新值，
// 消息记录同步更新——历史"所见即所发"）；缺省 false = 纯计算（返回值原样
// 落节点输出，防用户真有叫 payload 的业务字段被误吞）。
type scriptWith struct {
	Source    string `json:"source"`
	TimeoutMs int    `json:"timeout_ms"`
	Apply     bool   `json:"apply"`
}

type delayWith struct {
	Duration string `json:"duration"`
}

// waitUntilWith 是 wait-until 节点的 with 形状（DSL §3「wait-until 节点」）。
// At / Daily / Expr 三选一必填：
//   - At：绝对时刻字面量——"2026-12-01 09:00:00"（按 Timezone 解析，缺省系统
//     时区）或 RFC3339 "2026-12-01T09:00:00+08:00"（带偏移则偏移优先于 Timezone）；
//   - Daily："HH:MM"，取下一个该时刻（今天未到 → 今天；已过今天 → 明天）；
//   - Expr：表达式求值为时刻（env 同表达式环境）——字符串按 At 的两种格式解析，
//     数字按 unix 秒（小数截断）。运行期解析失败 = 节点失败（不挂起）。
//
// Timezone（IANA 名）是 Daily 与无偏移 At/Expr 字符串的解析时区，缺省系统时区。
type waitUntilWith struct {
	At       string `json:"at"`
	Daily    string `json:"daily"`
	Expr     string `json:"expr"`
	Timezone string `json:"timezone"`
}

type loopWith struct {
	// Over 与 Count 二选一：Over 求值列表逐项迭代；Count 按次数迭代
	// （item=0..N-1）。Count 可为数字字面量或求值为整数的表达式字符串。
	Over          string          `json:"over"`
	Count         json.RawMessage `json:"count"`
	As            string          `json:"as"`
	Body          []string        `json:"body"`
	MaxIterations int             `json:"maxIterations"`
}

type sendWith struct {
	Channel  string `json:"channel"`
	Target   string `json:"target"`
	Template string `json:"template"`
	Await    bool   `json:"await"`
}

// —— 触发器 config 字段形状（DSL §2「MQTT 触发器」）——

// MQTTTriggerConfig 是 trigger.type=="mqtt" 的 config 形状。
// password/username/topic 支持 ${ENV:NAME} 插值（解析不到 → 订阅失败并记日志，
// 见 trigger.go 的 parseMQTTTrigger）。
type MQTTTriggerConfig struct {
	Host     string `json:"host"`           // 必填：broker 地址
	Port     int    `json:"port,omitempty"` // 缺省 1883
	Topic    string `json:"topic"`          // 必填：订阅主题（可含通配符 +/${ENV:NAME} 插值）
	QoS      byte   `json:"qos,omitempty"`  // 0|1，缺省 0（QoS1=至少一次）
	ClientID string `json:"client_id,omitempty"`
	Username string `json:"username,omitempty"` // 支持 ${ENV:NAME} 插值
	Password string `json:"password,omitempty"` // 支持 ${ENV:NAME} 插值
	TLS      bool   `json:"tls,omitempty"`      // MQTT over TLS，缺省 false
}

// ScheduleTriggerConfig 是 trigger.type=="schedule" 的 config 形状
// （DSL §2「schedule 触发器」）。
type ScheduleTriggerConfig struct {
	// Cron 必填：5 段 cron 表达式（robfig/cron 标准解析，含 @every 等描述符）。
	Cron string `json:"cron"`
	// Timezone 是 cron 的求值时区（IANA 名，如 "Asia/Shanghai"），缺省系统时区。
	Timezone string `json:"timezone,omitempty"`
	// Input 是每次触发运行的 payload（JSON object；可空 = {}）。
	Input map[string]any `json:"input,omitempty"`
}
