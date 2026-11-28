package core

import "encoding/json"

// Pipeline 是路由与工作流的统一模型（ADR-0001 / docs/specs/pipeline-dsl.md）：
//   - 简单路由 = 只有一个 send 节点的 Pipeline；
//   - 复杂工作流 = 带条件/循环/AI 节点的 Pipeline。
//
// 本文件的类型与 Pipeline DSL v1alpha1 的 spec 字段一一对应，
// DSL 是唯一事实源：管理界面、MCP、NL 生成都产出/消费同一结构。

// TriggerSpec 描述一次 Pipeline 执行如何被触发。
type TriggerSpec struct {
	// Type: api | schedule | webhook | event
	Type   string          `json:"type"`
	Config json.RawMessage `json:"config,omitempty"`
}

// ParamSpec 声明 Pipeline 入参，用于 schema 校验与表单生成。
type ParamSpec struct {
	Name string `json:"name"`
	// Type: string | number | bool | object | array
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
	Default  any    `json:"default,omitempty"`
}

// NodeSpec 是一个执行节点。With 的形状由 Type 决定（DSL 规范 §3）。
type NodeSpec struct {
	ID string `json:"id"`
	// Type: condition | switch | loop | transform | template | script |
	//       ai.summarize | ai.translate | ai.classify | ai.generate |
	//       delay | wait-ack | send | fanout | merge | subflow | error-handler
	Type string          `json:"type"`
	Name string          `json:"name,omitempty"`
	With json.RawMessage `json:"with,omitempty"`
}

// EdgeSpec 连接两个节点。When 是条件出边标签：
// condition → "true"/"false"；switch → case 键/"default"；
// loop → "body"/"done"；error-handler → "error"。
type EdgeSpec struct {
	From string `json:"from"`
	To   string `json:"to"`
	When string `json:"when,omitempty"`
}

// LimitsSpec 是整个 Pipeline 的执行护栏（DSL 规范 §5）。
type LimitsSpec struct {
	MaxLoopIterations int `json:"maxLoopIterations,omitempty"`
	MaxParallel       int `json:"maxParallel,omitempty"`
	// Deadline 为 Go duration 字符串，如 "10m"，限制单次执行总时长。
	Deadline string `json:"deadline,omitempty"`
	// MaxScriptMs 收紧 script 节点超时（毫秒）：0=不限；
	// 合法区间 0..30000（30s 为引擎硬顶），只收紧不放宽 with.timeout_ms。
	MaxScriptMs int `json:"maxScriptMs,omitempty"`
}

// PipelineSpec 是 DSL 顶层的 spec 字段。
// UnmarshalJSON 兼容两种形态：完整 DSL 文档（{apiVersion,kind,metadata,spec}）
// 与裸 spec 对象 —— 解码点无需关心包裹（apiVersion/kind 由 flow.Validate
// 以 trigger.type 白名单做 schema 级代理检查）。
type PipelineSpec struct {
	Trigger TriggerSpec `json:"trigger"`
	Params  []ParamSpec `json:"params,omitempty"`
	Nodes   []NodeSpec  `json:"nodes"`
	Edges   []EdgeSpec  `json:"edges"`
	Limits  LimitsSpec  `json:"limits,omitempty"`
}

// UnmarshalJSON 见 PipelineSpec 注释。
func (p *PipelineSpec) UnmarshalJSON(b []byte) error {
	var wrapped struct {
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(b, &wrapped); err == nil && len(wrapped.Spec) > 0 {
		b = wrapped.Spec
	}
	type plain PipelineSpec // 避免递归解码
	var out plain
	if err := json.Unmarshal(b, &out); err != nil {
		return err
	}
	*p = PipelineSpec(out)
	return nil
}
