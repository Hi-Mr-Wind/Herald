// Package gen 实现「自然语言描述 → 工作流 DSL」生成器（两段式，产品决策已定）：
//
//  1. 本地规则引擎（rules.go）：零依赖、确定性、秒出 —— 关键词/模式匹配命中
//     意图规则后用预设模板 + 参数填充产出 Pipeline DSL（与 web/src/lib/presets.ts
//     同源形状，DSL 经 flow.Validate）；
//  2. 可选 LLM 后端（llm.go）：全局设置键（llm_base_url/llm_api_key/llm_model）
//     配置后走 OpenAI 兼容 chat/completions 生成 DSL，未配置则降级规则引擎。
//
// 两条通路的产出都必过 Check：flow.Validate 结构校验 + dry_run 语义推演，
// 不过则返回校验错误 —— AI 只是加速器，不是信任源。
package gen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/flow"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// APIVersion / Kind 是生成文档的固定包裹（web/src/api/types.ts PipelineDoc 同形）。
const (
	APIVersion = "herald/v1alpha1"
	Kind       = "Pipeline"
)

// Doc 是完整 Pipeline DSL 文档 {apiVersion,kind,metadata,spec}，与
// web/src/api/types.ts PipelineDoc 一一对应（前端 parseWorkflow 直接消费）。
type Doc struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   map[string]any    `json:"metadata,omitempty"`
	Spec       core.PipelineSpec `json:"spec"`
}

// Request 是一次生成请求（POST /v1/admin/workflows/generate 请求体）。
type Request struct {
	// Description 自然语言描述（必填，空则报 ErrInvalidRequest → 400）。
	Description string `json:"description"`
	// RouteID 可选：绑定路由后按其 channel_ids 填充渠道槽位。
	RouteID string `json:"route_id"`
	// UseLLM 为 true 且设置键已配置时走 LLM 后端；否则规则引擎。
	UseLLM bool `json:"use_llm"`
}

// LLMConfig 是 OpenAI 兼容 chat/completions 后端配置（来自全局设置键）。
type LLMConfig struct {
	BaseURL string // 如 https://api.openai.com/v1（其后拼 /chat/completions）
	APIKey  string // 可为空（本地 LLM 不需要）
	Model   string // 如 gpt-4o-mini
}

// Configured 判定是否已配置 LLM 后端（base_url 与 model 均非空）。
func (c *LLMConfig) Configured() bool {
	return c != nil && strings.TrimSpace(c.BaseURL) != "" && strings.TrimSpace(c.Model) != ""
}

// ChannelInfo 是 list_channels 工具暴露的渠道条目（OpenAI 工具契约
// {id,name,provider}）。数据源由 api 层经 Options.ListChannels 注入 ——
// gen 不 import store 的现状保持，渠道查询是回调。
type ChannelInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
}

// Options 是生成的运行期依赖（渠道槽位、LLM 配置、HTTP 注入、工具回调）。
type Options struct {
	// Channels 是路由绑定的渠道 id（槽位按序填充；不足用 ch-N 占位）。
	Channels []string
	// LLM 为 nil/未配置时 use_llm 请求降级为规则引擎（200 + notes 说明）。
	LLM *LLMConfig
	// HTTPClient/Timeout 供 LLM 后端使用（测试注入假后端/短超时）。
	// Timeout 同时是 LLM 智能体回路的总超时（回路内所有请求共享）。
	HTTPClient *http.Client
	Timeout    time.Duration
	// ListChannels 可选：LLM 智能体 list_channels 工具的渠道数据源
	// （api 层已有 store，接线时注入；gen 不依赖 store）。为空时工具
	// 返回空列表并提示"渠道名用 ch-N 占位"。
	ListChannels func() []ChannelInfo
	// ChannelCatalog 是渠道表快照（api 层一次查询后注入）：规则引擎按描述
	// 提及的渠道名匹配真实渠道 ID，LLM 提示词里也会列出。为空时回退
	// ListChannels() 的结果；两者都为空 → 只能生成 ch-N 占位。
	ChannelCatalog []ChannelInfo
	// Progress 可选：生成过程回调（规则命中的意图、LLM 轮次/思考/工具结果、
	// 校验结果）。api 层的 SSE 端点用它把过程实时推给前端；为 nil 时不产生
	// 任何副作用（同步端点与测试）。
	Progress func(ProgressEvent)
}

