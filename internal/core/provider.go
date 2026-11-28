package core

import (
	"context"
	"encoding/json"
)

// Mode 描述一种通知方式的通信方向。
// 详见 docs/specs/plugin-spec.md §9。
type Mode string

const (
	// ModeOutbound 平台主动调协议（Webhook/SMTP/厂商推送/往外部 MQTT broker publish）。
	// 走 outbox + 重试 + 死信的统一可靠语义。
	ModeOutbound Mode = "outbound"
	// ModeHosted 平台自身是服务端（WebSocket/SSE/MQTT 网关）。
	// "发送"= 写给在线会话，仅在线投递，无离线重试语义。
	ModeHosted Mode = "hosted"
)

// Capability 是渠道能力声明，供模板层与 Pipeline 感知。
type Capability string

const (
	CapText        Capability = "text"
	CapMarkdown    Capability = "markdown"
	CapCard        Capability = "card"
	CapAttachment  Capability = "attachment"
	CapScheduled   Capability = "scheduled"
	CapReadReceipt Capability = "read-receipt"
)

// Caps 是一个 Provider 的能力与模式声明。
type Caps struct {
	Modes        []Mode
	Capabilities []Capability
}

// Provider 是"一种通知方式"的协议适配器 —— 插件的唯一契约。
//
// 边界（ADR-0001）：Provider 只负责"怎么发"（构造请求/签名/解析响应），
// 不包含路由、重试、聚合、限流等调度策略 —— 那些由引擎统一执行。
// 自行实现的协议插件与官方插件走同一接口（ADR-0004）。
type Provider interface {
	// ID 是插件安装时用户命名的唯一标识，如 "oppo-push"。
	ID() string
	// Version 是语义化版本，如 "1.2.0"。
	Version() string
	// Mode 为 outbound 或 hosted。
	Mode() Mode
	// Capabilities 声明渠道支持的富能力。
	Capabilities() Caps
	// Validate 校验一份渠道配置（config.schema.json 约束的 JSON 对象）。
	Validate(config json.RawMessage) error
	// Send 执行一次渠道适配。ctx 超时/取消必须尽快返回。
	Send(ctx context.Context, msg *Message, config json.RawMessage) (*SendResult, error)
}
