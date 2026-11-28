// Package core 定义 herald 的领域模型：消息信封、接收方与投递结果。
// 详见 docs/architecture.md 的概念模型。
package core

import "time"

// Priority 消息优先级。策略引擎可按优先级选择不同路由分支。
type Priority string

const (
	PriorityLow    Priority = "low"
	PriorityNormal Priority = "normal"
	PriorityHigh   Priority = "high"
	PriorityUrgent Priority = "urgent"
)

// Target 是接收方，与渠道无关。
// 渠道实例（Channel）可配置默认 Target，消息级 Target 可覆盖。
type Target struct {
	// Kind: user | phone | email | chat_id | group | raw
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Attachment 是消息附件引用 —— 只传引用不传二进制（docs/message-format.md §3）。
// 渠道渲染时按能力降级：图片内嵌/链接罗列/提纯忽略。
type Attachment struct {
	// Type: image | audio | video | file | link
	Type string `json:"type"`
	URL  string `json:"url"`
	Name string `json:"name,omitempty"`
	MIME string `json:"mime,omitempty"`
	Size int64  `json:"size,omitempty"`
}

// Message 是通知信封。Payload 保持结构化，渲染在模板/Provider 层完成。
type Message struct {
	ID             string            `json:"id"`
	AppID          string            `json:"app_id,omitempty"` // 幂等键作用域（缺省单应用）
	RouteID        string            `json:"route_id"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	Format         string            `json:"format,omitempty"` // text|markdown|card|custom，驱动渠道能力匹配
	Targets        []Target          `json:"targets,omitempty"`
	Payload        map[string]any    `json:"payload"`
	Variables      map[string]string `json:"variables,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"` // 追踪/计费/来源标签，不进业务渲染
	Attachments    []Attachment      `json:"attachments,omitempty"`
	Priority       Priority          `json:"priority,omitempty"`
	TTL            time.Duration     `json:"ttl,omitempty"`
	ScheduleAt     *time.Time        `json:"schedule_at,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
}

// SendResult 是 Provider 单次发送的结果。
// 重试决策属于引擎：Provider 只通过 Retryable 表达"这次失败值不值得重试"。
type SendResult struct {
	OK bool `json:"ok"`
	// ExternalID 对端系统返回的 ID（用于对账/回执）。
	ExternalID string `json:"external_id,omitempty"`
	// Retryable 仅在 OK=false 时有意义：true=可重试失败（如 5xx），
	// false=不可重试失败（如参数错误、被拉黑）。
	Retryable bool   `json:"retryable,omitempty"`
	Error     string `json:"error,omitempty"`
	// Log 是投递明细摘要（如 hosted 逐会话 ok/failed 明细），由引擎
	// 拼进投递尝试日志（attempt log）；不参与重试决策。
	Log string `json:"log,omitempty"`
}
