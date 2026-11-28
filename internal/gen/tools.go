package gen

// LLM 智能体工具集（OpenAI 兼容 tools 参数）：模型可调用的内置"工具技能"。
// 工具只是帮模型自查 —— 出口 gen.Check 一律不放水（工具结果为真，
// 最终 DSL 仍必过 flow.Validate + dry_run）。
//
// 工具契约：
//   - validate_workflow(workflow_json) -> {valid, errors[]}：flow.Validate 结果；
//   - dry_run_workflow(workflow_json)   -> {ok, errors[], notes[]}：gen.Check 的
//     干跑部分（memstore 沙箱推演；notes 为每节点推演摘要）；
//   - list_channels()                   -> {channels:[{id,name,provider}], note?}：
//     Options.ListChannels 回调（api 层接线 store）；回调为空 → 空列表 +
//     "渠道名用 ch-N 占位"提示；
//   - list_nodes()                      -> {nodes, edge_when, expressions, constraints}：
//     内嵌节点目录（与 systemPrompt 同源常量）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/hi-mr-wind/herald/internal/flow"
)

// 工具名（OpenAI function name）。
const (
	toolValidate     = "validate_workflow"
	toolDryRun       = "dry_run_workflow"
	toolListChannels = "list_channels"
	toolListNodes    = "list_nodes"
)

// —— 规则知识常量（systemPrompt 与 list_nodes 工具同源共用）——
//
// 来源：docs/specs/pipeline-dsl.md v0.5（版本历史 2026-11-27）。
// spec 更新时请同步这组常量与本注释里的版本号。

// nodeCatalogText 是 13 种节点的结构化目录：各含 with 字段表与出边 when 规则。
const nodeCatalogText = `节点目录（nodes[].type 只能取这 13 种）：
1. condition 条件分支 —— with {expr}（必填，求值为 bool）。出边 when：true | false | error（标签须与求值结果对应）。
2. switch 多路分支 —— with {expr}（必填，求值为任意值，与 case 键比较）。出边 when：case 键 | default（无 case 命中时放行）| error。
3. loop 循环（串行迭代）—— with {over | count 二选一必填, as?（迭代变量名，缺省 item）, body:[节点ID]（必填，成员归属）, maxIterations?（正整数，缺省 100）}。
   over=求值为列表的表达式（item=元素，index=下标）；count=按次数迭代（item=0..N-1），数字字面量或求值为整数的表达式字符串；两者并存报错。
   出边 when：body（loop→body 成员入口，必用）| done（循环正常结束）| error。
   body 规则：成员必须全部列入 with.body；body 成员之间、成员回连所属 loop 的边用 when:"body"（回连边也可省略 when）；
   成员出边不得指向 body 之外（when:"error" 兜底分支除外）；不支持嵌套 loop（body 里不能再放 loop）。
4. break 跳出循环 —— with {expr?}（可选：求值为真才跳出；缺省执行到即跳出；为假则本节点输出 {break:false} 继续）。
   位置：必须在某个 loop 的 body 或其 error 兜底分支内。跳出=循环提前成功，输出 {iteration, broken:true}，走 done 线继续下游。
   出边：无真实出边（仅允许 when:"body" 回连所属 loop 作视觉收尾）。
5. transform 数据映射/计算 —— with {expr}（必填）。输出是裸值（下游直接 nodes.<id> 引用）。出边 when：省略 | error。
6. template 文案渲染 —— with {template}（必填，Go template 文本，语法错误保存期即拒）。输出 {text: 渲染结果}。
   模板上下文：.payload / .variables / .params / .priority / .target / .item / .index / .nodes.<id>.<字段>（缺键以 nil 参与渲染）。出边 when：省略 | error。
7. delay 等待时长 —— with {duration}（必填，Go duration 如 "5m"/"30s"）。出边 when：省略 | error。
8. wait-until 等到指定时刻 —— with {at | daily | expr 三选一必填, timezone?（IANA 时区名，缺省系统时区）}。
   at=绝对时刻字面量 "2026-12-01 09:00:00"（按 timezone 解析）或 RFC3339 "2026-12-01T09:00:00+08:00"（带偏移则偏移优先）；
   daily="HH:MM" 取下一个该时刻；expr=表达式求值为时刻（字符串按 at 两种格式解析，数字按 unix 秒）。
   输出：时刻已过立即通过 {"waited":false}；等到则 {"waited":true,"until":"<RFC3339>"}。等待计入 limits.deadline（缺省 10m，等远期时刻须放大 deadline）。出边 when：省略 | error。
9. send 投递 —— with {channel 必填（渠道 id）, target?（接收方表达式）, template?（上游 template 节点 id）, await?（true=等投递结果再继续）}。
   成功走空边。出边 when：省略 | error。
10. fanout 并联分支入口 —— with {}（无需字段，多条出边并联）。出边 when：省略。
11. merge 汇合（fanout 配对汇点，quorum）—— with {k?（缺省 0=等全部前驱终态；k>0=k 条入边分支成功即提前成功；k 不能为负、不能超过入边分支数）}。
    输出：k=0 按前驱 id 归并 map；k>0 为 {succeeded, failed, k, total}。出边 when：省略 | error。
12. error-handler 失败兜底入口 —— with {}（无字段，接收失败上下文 error / failedNode）。出边 when：省略 | error（可再接 error-handler 二级兜底）。
13. script 内联 JS 计算（goja 只读沙箱）—— with {source 必填（JS 函数体，可 const/let/return，语法错误保存期即拒）, timeout_ms?（0..30000，0=缺省 2000）}。
    运行环境与表达式环境同形（只读深冻结）；return 值必须 JSON 可序列化（即节点输出），无 return/undefined/null → {}。出边 when：省略 | error。`

