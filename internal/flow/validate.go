package flow

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
)

// implementedTypes 是 M4a 已实现的节点类型白名单。
// ai.*、subflow、wait-ack 等明确报"未实现（M4c/后续）"。
var implementedTypes = map[string]bool{
	TypeCondition:    true,
	TypeSwitch:       true,
	TypeLoop:         true,
	TypeTransform:    true,
	TypeTemplate:     true,
	TypeScript:       true,
	TypeDelay:        true,
	TypeWaitUntil:    true,
	TypeSend:         true,
	TypeFanout:       true,
	TypeMerge:        true,
	TypeErrorHandler: true,
	TypeBreak:        true,
}

// triggerTypes 是合法触发器类型（DSL §2）。
// DSL 顶层 apiVersion/kind 不在 core.PipelineSpec 上，无法在本签名下检查，
// 以 trigger.type 白名单作为 schema 级代理检查（见汇报取舍）。
var triggerTypes = map[string]bool{
	"api": true, "schedule": true, "webhook": true, "event": true, "mqtt": true,
}

// parseWith 把节点 with 解析到目标结构。
func parseWith(n core.NodeSpec, out any) error {
	if len(n.With) == 0 {
		return fmt.Errorf("节点 %q 缺少 with", n.ID)
	}
	if err := json.Unmarshal(n.With, out); err != nil {
		return fmt.Errorf("节点 %q 的 with 不是合法 JSON: %w", n.ID, err)
	}
	return nil
}

// validateApplyField 校验 with.apply（DSL §3「script 节点」apply）：
//   - 仅 script 节点支持（其余节点带 apply → 报错，API 层 400）；
//   - 值必须是 JSON 布尔字面量（true/false），字符串/数字/null/对象均拒绝。
//
// with 整体不是合法 JSON 时不在此报（由各类型的 parseWith 报），返回 nil。
func validateApplyField(n core.NodeSpec) error {
	if len(n.With) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(n.With, &fields); err != nil {
		return nil
	}
	raw, ok := fields["apply"]
	if !ok {
		return nil
	}
	if n.Type != TypeScript {
		return fmt.Errorf("节点 %q（%s）不支持 with.apply（仅 script 节点支持）", n.ID, n.Type)
	}
	if s := strings.TrimSpace(string(raw)); s != "true" && s != "false" {
		return fmt.Errorf("script 节点 %q 的 with.apply 必须为布尔值（true/false）", n.ID)
	}
	return nil
}

