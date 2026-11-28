package gen

// LLM 智能体回路测试：假后端脚本化回放 tool_calls 序列，覆盖
// 工具自查→修正→出口通过 / list_channels 真渠道名 / 8 轮超限 /
// 无 tools 支持回退单发 / 出口 Check 拦截坏 DSL（工具撒谎不放水）/
// 超时分布契约 / api_key 防呆。
// AI 不是信任源 —— 产出必过 Check，出口校验绝不放水。

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// scriptedTurn 是假后端一次响应的内容与工具调用（回放脚本的一轮）。
type scriptedTurn struct {
	content   string
	toolCalls []toolCall
}

// fakeAgent 是脚本化回放 tool_calls 序列的假 chat/completions 后端：
// 按序回放 turns（用完重复最后一条），记录全部请求体。
type fakeAgent struct {
	mu       sync.Mutex
	turns    []scriptedTurn
	requests []chatRequest
	ts       *httptest.Server
}

func newFakeAgent(t *testing.T, turns ...scriptedTurn) *fakeAgent {
	t.Helper()
	f := &fakeAgent{turns: turns}
	f.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.requests = append(f.requests, req)
		idx := len(f.requests) - 1
		f.mu.Unlock()
		turn := f.turns[len(f.turns)-1]
		if idx < len(f.turns) {
			turn = f.turns[idx]
		}
		msg := map[string]any{"role": "assistant", "content": turn.content}
		if len(turn.toolCalls) > 0 {
			calls := []map[string]any{}
			for _, tc := range turn.toolCalls {
				calls = append(calls, map[string]any{
					"id": tc.ID, "type": "function",
					"function": map[string]any{"name": tc.Function.Name, "arguments": tc.Function.Arguments},
				})
			}
			msg["tool_calls"] = calls
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": msg}},
		})
	}))
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakeAgent) config() *LLMConfig {
	return &LLMConfig{BaseURL: f.ts.URL + "/v1", APIKey: "sk-test", Model: "fake-model"}
}

func (f *fakeAgent) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeAgent) request(i int) chatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(f.requests) {
		return chatRequest{}
	}
	return f.requests[i]
}

// tc 构造一次工具调用。
func tc(id, name, args string) toolCall {
	return toolCall{ID: id, Type: "function", Function: toolCallFunction{Name: name, Arguments: args}}
}

// wfArg 构造 workflow_json 参数（JSON 字符串安全转义）。
func wfArg(wf string) string {
	b, _ := json.Marshal(map[string]string{"workflow_json": wf})
	return string(b)
}

// toolMsgs 提取一轮请求里的 tool 消息。
func toolMsgs(req chatRequest) []chatMessage {
	var out []chatMessage
	for _, m := range req.Messages {
		if m.Role == "tool" {
			out = append(out, m)
		}
	}
	return out
}

// —— 回路主流程 ——

func TestAgent_工具自查后修正出口通过(t *testing.T) {
	// 模型先调 validate_workflow 自查（拿到错误）→ 修正 → 出口通过。
	fake := newFakeAgent(t,
		scriptedTurn{toolCalls: []toolCall{tc("call_1", toolValidate, wfArg(badDSL))}},
		scriptedTurn{content: goodDSL},
	)
	res, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: fake.config()})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.Source != "llm" || res.Workflow.Spec.Nodes[0].ID != "s1" {
		t.Fatalf("结果不对: source=%s workflow=%+v", res.Source, res.Workflow.Spec.Nodes)
	}
	if fake.count() != 2 {
		t.Fatalf("应 1 轮工具 + 1 轮最终文本（共 2 次请求），实际 %d", fake.count())
	}
	// 第二轮请求应携带：assistant(tool_calls) + tool 结果（含校验错误）。
	second := fake.request(1)
	if len(second.Tools) != 4 {
		t.Fatalf("每轮请求都应带 4 个工具定义，实际 %d", len(second.Tools))
	}
	tms := toolMsgs(second)
	if len(tms) != 1 || tms[0].ToolCallID != "call_1" {
		t.Fatalf("tool 消息不对: %+v", tms)
	}
	if !strings.Contains(tms[0].Content, `"valid":false`) || !strings.Contains(tms[0].Content, "nodes 不能为空") {
		t.Fatalf("tool 结果应回传 flow.Validate 错误: %s", tms[0].Content)
	}
}