// edgeRulesText 是边 when 标签的全局规则。
const edgeRulesText = `边（edges[]）when 标签全局规则：
- condition 出边仅 true|false|error；switch 出边仅 case 键|default|error；loop 出边仅 body|done|error；
- 其余节点出边仅省略（主流程，成功放行）| error（前驱失败时放行）；
- error 边的终点必须是 error-handler；body 边只用于 loop→body 成员（入口）与 body 成员间/回连所属 loop；
- condition/switch 分支靠标签路由；未走中的分支向下游传播 skipped（跳过）；普通节点成功走空边。`

// exprEnvText 是表达式与模板的数据环境。
const exprEnvText = `表达式环境：payload（消息负载）/ variables（运行变量）/ params（显式入参）/ priority / target /
item（loop 当前项）/ index（loop 下标）/ nodes.<节点id>（节点输出；等价 nodes.<节点id>.output.<字段>；
transform 输出是裸值，直接 nodes.<节点id>）。模板上下文同名：.payload.xxx / .item.xxx / .nodes.<id>.text 等。`

// hardRulesText 是保存期硬约束（flow.Validate + 样例干跑，违反即拒）。
const hardRulesText = `硬约束（保存期校验，违反即拒）：
- 节点 id 唯一且非空；nodes 不能为空；节点 type 只能是节点目录 13 种；
- 图必须连通（无孤岛）；除 loop body 子图外无环；loop 的 with.body 必须与 body 边一致（成员闭合）；
- 不支持嵌套 loop；break 必须在 loop 的 body 或兜底分支内；
- 表达式/模板/脚本必须可编译；send 的 channel 必填；wait-until 的 at/daily/expr 三选一；
- 生成的 DSL 必须通过结构校验与样例干跑推演（无失败节点）。`

// channelSlotText 是渠道槽位约定（与 userPrompt 保持一致）。
const channelSlotText = `渠道槽位：优先使用用户消息里「真实渠道表」的渠道 id，按描述中渠道的出现顺序对应；
没有匹配的真实渠道时用占位名 ch-1、ch-2…（用户会在编辑器替换）；用户给出路由绑定渠道列表时直接使用那些渠道 id。`

// toolDef/toolFunc 是 OpenAI tools 参数的条目形状。
type toolDef struct {
	Type     string   `json:"type"`
	Function toolFunc `json:"function"`
}

type toolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// workflowArgsSchema 是 validate_workflow / dry_run_workflow 的参数 schema。
const workflowArgsSchema = `{"type":"object","properties":{"workflow_json":{"type":"string","description":"完整 Pipeline DSL JSON 文档（或裸 spec 对象）的字符串"}},"required":["workflow_json"]}`

// emptyArgsSchema 是无参工具的参数 schema。
const emptyArgsSchema = `{"type":"object","properties":{}}`