// Validate 结构校验（不查库）：schema、图连通性、边标签、loop body 引用与闭合、
// 表达式可编译、未知/未实现节点类型明确报"未实现（M4c/后续）"。
// 多个问题用 errors.Join 聚合返回。
func Validate(spec core.PipelineSpec) error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	// —— schema ——
	if len(spec.Nodes) == 0 {
		return errors.New("nodes 不能为空")
	}
	if spec.Trigger.Type != "" && !triggerTypes[spec.Trigger.Type] {
		fail("触发器类型 %q 非法（api|schedule|webhook|event|mqtt）", spec.Trigger.Type)
	}
	// schedule 触发器 config 校验（DSL §2「schedule 触发器」）：
	// cron 缺失/解析失败、timezone 非法、input 非 object 均报错（API 层 400）。
	if spec.Trigger.Type == "schedule" {
		if _, err := parseScheduleTrigger(spec.Trigger.Config); err != nil {
			fail("%v", err)
		}
	}

	nodeByID := make(map[string]core.NodeSpec, len(spec.Nodes))
	for _, n := range spec.Nodes {
		if n.ID == "" {
			fail("存在 id 为空的节点")
			continue
		}
		if _, dup := nodeByID[n.ID]; dup {
			fail("节点 id %q 重复", n.ID)
			continue
		}
		nodeByID[n.ID] = n
		if !implementedTypes[n.Type] {
			fail("节点类型 %s 未实现（M4c/后续）: 节点 %q", n.Type, n.ID)
		}
	}

	// —— limits 护栏 ——
	if spec.Limits.MaxLoopIterations < 0 {
		fail("limits.maxLoopIterations 必须 > 0（0 表示取缺省 %d）", defaultMaxIterations)
	}
	if spec.Limits.MaxParallel < 0 {
		fail("limits.maxParallel 必须 > 0（0 表示不限）")
	}
	if spec.Limits.MaxScriptMs < 0 || spec.Limits.MaxScriptMs > maxScriptTimeoutMs {
		fail("limits.maxScriptMs 必须在 0..%d（0 表示不限，只收紧不放宽）", maxScriptTimeoutMs)
	}
	if spec.Limits.Deadline != "" {
		d, err := time.ParseDuration(spec.Limits.Deadline)
		if err != nil {
			fail("limits.deadline 无法解析: %v", err)
		} else if d <= 0 {
			fail("limits.deadline 必须为正时长")
		}
	}

	extras := sortedExtras(spec)

	// —— 节点 with 字段与表达式逐个编译 ——
	// loop body 归属（用于闭包校验）。
	bodyOwner := map[string]string{}
	for _, n := range spec.Nodes {
		if n.Type != TypeLoop {
			continue
		}
		var w loopWith
		if err := parseWith(n, &w); err != nil {
			fail("%v", err)
			continue
		}
		for _, b := range w.Body {
			if _, ok := nodeByID[b]; !ok {
				fail("loop 节点 %q 的 body 引用不存在的节点 %q", n.ID, b)
				continue
			}
			if owner, dup := bodyOwner[b]; dup {
				fail("节点 %q 同时出现在 loop %q 与 loop %q 的 body 中", b, owner, n.ID)
				continue
			}
			bodyOwner[b] = n.ID
			if nodeByID[b].Type == TypeLoop {
				fail("嵌套 loop 未实现（M4c/后续）: loop %q 的 body 含 loop 节点 %q", n.ID, b)
			}
		}
	}

	for _, n := range spec.Nodes {
		if err := validateApplyField(n); err != nil {
			fail("%v", err)
		}
		switch n.Type {
		case TypeCondition:
			var w conditionWith
			if err := parseWith(n, &w); err != nil {
				fail("%v", err)
				continue
			}
			if w.Expr == "" {
				fail("condition 节点 %q 缺少 with.expr", n.ID)
				continue
			}
			if _, err := compileExpr("bool", w.Expr, extras); err != nil {
				fail("节点 %q: %v", n.ID, err)
			}
		case TypeSwitch:
			var w switchWith
			if err := parseWith(n, &w); err != nil {
				fail("%v", err)
				continue
			}
			if w.Expr == "" {
				fail("switch 节点 %q 缺少 with.expr", n.ID)
				continue
			}
			if _, err := compileExpr("any", w.Expr, extras); err != nil {
				fail("节点 %q: %v", n.ID, err)
			}
		case TypeTransform:
			var w transformWith
			if err := parseWith(n, &w); err != nil {
				fail("%v", err)
				continue
			}
			if w.Expr == "" {
				fail("transform 节点 %q 缺少 with.expr", n.ID)
				continue
			}
			if _, err := compileExpr("any", w.Expr, extras); err != nil {
				fail("节点 %q: %v", n.ID, err)
			}
		case TypeTemplate:
			var w templateWith
			if err := parseWith(n, &w); err != nil {
				fail("%v", err)
				continue
			}
			if w.Template == "" {
				fail("template 节点 %q 缺少 with.template", n.ID)
				continue
			}
			// 只做语法解析（执行期依赖真实数据，缺失键会以 nil 参与渲染）。
			if _, err := parseTpl(n.ID, w.Template, extras); err != nil {
				fail("节点 %q: %v", n.ID, err)
			}
		case TypeScript:
			var w scriptWith
			if err := parseWith(n, &w); err != nil {
				fail("%v", err)
				continue
			}
			if strings.TrimSpace(w.Source) == "" {
				fail("script 节点 %q 缺少 with.source", n.ID)
				continue
			}
			if w.TimeoutMs < 0 || w.TimeoutMs > maxScriptTimeoutMs {
				fail("script 节点 %q 的 with.timeout_ms 非法: 必须在 0..%d（0=缺省 %d）", n.ID, maxScriptTimeoutMs, defaultScriptTimeoutMs)
				continue
			}
			// 编译检查提前到保存期：语法错误在 Validate 即报（API 层 400）。
			if _, err := compileScript(w.Source); err != nil {
				fail("节点 %q: %v", n.ID, err)
			}
		case TypeDelay:
			var w delayWith
			if err := parseWith(n, &w); err != nil {
				fail("%v", err)
				continue
			}
			if w.Duration == "" {
				fail("delay 节点 %q 缺少 with.duration", n.ID)
				continue
			}
			if _, err := time.ParseDuration(w.Duration); err != nil {
				fail("delay 节点 %q 的 with.duration 无法解析: %v", n.ID, err)
			}
		case TypeWaitUntil:
			var w waitUntilWith
			if err := parseWith(n, &w); err != nil {
				fail("%v", err)
				continue
			}
			// timezone（IANA 名）：daily 与无偏移 at/expr 字符串的解析时区，
			// 缺省系统时区；RFC3339 带偏移则偏移优先于 timezone。
			loc := time.Local
			if w.Timezone != "" {
				if l, lerr := time.LoadLocation(w.Timezone); lerr != nil {
					fail("wait-until 节点 %q 的 with.timezone 非法: %v", n.ID, lerr)
				} else {
					loc = l
				}
			}
			modes := 0
			for _, s := range []string{w.At, w.Daily, w.Expr} {
				if s != "" {
					modes++
				}
			}
			switch {
			case modes > 1:
				fail("wait-until 节点 %q 的 with.at / with.daily / with.expr 只能三选一", n.ID)
			case w.At != "":
				if _, err := parseWaitAt(w.At, loc); err != nil {
					fail("wait-until 节点 %q 的 with.at %v", n.ID, err)
				}
			case w.Daily != "":
				if !dailyRe.MatchString(w.Daily) {
					fail("wait-until 节点 %q 的 with.daily 必须为 HH:MM", n.ID)
				}
			case w.Expr != "":
				if _, err := compileExpr("any", w.Expr, extras); err != nil {
					fail("wait-until 节点 %q: %v", n.ID, err)
				}
			default:
				fail("wait-until 节点 %q 缺少 with.at / with.daily / with.expr（三选一）", n.ID)
			}
		case TypeLoop:
			var w loopWith
			if err := parseWith(n, &w); err != nil {
				fail("%v", err)
				continue
			}
			switch {
			case w.Over != "" && len(w.Count) > 0:
				fail("loop 节点 %q 的 with.over 与 with.count 只能二选一", n.ID)
			case w.Over != "":
				if _, err := compileExpr("any", w.Over, extras); err != nil {
					fail("节点 %q: %v", n.ID, err)
				}
			case len(w.Count) > 0:
				if _, err := evalCount(w.Count, map[string]any{}, extras); err != nil {
					// 数字字面量直接过；表达式只做编译检查（运行时环境这里不可得）。
					if _, cerr := compileExpr("loop.count", strings.Trim(string(w.Count), `"`), extras); cerr != nil {
						fail("loop 节点 %q 的 with.count 非法: %v", n.ID, err)
					}
				}
			default:
				fail("loop 节点 %q 缺少 with.over 或 with.count", n.ID)
			}
			if len(w.Body) == 0 {
				fail("loop 节点 %q 缺少 with.body", n.ID)
			}
			if w.MaxIterations < 0 {
				fail("loop 节点 %q 的 with.maxIterations 必须 > 0", n.ID)
			}
		case TypeMerge:
			// merge 的 with 可缺省（=k=0：等全部前驱终态，现状行为）。
			if len(n.With) == 0 {
				break
			}
			var w mergeWith
			if err := json.Unmarshal(n.With, &w); err != nil {
				fail("节点 %q 的 with 不是合法 JSON: %v", n.ID, err)
				continue
			}
			if w.K < 0 {
				fail("merge 节点 %q 的 with.k 不能为负（0=等全部前驱终态）", n.ID)
				continue
			}
			if w.K > 0 {
				// k 不得超过入边分支数（分支=入边来源节点，排除所属 loop 的入口边），
				// 否则定数永不可能达成。
				branches := map[string]bool{}
				for _, ed := range spec.Edges {
					if ed.To != n.ID || ed.From == bodyOwner[n.ID] {
						continue
					}
					branches[ed.From] = true
				}
				if w.K > len(branches) {
					fail("merge 节点 %q 的 with.k=%d 超过入边分支数 %d（定数永不可能达成）", n.ID, w.K, len(branches))
				}
			}
		case TypeSend:
			var w sendWith
			if err := parseWith(n, &w); err != nil {
				fail("%v", err)
				continue
			}
			if w.Channel == "" {
				fail("send 节点 %q 缺少 with.channel", n.ID)
			}
		}
	}

	// —— 边：端点存在、自环、边标签 ——
	for _, ed := range spec.Edges {
		from, okF := nodeByID[ed.From]
		to, okT := nodeByID[ed.To]
		if !okF {
			fail("边 %q→%q 的起点不存在", ed.From, ed.To)
		}
		if !okT {
			fail("边 %q→%q 的终点不存在", ed.From, ed.To)
		}
		if !okF || !okT {
			continue
		}
		if ed.From == ed.To {
			fail("边 %q→%q 不能指向自身", ed.From, ed.To)
			continue
		}
		if err := validateEdgeLabel(from, to, ed, bodyOwner); err != nil {
			fail("%v", err)
		}
	}

	// —— loop body 闭合（DSL §9：body 引用存在且闭合）——
	loopCovered := map[string]bool{}
	for _, n := range spec.Nodes {
		if n.Type != TypeLoop {
			continue
		}
		var w loopWith
		if err := parseWith(n, &w); err != nil {
			continue
		}
		body := map[string]bool{}
		for _, b := range w.Body {
			if _, ok := nodeByID[b]; ok {
				body[b] = true
			}
		}
		if len(body) == 0 {
			continue
		}
		for _, ed := range spec.Edges {
			fromIn, toIn := body[ed.From], body[ed.To]
			if !fromIn && !toIn {
				continue
			}
			if fromIn && toIn {
				continue // body 内部
			}
			if fromIn && ed.To == n.ID {
				continue // body 末节点回连所属 loop
			}
			if toIn && ed.From == n.ID {
				continue // loop 入口指向 body 成员
			}
			if fromIn && ed.When == "error" {
				// error 兜底分支允许跨出 body（catch 子图：error-handler 及其
				// 下游不必是 body 成员，失败时由 loop 内联执行吸收）。
				continue
			}
			fail("loop %q 的 body 未闭合: 存在跨界边 %s→%s", n.ID, ed.From, ed.To)
		}
		// catch 子图覆盖：error 兜底分支内的节点同样归属该 loop（break 合法区）。
		q := []string{}
		for _, ed := range spec.Edges {
			if body[ed.From] && ed.When == "error" {
				q = append(q, ed.To)
			}
		}
		for len(q) > 0 {
			id := q[0]
			q = q[1:]
			if id == n.ID || body[id] {
				continue
			}
			body[id] = true
			for _, ed := range spec.Edges {
				if ed.From == id {
					q = append(q, ed.To)
				}
			}
		}
		for id := range body {
			loopCovered[id] = true
		}
	}

	// —— break 节点：必须位于某个 loop 的循环体/兜底分支内，且无出边（跳出即收工）——
	for _, n := range spec.Nodes {
		if n.Type != TypeBreak {
			continue
		}
		if !loopCovered[n.ID] {
			fail("break 节点 %q 必须位于 loop 的循环体或兜底分支内", n.ID)
		}
		for _, ed := range spec.Edges {
			if ed.From == n.ID {
				// break 只允许 body 回边（视觉收尾指向所属 loop），无真实出边。
				if ed.When == "body" {
					if tgt, ok := nodeByID[ed.To]; ok && tgt.Type == TypeLoop {
						continue
					}
				}
				fail("break 节点 %q 不能有出边（跳出即收工）", n.ID)
			}
		}
	}

	// —— 图连通性（孤岛检测）：边 + loop→body 归属必须连成一体 ——
	uf := newUnionFind()
	for _, n := range spec.Nodes {
		uf.add(n.ID)
	}
	for _, ed := range spec.Edges {
		if _, ok := nodeByID[ed.From]; !ok {
			continue
		}
		if _, ok := nodeByID[ed.To]; !ok {
			continue
		}
		uf.union(ed.From, ed.To)
	}
	for _, n := range spec.Nodes {
		if n.Type != TypeLoop {
			continue
		}
		var w loopWith
		if err := parseWith(n, &w); err != nil {
			continue
		}
		for _, b := range w.Body {
			if _, ok := nodeByID[b]; ok {
				uf.union(n.ID, b)
			}
		}
	}
	root := uf.find(spec.Nodes[0].ID)
	var islands []string
	for _, n := range spec.Nodes {
		if uf.find(n.ID) != root {
			islands = append(islands, n.ID)
		}
	}
	if len(islands) > 0 {
		fail("存在孤岛节点（与主图不连通）: %s", strings.Join(islands, ", "))
	}

	// —— 环检测（求值图：body 子图由 loop 驱动，不参与）——
	if cycle := findCycle(spec, bodyOwner); cycle != "" {
		fail("图中存在环: %s", cycle)
	}

	return errors.Join(errs...)
}

