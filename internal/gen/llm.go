package gen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/flow"
)

// 可选 LLM 后端：OpenAI 兼容 chat/completions，tool-calling 智能体回路。
// AI 只是加速器，不是信任源 —— 响应里提取出的 DSL 必过 Check（flow.Validate +
// dry_run 语义检查），工具只是帮模型自查，出口校验绝不放水（工具撒谎也不放行）。
//
// 回路：发消息（带 tools）→ 模型返回 tool_calls → 本地执行工具 → tool 结果
// 回填 → 继续，最多 maxAgentRounds 轮；模型回最终文本时提取 DSL 过 Check。
// 兼容：模型不支持 tools（无 tool_calls）→ 按旧单发路径处理每轮文本。

// llmDefaultBudget 是缺省回路总预算（opts.Timeout 未设时）。
// 超时分布（契约）：opts.Timeout 是智能体回路的总预算（缺省 300s，回路内所有
// 请求与工具执行共享）；单次 chat/completions 请求可用完整剩余预算，不再额外
// 压一个更短的请求级上限（思考型/长输出模型一次请求常常超过 1 分钟）。
// 全局设置键 llm_timeout_seconds 可覆盖总预算（api 层接线）。
const llmDefaultBudget = 300 * time.Second

// maxAgentRounds 是智能体回路的最大请求轮数（工具轮与最终文本轮都计数）。
const maxAgentRounds = 8

// llmClient 封装一次生成会话的 OpenAI 兼容调用。
// hc 为 nil 时按 reqTimeout（本次请求可用预算）临时建客户端。
type llmClient struct {
	cfg LLMConfig
	hc  *http.Client
}

type chatMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// ReasoningContent 是部分推理模型（如 DeepSeek reasoner）返回的思考过程；
	// 只读取用于过程展示，不回填进对话历史。
	ReasoningContent string `json:"reasoning_content,omitempty"`
}

// toolCall 是助手消息里的工具调用（OpenAI function calling 形状）。
type toolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function toolCallFunction `json:"function"`
}

type toolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatRequest struct {
	Model       string        `json:"model"`
	Messages    []chatMessage `json:"messages"`
	Temperature float64       `json:"temperature"`
	Tools       []toolDef     `json:"tools,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
}

// endpoint 组装 chat/completions 地址（base_url 已带后缀则原样用）。
func (c *llmClient) endpoint() string {
	base := strings.TrimRight(strings.TrimSpace(c.cfg.BaseURL), "/")
	if base == "" {
		return ""
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

// chat 发起一轮对话补全，返回助手文本、推理过程（可选）与工具调用（可同时非空）。
// msgs 携带完整对话历史（system/user/assistant/tool），tools 非空时随请求
// 声明可调用工具（不支持 tools 的模型会忽略并只回文本 —— 即旧单发路径）。
// reqTimeout 是本次请求可用的读超时（= 回路剩余总预算）。
func (c *llmClient) chat(ctx context.Context, msgs []chatMessage, tools []toolDef, reqTimeout time.Duration) (string, string, []toolCall, error) {
	url := c.endpoint()
	if url == "" {
		return "", "", nil, errors.New("llm_base_url 为空")
	}
	body, err := json.Marshal(chatRequest{
		Model:       strings.TrimSpace(c.cfg.Model),
		Messages:    msgs,
		Temperature: 0.2,
		Tools:       tools,
	})
	if err != nil {
		return "", "", nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	// api_key 防呆：粘贴时带入的首尾空白/换行先 TrimSpace，不致 401。
	if k := strings.TrimSpace(c.cfg.APIKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	hc := c.hc
	if hc == nil {
		t := reqTimeout
		if t <= 0 {
			t = llmDefaultBudget
		}
		hc = &http.Client{Timeout: t}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", "", nil, fmt.Errorf("请求 %s: %w", url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", "", nil, fmt.Errorf("读取响应: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 512 {
			snippet = snippet[:512] + "…"
		}
		return "", "", nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet)
	}
	var out chatResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", nil, fmt.Errorf("响应不是合法 JSON: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", "", nil, errors.New("响应缺少 choices")
	}
	msg := out.Choices[0].Message
	return msg.Content, msg.ReasoningContent, msg.ToolCalls, nil
}

// —— 提示词：全量规则知识（结构化节点目录）+ 3 个 few-shot ——

// systemPrompt 是生成器系统提示。规则知识面与 tools.go 的 nodeCatalogText /
// edgeRulesText / exprEnvText / hardRulesText / channelSlotText 同源（提炼自
// docs/specs/pipeline-dsl.md v0.5，版本注释见 tools.go），few-shot 保留 3 个。
const systemPrompt = `你是 herald 工作流 DSL 生成器（智能体）：把用户的自然语言描述转换成 Pipeline DSL。
你可以调用内置工具自查：validate_workflow（结构校验）、dry_run_workflow（沙箱干跑推演）、
list_channels（真实渠道列表）、list_nodes（节点目录）。建议产出最终答案前先用工具自查并修正；
若你不支持工具调用，直接输出最终 DSL 也可以。
只输出一个 JSON 对象（完整 DSL 文档），不要输出任何解释文字、Markdown 代码块标记或注释。

DSL 顶层结构：
{
  "apiVersion": "herald/v1alpha1",
  "kind": "Pipeline",
  "metadata": { "name": "工作流名" },
  "spec": {
    "trigger": { "type": "api|schedule|webhook|event|mqtt", "config": {} },
    "nodes": [ { "id": "唯一ID", "type": "节点类型", "name": "中文名", "with": {} } ],
    "edges": [ { "from": "节点ID", "to": "节点ID", "when": "标签" } ]
  }
}

` + nodeCatalogText + `

` + edgeRulesText + `

` + exprEnvText + `

` + hardRulesText + `

` + channelSlotText + `

示例 1：
描述：钉钉发送失败就重发邮件并告警
输出：
{"apiVersion":"herald/v1alpha1","kind":"Pipeline","metadata":{"name":"失败兜底链"},"spec":{"trigger":{"type":"api"},"nodes":[{"id":"send-main","type":"send","name":"主渠道发送","with":{"channel":"ch-1","await":true}},{"id":"fallback","type":"error-handler","name":"失败兜底"},{"id":"send-backup","type":"send","name":"兜底渠道","with":{"channel":"ch-2","await":false}},{"id":"send-alert","type":"send","name":"失败告警","with":{"channel":"ch-3","await":false}}],"edges":[{"from":"send-main","to":"fallback","when":"error"},{"from":"fallback","to":"send-backup"},{"from":"fallback","to":"send-alert"}]}}

示例 2：
描述：每天早上 9 点定时广播到所有渠道
输出：
{"apiVersion":"herald/v1alpha1","kind":"Pipeline","metadata":{"name":"定时广播"},"spec":{"trigger":{"type":"schedule","config":{"cron":"0 9 * * *"}},"nodes":[{"id":"fanout","type":"fanout","name":"并联"},{"id":"send-1","type":"send","name":"发送 1","with":{"channel":"ch-1","await":false}},{"id":"send-2","type":"send","name":"发送 2","with":{"channel":"ch-2","await":false}}],"edges":[{"from":"fanout","to":"send-1"},{"from":"fanout","to":"send-2"}]}}

示例 3：
描述：按优先级分级发送，紧急走钉钉和飞书，普通走邮件
输出：
{"apiVersion":"herald/v1alpha1","kind":"Pipeline","metadata":{"name":"条件分级"},"spec":{"trigger":{"type":"api"},"nodes":[{"id":"cond-urgent","type":"condition","name":"紧急优先级","with":{"expr":"priority == 'urgent'"}},{"id":"send-hi-1","type":"send","name":"高优发送 1","with":{"channel":"ch-1","await":false}},{"id":"send-hi-2","type":"send","name":"高优发送 2","with":{"channel":"ch-2","await":false}},{"id":"send-std-1","type":"send","name":"常规发送 1","with":{"channel":"ch-3","await":false}}],"edges":[{"from":"cond-urgent","to":"send-hi-1","when":"true"},{"from":"cond-urgent","to":"send-hi-2","when":"true"},{"from":"cond-urgent","to":"send-std-1","when":"false"}]}}`

// userPrompt 组装用户消息（描述 + 真实渠道表 + 槽位/绑定约束）。
func userPrompt(desc string, opts Options) string {
	cat := opts.channelCatalog()
	var sb strings.Builder
	sb.WriteString("工作流描述：" + desc + "\n")
	if len(cat) > 0 {
		sb.WriteString("真实渠道表（send.channel 请使用下列渠道 id；按描述里渠道出现顺序对应，未匹配时才用 ch-N 占位）：\n")
		for _, c := range cat {
			fmt.Fprintf(&sb, "- %s（名称：%s，provider：%s）\n", c.ID, c.Name, c.Provider)
		}
	}
	if len(opts.Channels) > 0 {
		sb.WriteString("本工作流绑定路由的渠道列表：" + strings.Join(opts.Channels, "、") +
			" —— send 节点的 channel 请直接使用这些渠道 id（顺序即优先级，槽位不足用 ch-N 占位）\n")
	} else if len(cat) == 0 {
		sb.WriteString("send 节点的 channel 用占位名 ch-1、ch-2…（按描述中渠道出现顺序对应）\n")
	}
	sb.WriteString("只输出一个 JSON 对象（完整 DSL 文档），不要输出任何解释文字。")
	return sb.String()
}

// retryPrompt 把校验错误回给模型，要求修正后重出。
func retryPrompt(desc, prev, verr string) string {
	if len(prev) > 4000 {
		prev = prev[:4000] + "…"
	}
	return fmt.Sprintf("工作流描述：%s\n\n你上次的输出没有通过校验。\n校验错误：%s\n上次输出：%s\n\n请修正后重新输出完整 JSON DSL 文档（只输出 JSON 对象本身）。", desc, verr, prev)
}

// —— 响应 JSON 提取与解析 ——

var fenceRe = regexp.MustCompile("(?s)```(?:json)?\\s*(.*?)```")

// extractJSON 从模型响应里提取 DSL JSON 对象：
// 整段 JSON → ```json 围栏 → 平衡括号扫描，逐个候选尝试。
func extractJSON(content string) ([]byte, error) {
	s := strings.TrimSpace(content)
	if s == "" {
		return nil, errors.New("LLM 响应为空")
	}
	if strings.HasPrefix(s, "{") && json.Valid([]byte(s)) {
		return []byte(s), nil
	}
	for _, m := range fenceRe.FindAllStringSubmatch(s, -1) {
		t := strings.TrimSpace(m[1])
		if strings.HasPrefix(t, "{") && json.Valid([]byte(t)) {
			return []byte(t), nil
		}
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			continue
		}
		depth, inStr, esc := 0, false, false
		for j := i; j < len(s); j++ {
			ch := s[j]
			switch {
			case esc:
				esc = false
			case inStr && ch == '\\':
				esc = true
			case ch == '"':
				inStr = !inStr
			case inStr:
			case ch == '{':
				depth++
			case ch == '}':
				depth--
				if depth == 0 {
					cand := s[i : j+1]
					if json.Valid([]byte(cand)) {
						return []byte(cand), nil
					}
					// 非法对象：跳到该对象之后继续找下一个候选。
					i = j
				}
			}
			if depth == 0 && !inStr && j > i && s[j] == '}' {
				break
			}
		}
	}
	return nil, errors.New("响应中未找到合法的 DSL JSON")
}