// toolDefs 返回发给模型的工具定义（tools 参数）。
func toolDefs() []toolDef {
	return []toolDef{
		{Type: "function", Function: toolFunc{
			Name:        toolValidate,
			Description: "对候选 Pipeline DSL 做结构校验（flow.Validate）：节点类型、边 when 标签、loop body 闭合、孤岛/环、表达式/模板/脚本可编译。返回 {valid, errors[]}。",
			Parameters:  json.RawMessage(workflowArgsSchema),
		}},
		{Type: "function", Function: toolFunc{
			Name:        toolDryRun,
			Description: "在沙箱（内存 store + 假渠道 + 样例输入）对候选 Pipeline DSL 做干跑推演，返回 {ok, errors[], notes[]}（notes 为每节点推演摘要与将投递渠道）。生成最终答案前用它自查运行期问题。",
			Parameters:  json.RawMessage(workflowArgsSchema),
		}},
		{Type: "function", Function: toolFunc{
			Name:        toolListChannels,
			Description: "列出本工作流可用的真实渠道 [{id,name,provider}]。为空时用 ch-N 占位名。",
			Parameters:  json.RawMessage(emptyArgsSchema),
		}},
		{Type: "function", Function: toolFunc{
			Name:        toolListNodes,
			Description: "返回节点目录：13 种节点的 with 字段表、边 when 标签规则、表达式环境与硬约束。",
			Parameters:  json.RawMessage(emptyArgsSchema),
		}},
	}
}

// runTool 本地执行一个工具调用，返回回填给模型的 JSON 字符串（tool 消息 content）。
// 未知工具/参数错误返回 {"error": …} —— 永不 panic，模型可自行修正。
func runTool(name, args string, opts Options) string {
	switch name {
	case toolValidate:
		wf, err := toolWorkflowArg(args)
		if err != nil {
			return marshalJSON(map[string]any{"valid": false, "errors": []string{err.Error()}})
		}
		doc, perr := parseDoc([]byte(wf))
		if perr != nil {
			return marshalJSON(map[string]any{"valid": false, "errors": []string{"DSL 解析失败: " + perr.Error()}})
		}
		if verr := flow.Validate(doc.Spec); verr != nil {
			return marshalJSON(map[string]any{"valid": false, "errors": errList(verr)})
		}
		return marshalJSON(map[string]any{"valid": true, "errors": []string{}})
	case toolDryRun:
		wf, err := toolWorkflowArg(args)
		if err != nil {
			return marshalJSON(map[string]any{"ok": false, "errors": []string{err.Error()}, "notes": []string{}})
		}
		doc, perr := parseDoc([]byte(wf))
		if perr != nil {
			return marshalJSON(map[string]any{"ok": false, "errors": []string{"DSL 解析失败: " + perr.Error()}, "notes": []string{}})
		}
		// 干跑前置 flow.Validate（同 Check 的顺序）：结构不过不推演。
		if verr := flow.Validate(doc.Spec); verr != nil {
			return marshalJSON(map[string]any{
				"ok": false, "errors": errList(verr),
				"notes": []string{"结构校验未通过，未执行干跑推演"},
			})
		}
		failures, notes, derr := dryRunSpec(doc.Spec)
		errs := append([]string{}, failures...)
		if derr != nil {
			errs = append([]string{derr.Error()}, errs...)
		}
		if notes == nil {
			notes = []string{}
		}
		return marshalJSON(map[string]any{"ok": len(errs) == 0, "errors": errs, "notes": notes})
	case toolListChannels:
		chs := []ChannelInfo{}
		if opts.ListChannels != nil {
			chs = opts.ListChannels()
			if chs == nil {
				chs = []ChannelInfo{}
			}
		}
		out := map[string]any{"channels": chs}
		if len(chs) == 0 {
			out["note"] = "未提供渠道列表：send 节点的 channel 用 ch-N 占位"
		}
		return marshalJSON(out)
	case toolListNodes:
		return marshalJSON(map[string]any{
			"nodes":        nodeCatalogText,
			"edge_when":    edgeRulesText,
			"expressions":  exprEnvText,
			"constraints":  hardRulesText,
			"channel_slot": channelSlotText,
		})
	default:
		return marshalJSON(map[string]any{"error": fmt.Sprintf("未知工具: %s", name)})
	}
}

// toolWorkflowArg 取工具参数里的 workflow_json。
func toolWorkflowArg(args string) (string, error) {
	var a struct {
		WorkflowJSON string `json:"workflow_json"`
	}
	if strings.TrimSpace(args) == "" {
		return "", errors.New("缺少参数 workflow_json")
	}
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return "", fmt.Errorf("参数不是合法 JSON: %w", err)
	}
	if strings.TrimSpace(a.WorkflowJSON) == "" {
		return "", errors.New("缺少参数 workflow_json")
	}
	return a.WorkflowJSON, nil
}

// marshalJSON 序列化工具结果（不可能失败的形状，兜底返回 error 对象）。
func marshalJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"error":"工具结果序列化失败"}`
	}
	return string(b)
}

// errList 把 errors.Join 聚合的校验错误拆成字符串列表。
func errList(err error) []string {
	if err == nil {
		return []string{}
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		out := []string{}
		for _, e := range multi.Unwrap() {
			if e != nil {
				out = append(out, e.Error())
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []string{err.Error()}
}