// validateEdgeLabel 校验一条边的标签与源节点类型匹配（DSL §3/§5/§6）。
func validateEdgeLabel(from, to core.NodeSpec, ed core.EdgeSpec, bodyOwner map[string]string) error {
	w := ed.When
	switch from.Type {
	case TypeCondition:
		if w != "true" && w != "false" && w != "error" {
			return fmt.Errorf("边 %s→%s 的标签 %q 非法（condition 出边仅 true|false|error）", from.ID, to.ID, w)
		}
	case TypeSwitch:
		if w == "" || w == "body" || w == "done" {
			return fmt.Errorf("边 %s→%s 的标签 %q 非法（switch 出边为 case 键|default|error）", from.ID, to.ID, w)
		}
	case TypeLoop:
		if w != "body" && w != "done" && w != "error" {
			return fmt.Errorf("边 %s→%s 的标签 %q 非法（loop 出边仅 body|done|error）", from.ID, to.ID, w)
		}
	default:
		if w == "body" && bodyOwner[from.ID] != "" {
			// body 成员出边（成员间 / 回连所属 loop）交给下方 body 规则判定。
			break
		}
		if w != "" && w != "error" {
			return fmt.Errorf("边 %s→%s 的标签 %q 非法（%s 出边仅空|error）", from.ID, to.ID, w, from.Type)
		}
	}

	// error 边：前驱失败时激活，目标必须是 error-handler。
	if w == "error" && to.Type != TypeErrorHandler {
		return fmt.Errorf("边 %s→%s 是 error 边，目标必须是 error-handler（实际 %s）", from.ID, to.ID, to.Type)
	}

	// body 边：loop → body 成员，或 body 成员间 / 末节点回连所属 loop。
	if w == "body" {
		if from.Type == TypeLoop {
			if bodyOwner[to.ID] != from.ID {
				return fmt.Errorf("边 %s→%s 是 body 边，目标必须是该 loop 的 body 成员", from.ID, to.ID)
			}
		} else if bodyOwner[from.ID] != "" {
			if bodyOwner[to.ID] != bodyOwner[from.ID] && to.ID != bodyOwner[from.ID] {
				return fmt.Errorf("边 %s→%s 是 body 边，仅允许 body 成员之间或回连所属 loop", from.ID, to.ID)
			}
		} else {
			return fmt.Errorf("边 %s→%s 是 body 边，但 %s 不是 loop 或 body 成员", from.ID, to.ID, from.ID)
		}
	}

	// done 边：loop 出口，不能指向 body 成员。
	if w == "done" && bodyOwner[to.ID] == from.ID {
		return fmt.Errorf("边 %s→%s 是 done 边，不能指向 body 成员", from.ID, to.ID)
	}
	return nil
}