// parseDoc 把提取出的 JSON 解析为 Doc（兼容完整文档与裸 spec、{"workflow":…} 包裹）。
func parseDoc(raw []byte) (Doc, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return Doc{}, fmt.Errorf("不是 JSON 对象: %w", err)
	}
	if w, ok := probe["workflow"]; ok && len(w) > 0 {
		raw = w
	}
	var meta struct {
		APIVersion string         `json:"apiVersion"`
		Kind       string         `json:"kind"`
		Metadata   map[string]any `json:"metadata"`
	}
	_ = json.Unmarshal(raw, &meta)
	var spec core.PipelineSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return Doc{}, fmt.Errorf("DSL 解析失败: %w", err)
	}
	doc := Doc{
		APIVersion: meta.APIVersion,
		Kind:       meta.Kind,
		Metadata:   meta.Metadata,
		Spec:       spec,
	}
	if doc.APIVersion == "" {
		doc.APIVersion = APIVersion
	}
	if doc.Kind == "" {
		doc.Kind = Kind
	}
	if doc.Metadata == nil {
		doc.Metadata = map[string]any{}
	}
	if _, ok := doc.Metadata["name"]; !ok {
		doc.Metadata["name"] = "AI 生成工作流"
	}
	return doc, nil
}

// extractAndCheck 提取 DSL → 解析 → Check（安全闸）。
func extractAndCheck(content string) (Doc, error) {
	raw, err := extractJSON(content)
	if err != nil {
		return Doc{}, err
	}
	doc, err := parseDoc(raw)
	if err != nil {
		return Doc{}, err
	}
	if err := Check(doc.Spec); err != nil {
		return Doc{}, err
	}
	return doc, nil
}

