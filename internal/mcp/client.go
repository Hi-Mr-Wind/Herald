// Package mcp 实现 herald 的 MCP Server（ADR-0005）：让 AI 助手通过
// Model Context Protocol 运维 herald。
//
// 它是管理面 REST API 的薄适配——不进进程库、不复制业务逻辑：每个 MCP 工具
// 都是 REST 调用的语义包装。写操作遵循 validate → dry_run → apply；
// 凭证（API Key）只进 Authorization 头，永不打印、永不回显。
//
// 协议选型：官方 SDK github.com/modelcontextprotocol/go-sdk（stdio 传输 =
// 换行分隔 JSON-RPC 2.0）。stdout 是协议通道，日志一律走 stderr。
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// DefaultBaseURL 是 HERALD_API_BASE 缺省值（本机 herald 管理面 API）。
	DefaultBaseURL = "http://127.0.0.1:8080"
	// requestTimeout 是单次 REST 调用超时。
	requestTimeout = 30 * time.Second
	// maxResponseBytes 是单次 REST 响应读取上限（防御性截断）。
	maxResponseBytes = 16 << 20
)

// Config 是连接 herald 管理面 API 的配置（来自环境变量）。
type Config struct {
	// BaseURL 是 herald API 基地址（HERALD_API_BASE，缺省 DefaultBaseURL）。
	BaseURL string
	// APIKey 是管理面凭证（HERALD_API_KEY，必填）。
	// 作为 Bearer token 发送；不得出现在任何日志与工具结果中。
	APIKey string
}

// LoadConfig 从环境变量读取配置：HERALD_API_BASE（可缺省）、HERALD_API_KEY（必填）。
func LoadConfig() (Config, error) {
	cfg := Config{
		BaseURL: strings.TrimRight(os.Getenv("HERALD_API_BASE"), "/"),
		APIKey:  os.Getenv("HERALD_API_KEY"),
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if cfg.APIKey == "" {
		return Config{}, errors.New("HERALD_API_KEY 未设置：MCP Server 需要 herald 管理面 API Key（在管理台创建，或使用主密钥）")
	}
	return cfg, nil
}

// Client 是 herald 管理面 REST 客户端（复用 net/http，超时 30s）。
type Client struct {
	base   string
	apiKey string
	http   *http.Client
}

// NewClient 构造 REST 客户端。APIKey 非空校验由调用方（LoadConfig）保证。
func NewClient(cfg Config) *Client {
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	return &Client{
		base:   base,
		apiKey: cfg.APIKey,
		http:   &http.Client{Timeout: requestTimeout},
	}
}

// Base 返回 API 基地址（日志用；不含密钥）。
func (c *Client) Base() string { return c.base }

// apiError 表示 herald API 返回的非 2xx 响应。
// Message 是服务端 {"error"} 原文——按 ADR-0005 透传给 MCP 工具结果（isError + 明文），
// 不做改写。Error() 只含服务端文案，绝不含请求头/密钥。
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return e.Message }

// do 发起一次 REST 调用并返回响应体原文。
// 非 2xx 返回 *apiError（Message 为服务端错误原文透传）；
// 网络层错误包装为可读错误（不含密钥）。
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body any) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("请求体序列化失败: %w", err)
		}
		reader = bytes.NewReader(buf)
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// 注意：错误串只含 URL 与网络原因，不含 Authorization。
		return nil, fmt.Errorf("调用 herald API 失败 (%s %s): %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("读取 herald API 响应失败: %w", err)
	}
	if resp.StatusCode >= 400 {
		return nil, &apiError{Status: resp.StatusCode, Message: apiErrorMessage(data, resp.StatusCode)}
	}
	return json.RawMessage(data), nil
}

// apiErrorMessage 从错误响应体提取服务端文案（{"error": "..."} 原文）；
// 无结构时回退到响应体原文 / 状态文本。
func apiErrorMessage(data []byte, status int) string {
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &body); err == nil && body.Error != "" {
		return body.Error
	}
	if text := strings.TrimSpace(string(data)); text != "" {
		return text
	}
	return fmt.Sprintf("herald API 返回 %d %s", status, http.StatusText(status))
}

// get / post / put 是 do 的便捷封装。
func (c *Client) get(ctx context.Context, path string, query url.Values) (json.RawMessage, error) {
	return c.do(ctx, http.MethodGet, path, query, nil)
}

func (c *Client) post(ctx context.Context, path string, body any) (json.RawMessage, error) {
	return c.do(ctx, http.MethodPost, path, nil, body)
}

func (c *Client) put(ctx context.Context, path string, body any) (json.RawMessage, error) {
	return c.do(ctx, http.MethodPut, path, nil, body)
}

// apiErrorAs 从错误中取 *apiError（不是则返回 nil）。
func apiErrorAs(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	return nil
}