// findCycle 在求值图（排除 body 子图相关边）上做 DFS 环检测，返回环路径描述。
func findCycle(spec core.PipelineSpec, bodyOwner map[string]string) string {
	succ := map[string][]string{}
	inBody := map[string]bool{}
	for id := range bodyOwner {
		inBody[id] = true
	}
	for _, ed := range spec.Edges {
		if inBody[ed.From] || inBody[ed.To] {
			continue
		}
		succ[ed.From] = append(succ[ed.From], ed.To)
	}
	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := map[string]int{}
	var path []string
	var dfs func(u string) string
	dfs = func(u string) string {
		color[u] = gray
		path = append(path, u)
		for _, v := range succ[u] {
			switch color[v] {
			case gray:
				return strings.Join(append(path, v), " → ")
			case white:
				if s := dfs(v); s != "" {
					return s
				}
			}
		}
		path = path[:len(path)-1]
		color[u] = black
		return ""
	}
	for _, n := range spec.Nodes {
		if inBody[n.ID] {
			continue
		}
		if color[n.ID] == white {
			if s := dfs(n.ID); s != "" {
				return s
			}
		}
	}
	return ""
}

// unionFind 并查集（孤岛检测用）。
type unionFind struct{ parent map[string]string }

func newUnionFind() *unionFind { return &unionFind{parent: map[string]string{}} }

func (u *unionFind) add(x string) {
	if _, ok := u.parent[x]; !ok {
		u.parent[x] = x
	}
}

func (u *unionFind) find(x string) string {
	for u.parent[x] != x {
		u.parent[x] = u.parent[u.parent[x]]
		x = u.parent[x]
	}
	return x
}

func (u *unionFind) union(a, b string) {
	u.add(a)
	u.add(b)
	ra, rb := u.find(a), u.find(b)
	if ra != rb {
		u.parent[ra] = rb
	}
}
