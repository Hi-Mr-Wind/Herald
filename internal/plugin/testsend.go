package plugin

import (
	"context"
	"encoding/json"

	"github.com/hi-mr-wind/herald/internal/core"
)

// TestReport 是 test-send / dry-run 的脱敏报告（plugin-spec §10）。
// Request/Response 中凭证类字段必须在实现内脱敏后才可返回给调用方。
type TestReport struct {
	OK bool `json:"ok"`
	// Request 脱敏后的请求摘要（方法/URL/头/体）。
	Request string `json:"request,omitempty"`
	// Response 截断的响应摘要（状态码 + 正文前缀）。
	Response string `json:"response,omitempty"`
	// ExternalID 对端返回的业务 ID（若插件配置了 external_id 映射）。
	ExternalID string `json:"external_id,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Tester 是可选接口：Provider 支持试发时实现。
// 声明式执行器与 script-js 运行时都应实现它；未实现的 Provider
// 由 TestProvider 退回 Send 并只报告结果。
type Tester interface {
	TestSend(ctx context.Context, msg *core.Message, config json.RawMessage) (TestReport, error)
}

// TestProvider 对任意 Provider 执行一次试发（不落账、不入队）。
func TestProvider(ctx context.Context, p core.Provider, msg *core.Message, cfg json.RawMessage) (TestReport, error) {
	if t, ok := p.(Tester); ok {
		return t.TestSend(ctx, msg, cfg)
	}
	res, err := p.Send(ctx, msg, cfg)
	if err != nil {
		return TestReport{Error: err.Error()}, nil
	}
	return TestReport{OK: res.OK, ExternalID: res.ExternalID, Error: res.Error}, nil
}
