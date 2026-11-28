package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/hi-mr-wind/herald/internal/version"
)

// Version 是 MCP Server 版本（initialize 握手返回），取构建期注入的版本号。
var Version = version.Version

// serverName 是 initialize 握手里的服务名。
const serverName = "herald-mcp"

// NewServer 组装 MCP Server：注册全部工具（参数 JSON Schema 见 registry.go）。
// 传输用官方 SDK 的 stdio（换行分隔 JSON-RPC 2.0），由 ServeStdio 启动。
func NewServer(c *Client) *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{
		Name:        serverName,
		Title:       "herald MCP Server",
		Description: "herald 聚合通知平台的 AI 运维面（ADR-0005）：管理面 REST API 的薄适配",
		Version:     Version,
	}, &mcpsdk.ServerOptions{
		Instructions: "herald 运维工具。写操作遵循 validate → dry_run → apply：" +
			"notify_send 缺省 dry_run=true 只预览不发送，确认后显式 dry_run=false 才真实发送；" +
			"route_apply/channel_apply 支持 dry_run 预览；channel_test/message_replay/plugin_install 是真实动作（不可撤销）。" +
			"全部写操作在 herald 审计日志留痕；凭证永不回显。",
	})
	for _, t := range toolRegistry() {
		def := t
		srv.AddTool(&mcpsdk.Tool{
			Name:        def.name,
			Description: def.description,
			InputSchema: def.schema,
		}, func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			out, err := def.run(ctx, c, req.Params.Arguments)
			if err != nil {
				// 工具执行错误 → MCP tool result 的 isError + 明文；
				// API 非 2xx 的错误文案原文透传（*apiError.Error() 即服务端原文）。
				return toolResult(err.Error(), true), nil
			}
			// 插件开发引导类工具（plugin_dev_guide / plugin_scaffold）返回纯 markdown
			// 文本（教程/骨架），直接作明文透传；其余工具返回结构化结果，格式化为 pretty JSON。
			if s, ok := out.(string); ok {
				return toolResult(s, false), nil
			}
			text, merr := prettyJSON(out)
			if merr != nil {
				return toolResult(fmt.Sprintf("结果序列化失败: %v", merr), true), nil
			}
			return toolResult(text, false), nil
		})
	}
	return srv
}

// toolResult 构造工具结果（明文内容；isErr=true 表示工具执行错误）。
func toolResult(text string, isErr bool) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}},
		IsError: isErr,
	}
}

// prettyJSON 把结果值（含 json.RawMessage 透传）格式化为可读 JSON 明文。
func prettyJSON(v any) (string, error) {
	buf, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, buf, "", "  "); err != nil {
		return "", err
	}
	return out.String(), nil
}

// ServeStdio 在 stdio 上运行 MCP Server（换行分隔 JSON-RPC 2.0）。
// stdout 是协议通道——本函数不向 stdout 写任何日志；调用方日志必须走 stderr。
func ServeStdio(ctx context.Context, srv *mcpsdk.Server) error {
	return srv.Run(ctx, &mcpsdk.StdioTransport{})
}