// llmResult 组装 LLM 通路的生成结果（notes 标注生成依据、渠道使用情况与人工核对提示）。
func llmResult(doc Doc, opts Options) Result {
	cat := opts.channelCatalog()
	ids := sendChannelIDs(doc.Spec)
	real, placeholders := 0, 0
	for _, id := range ids {
		if _, ok := channelByID(cat, id); ok {
			real++
		} else if strings.HasPrefix(id, "ch-") {
			placeholders++
		}
	}
	notes := []string{
		fmt.Sprintf("生成依据：LLM 后端（model: %s）产出", opts.LLM.Model),
		"AI 只是加速器：结果已通过 flow.Validate + dry_run 语义检查，请在画布核对渠道与表达式后再保存",
	}
	switch {
	case len(cat) > 0:
		notes = append(notes, fmt.Sprintf("已读取渠道表 %d 个已启用渠道，send 节点使用真实渠道 %d 个", len(cat), real))
		if placeholders > 0 {
			notes = append(notes, fmt.Sprintf("仍有 %d 个 send 节点使用 ch-N 占位渠道名，请核对后替换为实际渠道 ID", placeholders))
		}
	case len(ids) > 0:
		notes = append(notes, "渠道表为空：send 节点的 ch-N 是占位渠道名，请先在「渠道」页创建渠道并替换")
	}
	return Result{Source: "llm", Workflow: doc, Notes: notes}
}

