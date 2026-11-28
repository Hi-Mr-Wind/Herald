package mcp

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
)

// 本文件提供进程内 REST 客户端：主服务内置 MCP HTTP 端点时，工具执行
// 不发起真实网络请求，而是把 REST 调用直接交给同一进程的 API handler 链。
// 语义与真实 HTTP 客户端（NewClient）完全一致：同样的 Authorization 头、
// JSON 编解码、非 2xx 错误映射——只是省掉网络往返与"服务必须知道自己的
// 对外地址"这一部署约束（反向代理 / 任意监听地址下都成立）。

// localBaseURL 是进程内客户端的占位基地址（仅用于拼 URL 路径，不会被访问）。
const localBaseURL = "http://herald.in-process"

// NewLocalClient 构造进程内 REST 客户端：请求直接交给 dispatch 处理。
//
// dispatch 通常是 api.Server 的完整 handler 链（logging + auth + 路由），
// 因此鉴权、审计 actor、访问日志与 stdio 模式（真实 HTTP 回环）一致。
// bearer 是要携带的 Bearer 凭据（会话 token / API Key / 主密钥）；
// 空串表示不带 Authorization（旧版开放模式），工具执行继承 /mcp 调用方身份。
func NewLocalClient(dispatch http.Handler, bearer string) *Client {
	return &Client{
		base:   localBaseURL,
		apiKey: bearer,
		http:   &http.Client{Transport: &localTransport{dispatch: dispatch, bearer: bearer}},
	}
}

// localTransport 是把请求直发进程内 handler 的 http.RoundTripper。
type localTransport struct {
	dispatch http.Handler
	bearer   string
}

// RoundTrip 将请求交给进程内 handler 执行并返回捕获的响应。
func (t *localTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.dispatch == nil {
		return nil, fmt.Errorf("进程内 MCP 客户端未绑定 handler")
	}
	// 与真实客户端一致：Authorization: Bearer <key>（Client.do 已设置，此处兜底）。
	if t.bearer != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+t.bearer)
	}
	rec := newLocalRecorder()
	t.dispatch.ServeHTTP(rec, req)
	return rec.response(req), nil
}

// localRecorder 捕获 handler 响应为内存态 *http.Response。
type localRecorder struct {
	hdr      http.Header
	status   int
	body     bytes.Buffer
	wroteHdr bool
}

func newLocalRecorder() *localRecorder {
	return &localRecorder{hdr: http.Header{}, status: http.StatusOK}
}

func (w *localRecorder) Header() http.Header { return w.hdr }

func (w *localRecorder) WriteHeader(status int) {
	if !w.wroteHdr {
		w.status = status
		w.wroteHdr = true
	}
}

func (w *localRecorder) Write(b []byte) (int, error) {
	w.wroteHdr = true
	return w.body.Write(b)
}

// response 组装 *http.Response（Body 供 Client.do 读取并关闭）。
func (w *localRecorder) response(req *http.Request) *http.Response {
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", w.status, http.StatusText(w.status)),
		StatusCode:    w.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        w.hdr.Clone(),
		Body:          io.NopCloser(bytes.NewReader(w.body.Bytes())),
		ContentLength: int64(w.body.Len()),
		Request:       req,
	}
}