// 提示词必须带真实渠道表（问题①：AI 生成要读取真实通道，而不是只给 ch-N 占位）。
func TestAgent_提示词含真实渠道表(t *testing.T) {
	fake := newFakeAgent(t, scriptedTurn{content: strings.Replace(goodDSL, "ch-1", "ding-prod", 1)})
	opts := Options{
		LLM: fake.config(),
		ChannelCatalog: []ChannelInfo{
			{ID: "ding-prod", Name: "生产钉钉群", Provider: "dingtalk-robot"},
			{ID: "mail-ops", Name: "运维邮件", Provider: "email"},
		},
	}
	if _, err := Generate(t.Context(), Request{Description: "发到钉钉", UseLLM: true}, opts); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	req := fake.request(0)
	found := false
	for _, m := range req.Messages {
		if m.Role != "user" {
			continue
		}
		if strings.Contains(m.Content, "ding-prod") && strings.Contains(m.Content, "生产钉钉群") &&
			strings.Contains(m.Content, "mail-ops") && strings.Contains(m.Content, "真实渠道表") {
			found = true
		}
	}
	if !found {
		t.Fatal("user 提示词应包含真实渠道表（id/名称/provider）")
	}
}

func TestAgent_list_channels用真渠道名(t *testing.T) {
	// 模型调 list_channels 拿到真实渠道 → 最终 DSL 直接用真实渠道名。
	fake := newFakeAgent(t,
		scriptedTurn{toolCalls: []toolCall{tc("call_1", toolListChannels, `{}`)}},
		scriptedTurn{content: strings.Replace(goodDSL, "ch-1", "email-ops", 1)},
	)
	opts := Options{
		LLM: fake.config(),
		ListChannels: func() []ChannelInfo {
			return []ChannelInfo{{ID: "email-ops", Name: "运维邮件", Provider: "smtp"}}
		},
	}
	res, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, opts)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	ch := res.Workflow.Spec.Nodes[0].With
	if !strings.Contains(string(ch), "email-ops") {
		t.Fatalf("最终 DSL 应使用真实渠道名: %s", ch)
	}
	tms := toolMsgs(fake.request(1))
	if len(tms) != 1 || !strings.Contains(tms[0].Content, "email-ops") || !strings.Contains(tms[0].Content, "smtp") {
		t.Fatalf("tool 结果应含真实渠道 id/name/provider: %+v", tms)
	}
	if fake.count() != 2 {
		t.Fatalf("请求数 = %d, want 2", fake.count())
	}
}

