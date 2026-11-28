// Package plugin 实现插件加载与宿主-脚本契约
// （docs/specs/plugin-spec.md §5-§8）。
//
// 脚本只是 Provider 的实现载体：它做协议适配，不做路由策略（ADR-0001）。
// 首发运行时为 script-js（goja，ADR-0002）；声明式 HTTP 驱动无需脚本。
package plugin

import (
	"context"
	"encoding/json"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
)

// ScriptMessage 是宿主注入脚本的输入（跨运行时以 JSON 传递）。
type ScriptMessage struct {
	Target string `json:"target"`
	// Targets 是全部接收方（多收件人场景，如邮件）；Target 为首个的便捷别名。
	Targets     []core.Target     `json:"targets,omitempty"`
	Format      string            `json:"format,omitempty"` // text|markdown|card|custom
	Payload     map[string]any    `json:"payload"`
	Variables   map[string]string `json:"variables,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Attachments []core.Attachment `json:"attachments,omitempty"`
	Priority    string            `json:"priority,omitempty"`
	CreatedAt   time.Time         `json:"created_at"` // 消息创建时间（RFC3339 序列化）
}

// ScriptResult 是脚本 send() 的返回值。
// Retryable 只表达"这次失败值不值得重试"，重试次数/间隔由引擎决定。
type ScriptResult struct {
	OK         bool   `json:"ok"`
	ExternalID string `json:"external_id,omitempty"`
	Retryable  bool   `json:"retryable,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Limits 是脚本执行的资源限制（plugin-spec.md §8）。
type Limits struct {
	Timeout       time.Duration // 整体超时，到点由宿主中断脚本
	MaxSteps      int           // 最大执行步数
	MaxDepth      int           // 最大调用深度
	MaxInputBytes int           // 输入（msg+config）最大字节数
}

// Caps 是宿主授予脚本的能力白名单：未声明的能力函数不注入。
type Caps struct {
	HTTP         bool     `json:"http"`
	Crypto       bool     `json:"crypto"`
	Render       bool     `json:"render"`
	SMTP         bool     `json:"smtp"`                    // host.smtp.send（邮件类插件）
	MQTT         bool     `json:"mqtt"`                    // host.mqtt.publish（MQTT 发布类插件）
	AllowedHosts []string `json:"allowed_hosts,omitempty"` // 出站域名白名单；空 = 不限域名（仍受部署级 SSRF 策略约束）
}

// ScriptProgram 是已编译、可按内容 hash 缓存的脚本。
type ScriptProgram interface {
	Send(ctx context.Context, msg ScriptMessage, config json.RawMessage) (*ScriptResult, error)
}

// Runtime 是脚本运行时的抽象。一个 Runtime 对应一种 plugin.yaml 的 runtime 字段值。
type Runtime interface {
	// Name: "script-js"（预留 "script-starlark" / "script-lua"）
	Name() string
	// Compile 编译入口脚本。caps 决定注入哪些宿主函数；lim 决定资源上限。
	Compile(entry string, src []byte, caps Caps, lim Limits) (ScriptProgram, error)
}