// channelCatalog 返回渠道表快照：ChannelCatalog 优先，否则调用 ListChannels 回调。
func (o Options) channelCatalog() []ChannelInfo {
	if len(o.ChannelCatalog) > 0 {
		return o.ChannelCatalog
	}
	if o.ListChannels != nil {
		return o.ListChannels()
	}
	return nil
}

// ProgressEvent 是一次生成过程事件（SSE `event: progress` 的 data）。
// Type 取值：step（阶段推进）| thinking（模型思考/说明）| tool（工具调用与结果）
// | validate（校验结论）| error（生成失败原因）。
type ProgressEvent struct {
	Type    string `json:"type"`
	Stage   string `json:"stage,omitempty"`
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
}

// emit 安全地发出过程事件（生成过程回调为 nil 时跳过）。
func emit(opts Options, typ, stage, message, detail string) {
	if opts.Progress == nil {
		return
	}
	opts.Progress(ProgressEvent{Type: typ, Stage: stage, Message: message, Detail: detail})
}

// Result 是生成响应（POST /v1/admin/workflows/generate 响应体）。
type Result struct {
	// Source: "rules" | "llm"。
	Source   string   `json:"source"`
	Workflow Doc      `json:"workflow"`
	Notes    []string `json:"notes"`
}

// ErrInvalidRequest 表示请求本身不合法（→ 400）。
var ErrInvalidRequest = errors.New("gen: 请求不合法")

// ErrLLM 表示 LLM 后端调用/产出失败（→ 502）；已降级的场景不返回该错误。
var ErrLLM = errors.New("gen: LLM 生成失败")

// Generate 是生成总入口：use_llm 且配置了 LLM 走 llm.go，否则规则引擎；
// LLM 未配置时降级为规则引擎并在 notes 里说明。产出必过 Check。
func Generate(ctx context.Context, req Request, opts Options) (Result, error) {
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		return Result{}, fmt.Errorf("%w: description 不能为空", ErrInvalidRequest)
	}
	if req.UseLLM && opts.LLM.Configured() {
		return generateLLM(ctx, desc, opts)
	}
	res, err := generateRules(desc, opts)
	if err != nil {
		return Result{}, err
	}
	if req.UseLLM {
		emit(opts, "step", "fallback", "LLM 未配置，已降级为本地规则引擎", "")
		res.Notes = append([]string{
			"LLM 未配置（需在全局设置里配置 llm_base_url 与 llm_model），已降级为本地规则引擎生成",
		}, res.Notes...)
	}
	return res, nil
}

// —— 安全闸：flow.Validate + dry_run 语义检查 ——

// dryProvider 是 dry_run 语义检查沙箱里的假插件（恒成功，不产生真实投递）。
type dryProvider struct{}

func (dryProvider) ID() string      { return "gen-dryrun" }
func (dryProvider) Version() string { return "1.0.0" }
func (dryProvider) Mode() core.Mode { return core.ModeOutbound }
func (dryProvider) Capabilities() core.Caps {
	return core.Caps{Modes: []core.Mode{core.ModeOutbound}}
}
func (dryProvider) Validate(json.RawMessage) error { return nil }
func (dryProvider) Send(context.Context, *core.Message, json.RawMessage) (*core.SendResult, error) {
	return &core.SendResult{OK: true}, nil
}

// sampleInput 是 dry_run 语义检查的样例触发输入（覆盖模板/表达式常见取值）。
func sampleInput() flow.Input {
	return flow.Input{
		Payload: map[string]any{
			"title":    "样例标题",
			"detail":   "样例详情",
			"message":  "样例消息",
			"severity": "P1",
			"recipients": []any{
				map[string]any{"id": "u1", "name": "张三"},
				map[string]any{"id": "u2", "name": "李四"},
			},
		},
		Priority: "normal",
	}
}

