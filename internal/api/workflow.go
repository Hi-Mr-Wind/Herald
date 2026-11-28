package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/flow"
	"github.com/hi-mr-wind/herald/internal/gen"
)

// handleValidateWorkflow POST /v1/admin/workflow/validate
// 请求体 {"workflow": <DSL 文档或裸 spec>}；结构合法 → 200 {"valid":true}，否则 400 {"error"}。
// 编辑器"校验"按钮与 NL 生成结果的验证都走这里（pipeline-dsl §9/§11）。
func (s *Server) handleValidateWorkflow(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workflow json.RawMessage `json:"workflow"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	if len(body.Workflow) == 0 {
		writeErr(w, http.StatusBadRequest, "缺少 workflow 字段")
		return
	}
	var spec core.PipelineSpec
	if err := json.Unmarshal(body.Workflow, &spec); err != nil {
		writeErr(w, http.StatusBadRequest, "工作流定义解析失败: "+err.Error())
		return
	}
	if err := flow.Validate(spec); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"valid": true})
}

// generateRequest 是生成端点（同步与 SSE 两条）共用的请求体。
type generateRequest struct {
	Description string `json:"description"`
	RouteID     string `json:"route_id"`
	UseLLM      bool   `json:"use_llm"`
}

// channelCatalog 读取渠道表快照（只保留已启用渠道）供生成器使用。
func (s *Server) channelCatalog(ctx context.Context) []gen.ChannelInfo {
	list, err := s.Store.ListChannels(ctx)
	if err != nil {
		return nil
	}
	out := make([]gen.ChannelInfo, 0, len(list))
	for _, c := range list {
		if !c.Enabled {
			continue
		}
		out = append(out, gen.ChannelInfo{ID: c.ID, Name: c.Name, Provider: c.ProviderID})
	}
	return out
}

// generateOptions 组装一次生成的运行期依赖：路由绑定渠道、LLM 配置、渠道表快照。
// 渠道表只查一次并以快照同时供规则引擎与 list_channels 工具使用。
func (s *Server) generateOptions(ctx context.Context, routeID string) (gen.Options, error) {
	opts := gen.Options{}
	if routeID != "" {
		// 绑定路由：按 channel_ids 填充渠道槽位（不足用 ch-N 占位，notes 说明）。
		rt, err := s.Store.GetRoute(ctx, routeID)
		if err != nil {
			return opts, err
		}
		opts.Channels = append([]string(nil), rt.ChannelIDs...)
	}
	opts.LLM, opts.Timeout = s.llmConfig(ctx)
	catalog := s.channelCatalog(ctx)
	opts.ChannelCatalog = catalog
	opts.ListChannels = func() []gen.ChannelInfo { return catalog }
	return opts, nil
}

// handleGenerateWorkflow POST /v1/admin/workflows/generate
// 请求体 {"description":"…","route_id":"可选","use_llm":false}；
// 响应 {"source":"rules|llm","workflow":{…PipelineDoc…},"notes":["…"]}。
//
// 两段式（产品决策已定）：本地规则引擎（零依赖秒出）为底，设置键配置了
// llm_base_url/llm_model 后 use_llm:true 走 LLM 后端；LLM 未配置则 200 降级
// source=rules 并在 notes 说明。两条通路的 DSL 都必过 flow.Validate +
// dry_run 语义检查（internal/gen.Check）—— AI 只是加速器，不是信任源。
// description 为空 → 400；LLM 调用/校验失败 → 502。
func (s *Server) handleGenerateWorkflow(w http.ResponseWriter, r *http.Request) {
	var body generateRequest
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	if strings.TrimSpace(body.Description) == "" {
		writeErr(w, http.StatusBadRequest, "description 不能为空")
		return
	}

	opts, err := s.generateOptions(r.Context(), body.RouteID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	res, err := gen.Generate(r.Context(), gen.Request{
		Description: body.Description,
		RouteID:     body.RouteID,
		UseLLM:      body.UseLLM,
	}, opts)
	if err != nil {
		if errors.Is(err, gen.ErrInvalidRequest) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleGenerateWorkflowStream POST /v1/admin/workflows/generate/stream
// 与同步端点同一请求/结果契约，但以 SSE 实时推送生成过程：
//
//	event: progress  data: {"type":"step|thinking|tool|validate|error","stage":"…","message":"…","detail":"…"}
//	event: result    data: <与同步端点响应体相同>
//	event: error     data: {"error":"…","status":400|502}
//
// 前端用 fetch 读流（EventSource 只支持 GET，无法携带请求体与 Bearer 头）。
// 生成逻辑本身仍是同步的：过程事件在 Generate 内回调发出，最后一次 result/error 收尾。
func (s *Server) handleGenerateWorkflowStream(w http.ResponseWriter, r *http.Request) {
	var body generateRequest
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	if strings.TrimSpace(body.Description) == "" {
		writeErr(w, http.StatusBadRequest, "description 不能为空")
		return
	}
	opts, err := s.generateOptions(r.Context(), body.RouteID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // 反代不缓冲
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	writeEvent := func(event string, v any) {
		b, mErr := json.Marshal(v)
		if mErr != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		_ = rc.Flush()
	}
	writeEvent("progress", gen.ProgressEvent{Type: "step", Stage: "start", Message: "开始生成工作流"})
	opts.Progress = func(ev gen.ProgressEvent) { writeEvent("progress", ev) }

	res, genErr := gen.Generate(r.Context(), gen.Request{
		Description: body.Description,
		RouteID:     body.RouteID,
		UseLLM:      body.UseLLM,
	}, opts)
	if genErr != nil {
		status := http.StatusBadGateway
		if errors.Is(genErr, gen.ErrInvalidRequest) {
			status = http.StatusBadRequest
		}
		writeEvent("error", map[string]any{"error": genErr.Error(), "status": status})
		return
	}
	writeEvent("result", res)
}

// llmConfig 从全局设置键读取 LLM 后端配置（每次请求读取，PUT 热生效）。
// llm_base_url + llm_model 均非空才视为已配置（api_key 可空：本地 LLM）。
// 第二返回值为回路总预算（llm_timeout_seconds，0=用 gen 内置缺省 180s）。
func (s *Server) llmConfig(ctx context.Context) (*gen.LLMConfig, time.Duration) {
	if s.Store == nil {
		return nil, 0
	}
	list, err := s.Store.ListSettings(ctx)
	if err != nil {
		return nil, 0
	}
	cfg := &gen.LLMConfig{}
	var budget time.Duration
	for _, it := range list {
		switch it.Key {
		case SettingLLMBaseURL:
			cfg.BaseURL = strings.TrimSpace(it.Value)
		case SettingLLMAPIKey:
			cfg.APIKey = it.Value
		case SettingLLMModel:
			cfg.Model = strings.TrimSpace(it.Value)
		case SettingLLMTimeoutSeconds:
			if n, err := strconv.Atoi(strings.TrimSpace(it.Value)); err == nil && n > 0 {
				budget = time.Duration(n) * time.Second
			}
		}
	}
	return cfg, budget
}

// —— LLM 连通性测试（设置页「测试连接」按钮）——

// llmTestTimeout 是连通性测试的固定超时（10s；测试可缩短该变量）。
var llmTestTimeout = 10 * time.Second

// llmTestRequest 是 POST /v1/admin/llm/test 的可选请求体：字段为空=沿用已保存设置
// （未保存的表单值也可直接测）。api_key 为空或等于打码形态（maskSecret）时视为
// 「保持已保存的 Key」——与 PUT /v1/admin/settings 的打码回传哨兵同语义。
type llmTestRequest struct {
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
	Model   string `json:"model"`
}

// llmTestResult 是 POST /v1/admin/llm/test 的响应体：ok=false 表示连不上 / 超时 /
// 鉴权失败等连通性问题（error 说明原因）；请求本身不合法（未配置、URL 非法）→ 400。
type llmTestResult struct {
	OK        bool   `json:"ok"`
	Model     string `json:"model"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// handleLLMTest POST /v1/admin/llm/test —— LLM 后端连通性测试。
// 用最小 chat 请求（{model, messages:[{role:"user","content":"ping"}], max_tokens:1}）
// 验证 OpenAI 兼容 /chat/completions 可达，超时 10s。**不做 DSL 校验**——
// 生成链路的安全闸（flow.Validate + 干跑）在 /v1/admin/workflows/generate，本端点只测连通性。
// 配置来源：已保存设置键（复用 llmConfig 读取逻辑）+ 请求体可选覆盖。
// 响应 200 {"ok","model","latency_ms"}（失败带 "error"）；未配置 → 400。
func (s *Server) handleLLMTest(w http.ResponseWriter, r *http.Request) {
	var body llmTestRequest
	if err := readOptionalJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	cfg, _ := s.llmConfig(r.Context())
	if cfg == nil {
		cfg = &gen.LLMConfig{}
	}
	if v := strings.TrimSpace(body.BaseURL); v != "" {
		cfg.BaseURL = v
	}
	if v := strings.TrimSpace(body.Model); v != "" {
		cfg.Model = v
	}
	// Key 覆盖：空 / 打码形态 = 保持已保存的 Key；新值才覆盖。
	if k := strings.TrimSpace(body.APIKey); k != "" && k != maskSecret(cfg.APIKey) {
		cfg.APIKey = k
	}
	if !cfg.Configured() {
		writeErr(w, http.StatusBadRequest,
			"LLM 未配置：需要 llm_base_url 与 llm_model（先在 设置 → AI 模型 保存，或在请求体 base_url/model 中给出）")
		return
	}
	if u, err := url.Parse(strings.TrimSpace(cfg.BaseURL)); err != nil ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeErr(w, http.StatusBadRequest, "llm_base_url 需为 http(s) URL")
		return
	}
	writeJSON(w, http.StatusOK, pingLLM(r.Context(), cfg))
}