func TestAgent_list_channels空回调提示占位(t *testing.T) {
	// 回调为空 → 空列表 + "渠道名用 ch-N 占位"提示。
	for name, opts := range map[string]Options{
		"无回调":     {},
		"回调返回nil": {ListChannels: func() []ChannelInfo { return nil }},
	} {
		out := runTool(toolListChannels, `{}`, opts)
		if !strings.Contains(out, `"channels":[]`) || !strings.Contains(out, "ch-N") {
			t.Fatalf("%s: 空回调应返回空列表+ch-N 占位提示: %s", name, out)
		}
	}
	// 有渠道时契约形状 {channels:[{id,name,provider}]}。
	out := runTool(toolListChannels, `{}`, Options{ListChannels: func() []ChannelInfo {
		return []ChannelInfo{{ID: "ch-9", Name: "钉钉", Provider: "dingtalk"}}
	}})
	var parsed struct {
		Channels []ChannelInfo `json:"channels"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil || len(parsed.Channels) != 1 {
		t.Fatalf("渠道契约解析失败: %s (%v)", out, err)
	}
	if parsed.Channels[0] != (ChannelInfo{ID: "ch-9", Name: "钉钉", Provider: "dingtalk"}) {
		t.Fatalf("渠道条目 = %+v", parsed.Channels[0])
	}
}

func TestAgent_八轮超限报错(t *testing.T) {
	// 模型一直调工具不给最终文本 → 第 8 轮后报错。
	fake := newFakeAgent(t, scriptedTurn{toolCalls: []toolCall{tc("call_x", toolListNodes, `{}`)}})
	_, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: fake.config()})
	if err == nil {
		t.Fatal("8 轮仍无最终文本应报错")
	}
	if !errors.Is(err, ErrLLM) || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("应为 ErrLLM 且说明轮次上限: %v", err)
	}
	if fake.count() != maxAgentRounds {
		t.Fatalf("请求数 = %d, want %d", fake.count(), maxAgentRounds)
	}
}

func TestAgent_无tools支持回退单发(t *testing.T) {
	// 模型忽略 tools 只回文本 → 旧单发路径（提取 → Check），一次通过。
	fake := newFakeAgent(t, scriptedTurn{content: goodDSL})
	res, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: fake.config()})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.Source != "llm" || fake.count() != 1 {
		t.Fatalf("source=%s requests=%d", res.Source, fake.count())
	}
	// 请求里仍声明了 tools（不支持的模型忽略即可）。
	if len(fake.request(0).Tools) != 4 {
		t.Fatalf("tools 声明 = %d, want 4", len(fake.request(0).Tools))
	}
}

func TestAgent_出口Check拦截坏DSL工具不放水(t *testing.T) {
	// 工具自查说好（validate 通过），但模型最终出口给坏 DSL —— 出口 Check 照拦，
	// 且回路内已自查 → 不再重试（语义变化：不再多打一轮）。
	fake := newFakeAgent(t,
		scriptedTurn{toolCalls: []toolCall{tc("call_1", toolValidate, wfArg(goodDSL))}},
		scriptedTurn{content: badDSL},
	)
	_, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: fake.config()})
	if err == nil {
		t.Fatal("出口坏 DSL 必须被 Check 拦下")
	}
	if !errors.Is(err, ErrLLM) {
		t.Fatalf("错误应为 ErrLLM 包装: %v", err)
	}
	if !strings.Contains(err.Error(), "不再重试") {
		t.Fatalf("回路内已自查应注明不再重试: %v", err)
	}
	if fake.count() != 2 {
		t.Fatalf("已自查 → 出口失败不再重试（共 2 次请求），实际 %d", fake.count())
	}
}

func TestAgent_未自查出口失败仍重试一次(t *testing.T) {
	// 不用工具自查的模型走旧语义：出口失败把错误回给模型重试一次。
	fake := newFakeAgent(t, scriptedTurn{content: badDSL}, scriptedTurn{content: goodDSL})
	res, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: fake.config()})
	if err != nil {
		t.Fatalf("重试成功后不应报错: %v", err)
	}
	if res.Source != "llm" || fake.count() != 2 {
		t.Fatalf("source=%s requests=%d", res.Source, fake.count())
	}
	last := fake.request(1)
	retryMsg := last.Messages[len(last.Messages)-1].Content
	if !strings.Contains(retryMsg, "没有通过校验") || !strings.Contains(retryMsg, "nodes 不能为空") {
		t.Fatalf("重试请求应回传校验错误: %q", retryMsg)
	}
}

// —— 工具执行器 ——

func TestAgent_dry_run工具干跑(t *testing.T) {
	// 好 DSL：ok=true，notes 含每节点推演摘要。
	out := runTool(toolDryRun, wfArg(goodDSL), Options{})
	if !strings.Contains(out, `"ok":true`) || !strings.Contains(out, "s1(send)") || !strings.Contains(out, "ch-1") {
		t.Fatalf("干跑结果不对: %s", out)
	}
	// 坏 DSL：结构校验前置拦下，ok=false。
	outBad := runTool(toolDryRun, wfArg(badDSL), Options{})
	if !strings.Contains(outBad, `"ok":false`) || !strings.Contains(outBad, "nodes 不能为空") {
		t.Fatalf("坏 DSL 干跑应 ok=false: %s", outBad)
	}
	// 非法参数不 panic。
	if out := runTool(toolDryRun, `{"workflow_json":""}`, Options{}); !strings.Contains(out, `"ok":false`) {
		t.Fatalf("空参数应 ok=false: %s", out)
	}
	if out := runTool("no-such-tool", `{}`, Options{}); !strings.Contains(out, "未知工具") {
		t.Fatalf("未知工具应报错: %s", out)
	}
}

func TestAgent_validate工具契约(t *testing.T) {
	out := runTool(toolValidate, wfArg(goodDSL), Options{})
	if !strings.Contains(out, `"valid":true`) {
		t.Fatalf("好 DSL 应 valid=true: %s", out)
	}
	outBad := runTool(toolValidate, wfArg(badDSL), Options{})
	if !strings.Contains(outBad, `"valid":false`) || !strings.Contains(outBad, "nodes 不能为空") {
		t.Fatalf("坏 DSL 应 valid=false + errors: %s", outBad)
	}
	// 非 DSL JSON。
	if out := runTool(toolValidate, wfArg(`{"not":"dsl"}`), Options{}); !strings.Contains(out, `"valid":false`) {
		t.Fatalf("非 DSL 应 valid=false: %s", out)
	}
}

// —— 提示词知识面 ——

func TestAgent_提示词含全量规则知识(t *testing.T) {
	// 13 种节点 + 边标签 + 表达式环境 + 硬约束 + 3 个 few-shot。
	for _, typ := range []string{
		"condition", "switch", "loop", "break", "transform", "template",
		"delay", "wait-until", "send", "fanout", "merge", "error-handler", "script",
	} {
		if !strings.Contains(systemPrompt, typ) {
			t.Fatalf("system prompt 缺节点类型 %q", typ)
		}
	}
	for _, want := range []string{
		"示例 1", "示例 2", "示例 3",
		"true | false | error", "case 键", "body|done|error",
		"payload", "nodes.<节点id>", "硬约束", "ch-1",
		"validate_workflow", "dry_run_workflow", "list_channels", "list_nodes",
	} {
		if !strings.Contains(systemPrompt, want) {
			t.Fatalf("system prompt 缺知识面 %q", want)
		}
	}
	// list_nodes 工具与 prompt 同源（节点目录 + 边规则 + 表达式 + 约束）。
	out := runTool(toolListNodes, `{}`, Options{})
	for _, want := range []string{"condition", "wait-until", "error-handler", "edge_when", "expressions", "constraints"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list_nodes 缺 %q: %s", want, out)
		}
	}
}

// —— 超时分布与 api_key 防呆 ——

func TestAgent_超时分布契约(t *testing.T) {
	// 契约：总预算缺省 180s；单请求读超时上限 60s（min(剩余预算, 60s)）。
	if llmDefaultBudget != 180*time.Second {
		t.Fatalf("回路总预算缺省 = %v, want 180s", llmDefaultBudget)
	}
	if llmRequestTimeout != 60*time.Second {
		t.Fatalf("单请求读超时上限 = %v, want 60s", llmRequestTimeout)
	}
	// 多轮共享总预算：预算内 2 轮工具 + 1 轮最终文本正常完成。
	fake := newFakeAgent(t,
		scriptedTurn{toolCalls: []toolCall{tc("c1", toolListChannels, `{}`)}},
		scriptedTurn{toolCalls: []toolCall{tc("c2", toolValidate, wfArg(goodDSL))}},
		scriptedTurn{content: goodDSL},
	)
	res, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true},
		Options{LLM: fake.config(), Timeout: 3 * time.Second})
	if err != nil || res.Source != "llm" || fake.count() != 3 {
		t.Fatalf("总预算内多轮应成功: err=%v count=%d", err, fake.count())
	}
}

func TestLLM_APIKey与Model防呆(t *testing.T) {
	// api_key/model 粘贴带入的首尾空白/换行：请求前 TrimSpace，不致 401。
	var gotAuth, gotModel string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var req chatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotModel = req.Model
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": goodDSL}}},
		})
	}))
	t.Cleanup(ts.Close)
	cfg := &LLMConfig{BaseURL: "  " + ts.URL + "/v1  ", APIKey: "  sk-abc\n", Model: " fake-model "}
	_, err := Generate(t.Context(), Request{Description: "发个通知", UseLLM: true}, Options{LLM: cfg})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if gotAuth != "Bearer sk-abc" {
		t.Fatalf("Authorization = %q，api_key 应 TrimSpace", gotAuth)
	}
	if gotModel != "fake-model" {
		t.Fatalf("model = %q，应 TrimSpace", gotModel)
	}
}