// sendChannelIDs 提取 send 节点的 channel（去重、保序）。
func sendChannelIDs(spec core.PipelineSpec) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 4)
	for _, n := range spec.Nodes {
		if n.Type != flow.TypeSend {
			continue
		}
		var w struct {
			Channel string `json:"channel"`
		}
		if err := json.Unmarshal(n.With, &w); err != nil {
			continue
		}
		id := strings.TrimSpace(w.Channel)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// generateLLM 是 LLM 智能体通路（tool-calling 回路）：
//
//	发消息（带 tools）→ 模型返回 tool_calls → 本地执行工具 → tool 结果回填 →
//	继续，最多 maxAgentRounds 轮；模型回最终文本时提取 DSL → 出口 Check。
//
// 出口校验语义（工具只是帮模型自查，Check 一律不放水）：
//   - 提取的 DSL 必过 Check（flow.Validate + dry_run）；
//   - 回路内已用 validate_workflow/dry_run_workflow 自查过 → 出口失败不再重试，
//     直接报错（模型无视工具结果或工具发现不了的问题，重试无益）；
//   - 未自查过 → 把校验错误回给模型重试一次（沿用"重试一次"上限语义）；
//   - 模型不支持 tools（整轮无 tool_calls）→ 每轮文本按旧单发路径处理
//     （提取 → Check → 失败重试一次），行为与旧版一致。
//
// 超时分布：opts.Timeout 是回路总预算（缺省 llmDefaultBudget，含工具执行）；
// 单次请求可用完整剩余预算（不再有 60s 请求级上限）。
func generateLLM(ctx context.Context, desc string, opts Options) (Result, error) {
	budget := opts.Timeout
	if budget <= 0 {
		budget = llmDefaultBudget
	}
	// 回路总预算：所有请求与工具执行共享。
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	deadline, _ := ctx.Deadline()

	cfg := *opts.LLM
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.APIKey = strings.TrimSpace(cfg.APIKey) // api_key 防呆：粘贴带入的首尾空白不致 401
	cfg.Model = strings.TrimSpace(cfg.Model)
	cl := &llmClient{cfg: cfg, hc: opts.HTTPClient}

	msgs := []chatMessage{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: userPrompt(desc, opts)},
	}
	tools := toolDefs()
	emit(opts, "step", "prepare", "准备提示词与工具",
		fmt.Sprintf("渠道表 %d 个 · 工具 %d 个 · 模型 %s", len(opts.channelCatalog()), len(tools), cfg.Model))
	selfChecked := false // 回路内是否已用 validate/dry_run 工具自查过
	retried := false     // 出口失败的补救重试是否已用掉（沿用"重试一次"上限）

	for round := 1; round <= maxAgentRounds; round++ {
		// 单次请求可用完整剩余预算：不再额外压短上限（思考型模型一次生成可能 >60s）。
		rem := time.Until(deadline)
		if rem <= 0 {
			emit(opts, "error", "llm", "生成超时", fmt.Sprintf("回路总预算 %s 已耗尽", budget))
			return Result{}, fmt.Errorf("%w: 生成超时（回路总预算 %s 已耗尽）", ErrLLM, budget)
		}
		reqTimeout := rem
		emit(opts, "step", "llm", fmt.Sprintf("第 %d 轮：请求模型", round),
			fmt.Sprintf("模型生成中，最长等待 %s（总预算 %s）", reqTimeout.Round(time.Second), budget))
		content, reasoning, calls, err := cl.chat(ctx, msgs, tools, reqTimeout)
		if err != nil {
			if isTimeoutErr(err) {
				msg := fmt.Sprintf("模型请求超时（总预算 %s 已耗尽）：%v", budget, err)
				emit(opts, "error", "llm", "模型请求超时",
					"可在「设置 → AI 模型 → 生成超时」调大 llm_timeout_seconds（如 600），或改用更快的模型后重试")
				return Result{}, fmt.Errorf("%w: %s", ErrLLM, msg)
			}
			emit(opts, "error", "llm", "模型请求失败", err.Error())
			return Result{}, fmt.Errorf("%w: %v", ErrLLM, err)
		}
		if strings.TrimSpace(reasoning) != "" {
			emit(opts, "thinking", "llm", reasoning, "推理模型的思考过程（reasoning_content）")
		}
		if strings.TrimSpace(content) != "" && len(calls) > 0 {
			emit(opts, "thinking", "llm", content, "模型对下一步的说明")
		}
		if len(calls) > 0 {
			// 工具回路：本地执行（计入总预算但不占网络预算），结果以 tool 消息回填。
			msgs = append(msgs, chatMessage{Role: "assistant", Content: content, ToolCalls: calls})
			for _, tc := range calls {
				if tc.Function.Name == toolValidate || tc.Function.Name == toolDryRun {
					selfChecked = true
				}
				emit(opts, "tool", "tool", "调用工具 "+tc.Function.Name, tc.Function.Arguments)
				result := runTool(tc.Function.Name, tc.Function.Arguments, opts)
				emit(opts, "tool", "tool", "工具结果 "+tc.Function.Name, summarizeToolResult(result))
				msgs = append(msgs, chatMessage{
					Role:       "tool",
					ToolCallID: tc.ID,
					Content:    result,
				})
			}
			continue
		}
		// 最终文本（也是不支持 tools 的模型的旧单发路径）：提取 DSL → 出口 Check。
		emit(opts, "step", "parse", "提取 DSL 并校验", "")
		doc, cerr := extractAndCheck(content)
		if cerr == nil {
			emit(opts, "validate", "check", "校验通过：结构合法、样例干跑无失败节点", "")
			emit(opts, "step", "done", "生成完成", "来源：LLM 后端")
			return llmResult(doc, opts), nil
		}
		emit(opts, "validate", "check", "校验未通过", cerr.Error())
		switch {
		case retried:
			emit(opts, "error", "check", "重试后仍未通过校验", cerr.Error())
			return Result{}, fmt.Errorf("%w: 生成的工作流未通过校验（已重试一次）: %v", ErrLLM, cerr)
		case selfChecked:
			// 语义变化：回路内已自查仍不过出口校验 = 模型无视工具结果/工具无法
			// 发现的问题，不再重试，直接报错。
			emit(opts, "error", "check", "回路内已自查仍不通过，不再重试", cerr.Error())
			return Result{}, fmt.Errorf("%w: 生成的工作流未通过校验（回路内已自查，不再重试）: %v", ErrLLM, cerr)
		default:
			// 未自查：把校验错误回给模型重试一次（旧单发路径的重试语义）。
			retried = true
			emit(opts, "step", "retry", "把校验错误回给模型，重试一次", "")
			msgs = append(msgs,
				chatMessage{Role: "assistant", Content: content},
				chatMessage{Role: "user", Content: retryPrompt(desc, content, cerr.Error())},
			)
		}
	}
	emit(opts, "error", "rounds", fmt.Sprintf("超过智能体回路上限（%d 轮）", maxAgentRounds), "")
	return Result{}, fmt.Errorf("%w: 超过智能体回路上限（%d 轮）仍未产出合法 DSL", ErrLLM, maxAgentRounds)
}

// isTimeoutErr 判定错误是否属于超时：既覆盖 ctx deadline，也覆盖
// http.Client.Timeout 落在读响应体阶段（错误文案为 Client.Timeout）。
func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var te interface{ Timeout() bool }
	if errors.As(err, &te) && te.Timeout() {
		return true
	}
	return false
}

// summarizeToolResult 把工具结果压缩成一行过程说明（完整结果仍回填给模型）。
func summarizeToolResult(raw string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		if len(raw) > 300 {
			return raw[:300] + "…"
		}
		return raw
	}
	if v, ok := m["valid"].(bool); ok {
		if v {
			return "valid=true（结构校验通过）"
		}
	}
	if v, ok := m["ok"].(bool); ok {
		if v {
			return "ok=true（样例干跑无失败节点）"
		}
	}
	if chs, ok := m["channels"].([]any); ok {
		return fmt.Sprintf("返回 %d 个渠道", len(chs))
	}
	return truncateText(raw, 300)
}

// truncateText 截断文本（按字节，避免过程面板被超长内容撑爆）。
func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