// Check 是生成结果的统一安全闸：
//  1. flow.Validate 结构校验（节点类型白名单、边标签、loop body 闭合、
//     孤岛/环检测、表达式与模板可解析）；
//  2. dry_run 语义检查（dryRunCheck）：在沙箱 store + 假插件上跑 flow.DryRun
//     （样例输入），要求推演无错且无节点失败（占位渠道在沙箱内预注册为假渠道）。
//
// AI 生成结果不是信任源：不过闸即返回错误，绝不落画布。
func Check(spec core.PipelineSpec) error {
	if err := flow.Validate(spec); err != nil {
		return fmt.Errorf("flow.Validate: %w", err)
	}
	return dryRunCheck(spec)
}

// dryRunCheck 是 Check 的干跑部分：样例推演出现失败节点或推演本身出错即报错。
func dryRunCheck(spec core.PipelineSpec) error {
	failures, _, err := dryRunSpec(spec)
	if err != nil {
		return fmt.Errorf("dry_run 语义检查: %w", err)
	}
	if len(failures) > 0 {
		return fmt.Errorf("dry_run 语义检查: 样例推演出现失败节点: %s", strings.Join(failures, "; "))
	}
	return nil
}

// dryRunSpec 跑 memstore 沙箱样例推演（flow.DryRun + 假插件），返回失败节点
// 列表、每节点推演摘要（notes）与基础设施错误。供 Check 与 dry_run_workflow
// 工具共用（工具侧先过 flow.Validate 再调用本函数）。
func dryRunSpec(spec core.PipelineSpec) (failures, notes []string, err error) {
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(dryProvider{}); err != nil {
		return nil, nil, fmt.Errorf("注册沙箱插件: %w", err)
	}
	// send 节点引用的渠道在沙箱里预注册（占位名 ch-N 与绑定渠道都可推演）。
	now := time.Now()
	seen := map[string]bool{}
	for _, n := range spec.Nodes {
		if n.Type != flow.TypeSend {
			continue
		}
		var w struct {
			Channel string `json:"channel"`
		}
		if err := json.Unmarshal(n.With, &w); err != nil || w.Channel == "" || seen[w.Channel] {
			continue
		}
		seen[w.Channel] = true
		if err := st.CreateChannel(context.Background(), store.ChannelRecord{
			ID: w.Channel, ProviderID: dryProvider{}.ID(), Name: w.Channel,
			Config:  json.RawMessage(`{}`),
			Enabled: true, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return nil, nil, fmt.Errorf("注册沙箱渠道 %q: %w", w.Channel, err)
		}
	}
	preview, err := flow.DryRun(context.Background(), st, reg, spec, sampleInput())
	if err != nil {
		return nil, nil, err
	}
	for _, np := range preview.Nodes {
		line := fmt.Sprintf("%s(%s): %s", np.ID, np.Type, np.Status)
		if len(np.WouldSend) > 0 {
			line += " 将投递 " + strings.Join(np.WouldSend, ",")
		}
		notes = append(notes, line)
		if np.Status == "failed" {
			msg := np.Error
			if msg == "" {
				msg = "未知错误"
			}
			failures = append(failures, fmt.Sprintf("%s(%s): %s", np.ID, np.Type, msg))
		}
	}
	return failures, notes, nil
}

// wrapDoc 组装完整 DSL 文档（与 web/src/lib/presets.ts wrapDoc 同形）。
func wrapDoc(name string, trigger core.TriggerSpec, g graph) Doc {
	spec := core.PipelineSpec{
		Trigger: trigger,
		Nodes:   g.nodes,
		Edges:   g.edges,
	}
	if g.limits != (core.LimitsSpec{}) {
		spec.Limits = g.limits
	}
	return Doc{
		APIVersion: APIVersion,
		Kind:       Kind,
		Metadata:   map[string]any{"name": name},
		Spec:       spec,
	}
}