// readOptionalJSON 解析可选请求体：无 body（或空白）视为零值，不报错。
func readOptionalJSON(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// llmEndpoint 组装 chat/completions 地址（与 internal/gen 的 llmClient.endpoint 同规则：
// base_url 已带 /chat/completions 后缀则原样用，否则拼接）。
func llmEndpoint(base string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if b == "" {
		return ""
	}
	if strings.HasSuffix(b, "/chat/completions") {
		return b
	}
	return b + "/chat/completions"
}

// pingLLM 发最小 chat 请求验证 /chat/completions 可达（不做 DSL 校验）。
// HTTP 2xx 即视为连通；超时 / 非 2xx / 传输错误记入 error，ok=false。
func pingLLM(ctx context.Context, cfg *gen.LLMConfig) llmTestResult {
	res := llmTestResult{Model: cfg.Model}
	payload, err := json.Marshal(map[string]any{
		"model": cfg.Model,
		"messages": []map[string]string{
			{"role": "user", "content": "ping"},
		},
		"max_tokens": 1,
	})
	if err != nil {
		res.Error = "构造请求失败: " + err.Error()
		return res
	}
	ctx, cancel := context.WithTimeout(ctx, llmTestTimeout)
	defer cancel()
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, llmEndpoint(cfg.BaseURL), bytes.NewReader(payload))
	if err != nil {
		res.LatencyMS = time.Since(start).Milliseconds()
		res.Error = "构造请求失败: " + err.Error()
		return res
	}
	req.Header.Set("Content-Type", "application/json")
	if k := strings.TrimSpace(cfg.APIKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := (&http.Client{Timeout: llmTestTimeout}).Do(req)
	if err != nil {
		res.LatencyMS = time.Since(start).Milliseconds()
		if errors.Is(err, context.DeadlineExceeded) {
			res.Error = fmt.Sprintf("连接超时（%s）: %v", llmTestTimeout, err)
		} else {
			res.Error = "请求失败: " + err.Error()
		}
		return res
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	res.LatencyMS = time.Since(start).Milliseconds()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 512 {
			snippet = snippet[:512] + "…"
		}
		res.Error = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, snippet)
		return res
	}
	res.OK = true
	return res
}
