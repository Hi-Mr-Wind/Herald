package flow

import (
	"context"
	"sort"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
)

// ---------------------------------------------------------------------------
// loop body 边驱动执行图（Phase 1：画布所见即所得）
// ---------------------------------------------------------------------------
//
// 循环体从「数组序执行、连线只管激活」改为「边驱动执行」——画出来就是跑出来
// （docs/specs/pipeline-dsl.md §5「执行序」）：
//
//   - 执行图 = body 成员边子图：迭代始于 loop 的 body 出边目标（多个入口按边序
//     先后），沿成员间边推进；when 标签在体内照常路由（condition true/false、
//     switch case、send 成功走空边、error→catch 子图由 tryCatch 内联执行）；
//   - 兼容开关：成员之间零边（旧图：只有 loop→member body 边 + 数组序）→ 走
//     数组序兼容路径（现状语义，零回归）；两种形态混用时：连通部分按边、孤立
//     成员按 with.body 数组序追加执行（去重）；
//   - catch 子图照旧（tryCatch 不动）、break/delay/断点续跑语义不变。
//
// with.body 保留为成员归属（校验闭包 / 兼容模式 / 孤立成员数组序用）；
// 边驱动模式下运行序不看数组。

// bodyGraph 是单个 loop 的 body 执行图（成员边 + 入口集 + 出口集）。
type bodyGraph struct {
	loopID   string
	members  []string       // with.body 成员（数组序：兼容路径与孤立成员回退用）
	memIdx   map[string]int // 成员 → with.body 数组下标
	defIdx   map[string]int // 成员 → 节点定义序（spec.Nodes 下标）
	defOrder []string       // 成员按节点定义序（mini-walk 扫描序）

	// 成员→成员边子图（双方都是该 loop 的 with.body 成员；不含 loop 出入口边；
	// 含 error/body 标签——error 边不参与走边激活，只作 tryCatch 触发与归属）。
	edges []core.EdgeSpec
	preds map[string][]core.EdgeSpec // 成员入边（成员→成员，spec.Edges 序）
	succs map[string][]core.EdgeSpec // 成员出边（switch 默认分支扫描用）

	connected map[string]bool          // 参与成员边的成员（"连通部分"）
	entryIdx  map[string]int           // 入口成员 → body 边序
	entries   []string                 // 入口：连通 ∧ loop body 出边目标 ∧ 零成员入边（body 边序）
	roots     []string                 // 连通 ∧ 零成员入边 ∧ 非入口（节点定义序）
	exits     []string                 // 出口：成员回连 loop 的边（视觉收尾标记；迭代在排空后收尾）
	entryEdge map[string]core.EdgeSpec // 入口对应的 loop body 边（execNode 的 act 上下文）

	edgeDriven bool // 存在成员→成员边 → 边驱动；零边 → 数组序兼容路径
}

// buildBodyGraph 构建一个 loop 的 body 执行图。
// members = with.body（成员归属）；成员边 = 两端都在 with.body 的边。
func buildBodyGraph(loop core.NodeSpec, w loopWith, nodes map[string]core.NodeSpec, defIdx map[string]int, specEdges []core.EdgeSpec) *bodyGraph {
	g := &bodyGraph{
		loopID:    loop.ID,
		memIdx:    map[string]int{},
		defIdx:    defIdx,
		preds:     map[string][]core.EdgeSpec{},
		succs:     map[string][]core.EdgeSpec{},
		connected: map[string]bool{},
		entryIdx:  map[string]int{},
		entryEdge: map[string]core.EdgeSpec{},
	}
	inBody := map[string]bool{}
	for i, b := range w.Body {
		if _, ok := nodes[b]; !ok {
			continue
		}
		if _, dup := g.memIdx[b]; dup {
			continue
		}
		g.members = append(g.members, b)
		g.memIdx[b] = i
		inBody[b] = true
	}
	g.defOrder = append([]string(nil), g.members...)
	sort.SliceStable(g.defOrder, func(i, j int) bool {
		return defIdx[g.defOrder[i]] < defIdx[g.defOrder[j]]
	})

	// 成员→成员边（含 error/body 标签；loop 出入口边天然排除——loop 不是成员）。
	for _, ed := range specEdges {
		if !inBody[ed.From] || !inBody[ed.To] {
			continue
		}
		g.edges = append(g.edges, ed)
		g.preds[ed.To] = append(g.preds[ed.To], ed)
		g.succs[ed.From] = append(g.succs[ed.From], ed)
		g.connected[ed.From] = true
		g.connected[ed.To] = true
	}

	// 入口/根/出口。
	for _, ed := range specEdges {
		switch {
		case ed.From == loop.ID && ed.When == "body" && inBody[ed.To]:
			// loop body 出边 = 入口候选（边序）。
			if _, ok := g.entryEdge[ed.To]; ok {
				continue // 去重，保留首条（边序）
			}
			g.entryEdge[ed.To] = ed
		case ed.To == loop.ID && inBody[ed.From]:
			g.exits = append(g.exits, ed.From) // 成员回连 loop：迭代收尾标记
		}
	}
	for _, m := range g.defOrder {
		if !g.connected[m] || len(g.preds[m]) > 0 {
			continue // 孤立成员（Phase C）或有成员入边（走 mini-walk 汇合）都不算入口
		}
		if _, ok := g.entryEdge[m]; ok {
			continue // 入口稍后按 body 边序排
		}
		g.roots = append(g.roots, m)
	}
	// 入口按 body 边序（spec.Edges 中 loop→成员 body 边的出现次序）。
	seen := map[string]bool{}
	for _, ed := range specEdges {
		if ed.From != loop.ID || ed.When != "body" || !inBody[ed.To] {
			continue
		}
		if !g.connected[ed.To] || len(g.preds[ed.To]) > 0 || seen[ed.To] {
			continue
		}
		seen[ed.To] = true
		g.entryIdx[ed.To] = len(g.entries)
		g.entries = append(g.entries, ed.To)
	}
	g.edgeDriven = len(g.edges) > 0
	return g
}

// bodyIterResult 是一次迭代体执行的结果（映射回 loop 节点结果）。
type bodyIterResult struct {
	wake   *time.Time // delay/send-await 挂起（loop 置 waiting，锚点不变）
	broke  bool       // break 触发：loop 提前成功收工
	bizErr error      // 业务失败：循环失败（loop 自己的 error 边仍可兜底）
	infra  error      // 基础设施错误：直接冒泡
}

func (r bodyIterResult) stopped() bool {
	return r.wake != nil || r.broke || r.bizErr != nil || r.infra != nil
}

// stepKey 排序键：入口（body 边序）→ 根（定义序）→ 其余（定义序）。
func (g *bodyGraph) waveLess(a, b string) bool {
	ga, ia := 2, g.defIdx[a]
	if _, ok := g.entryIdx[a]; ok {
		ga, ia = 0, g.entryIdx[a]
	} else if g.isRoot(a) {
		ga, ia = 1, g.defIdx[a]
	}
	gb, ib := 2, g.defIdx[b]
	if _, ok := g.entryIdx[b]; ok {
		gb, ib = 0, g.entryIdx[b]
	} else if g.isRoot(b) {
		gb, ib = 1, g.defIdx[b]
	}
	if ga != gb {
		return ga < gb
	}
	return ia < ib
}

func (g *bodyGraph) isRoot(m string) bool {
	for _, r := range g.roots {
		if r == m {
			return true
		}
	}
	return false
}

// readyWave 返回本批可推进的连通成员：无终态记录且全部成员前驱已在本迭代落定。
// 带 k 的 merge 特化（与顶层 walk 同步）：k 条入边分支已成功汇入或全部前驱
// 已终态即就绪，不必等满（提前成功语义）。
// 批内串行、按 waveLess 排序（同层多 ready 按节点定义序串行；入口按边序）。
func (g *bodyGraph) readyWave(e *exec, iter int) []string {
	var out []string
	for _, m := range g.defOrder {
		if !g.connected[m] {
			continue
		}
		if isTerminal(e.recs[recKey(m, iter)].Status) {
			continue
		}
		if k := e.mergeKOf(m); k > 0 {
			succ, _, allSettled := e.quorumBranches(m, iter)
			if len(succ) >= k || allSettled {
				out = append(out, m)
			}
			continue
		}
		settled := true
		for _, ed := range g.preds[m] {
			if !isTerminal(e.recs[recKey(ed.From, iter)].Status) {
				settled = false
				break
			}
		}
		if settled {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return g.waveLess(out[i], out[j]) })
	return out
}

// bodyEdgeActive 判定 body 成员边在本迭代是否激活（mini-walk 版 edgeActive）：
//   - 前驱 succeeded：空边与 body 边（画布脊柱）放行；condition 按 result 放行
//     true/false；switch 按 value 匹配 case，无 case 命中放行 default；
//   - 前驱 failed：不放行（"send 成功走空边"；error 边由 tryCatch 内联触发，
//     catch 子图照旧）；
//   - 前驱 skipped/等待中：不放行（跳过传播）。
func (e *exec) bodyEdgeActive(g *bodyGraph, ed core.EdgeSpec, iteration int) bool {
	rec := e.recs[recKey(ed.From, iteration)]
	src := e.nodes[ed.From]
	switch rec.Status {
	case core.NodeStatusSucceeded:
		switch {
		case ed.When == "" || ed.When == "body":
			return true
		case ed.When == "error" || ed.When == "done":
			return false
		case src.Type == TypeCondition:
			if ed.When != "true" && ed.When != "false" {
				return false
			}
			return recBool(rec, "result") == (ed.When == "true")
		case src.Type == TypeSwitch:
			return e.switchEdgeActiveIn(g.succs[ed.From], ed, rec)
		default:
			return false
		}
	}
	return false
}

// activation 返回成员在本迭代的激活入边（error 边除外）；nil = 无激活入边。
func (g *bodyGraph) activation(e *exec, m string, iter int) *core.EdgeSpec {
	preds := g.preds[m]
	for i := range preds {
		if e.bodyEdgeActive(g, preds[i], iter) {
			return &preds[i]
		}
	}
	return nil
}

// iterEdge 执行一次迭代的边驱动 mini-walk：
//
//  1. 失败记录重入（断点续跑：崩溃前失败未兜底完成的补跑 tryCatch）；
//  2. 波次推进：入口（body 边序）→ 根（定义序）→ 各层（定义序）；就绪判定 =
//     全部成员前驱在本迭代落定 + 任一入边激活且 when 匹配（与顶层 walk 同构）；
//     就绪未激活 → skipped（跳过传播）；多分支按定义序串行；
//  3. 数组序追加：孤立成员（零成员边）及边走不到的成员按 with.body 数组序执行
//     （去重：已有终态记录跳过）。
//
// 失败处理与数组序路径同构：接 error 兜底 → tryCatch 内联吸收、本迭代继续；
// 无兜底 / 双重故障 → 循环失败。break/delay/断点续跑语义不变。
func (e *exec) iterEdge(ctx context.Context, loop core.NodeSpec, g *bodyGraph, iter int, item any) bodyIterResult {
	caught := map[string]bool{}
	fail := func(id string) bodyIterResult {
		if !caught[id] {
			caught[id] = true
			// k 定数吸收（DSL §3「merge 节点」）：无 error 兜底、失败分支汇入
			// 带 k 的 merge → 不触发 catch、不炸迭代，由 merge 落终判。
			if e.quorumAbsorbed(id) {
				return bodyIterResult{}
			}
			wake, broke, cerr := e.tryCatch(ctx, id, iter, item, iter)
			switch {
			case cerr != nil:
				return bodyIterResult{bizErr: cerr}
			case broke:
				return bodyIterResult{broke: true}
			case wake != nil:
				return bodyIterResult{wake: wake}
			}
		}
		return bodyIterResult{}
	}
	step := func(id string, act *core.EdgeSpec) bodyIterResult {
		res := e.execNode(ctx, e.nodes[id], iter, item, iter, act)
		if res.err != nil {
			return bodyIterResult{infra: res.err}
		}
		if res.breakLoop {
			return bodyIterResult{broke: true}
		}
		if res.status == core.NodeStatusWaiting {
			w := res.wake
			return bodyIterResult{wake: &w}
		}
		if res.status == core.NodeStatusFailed {
			return fail(id)
		}
		return bodyIterResult{}
	}

	// 1) 失败记录重入：与数组序路径的 resume 语义一致（(node, iteration) 记录为准）。
	for _, id := range g.defOrder {
		if e.recs[recKey(id, iter)].Status == core.NodeStatusFailed {
			if r := fail(id); r.stopped() {
				return r
			}
		}
	}

	// 2) 波次推进（同层多 ready 按节点定义序串行——确定性优先，
	//    并行分支在迭代内顺序执行）。
	for {
		wave := g.readyWave(e, iter)
		if len(wave) == 0 {
			break
		}
		for _, m := range wave {
			rec := e.recs[recKey(m, iter)]
			if isTerminal(rec.Status) {
				continue // 本轮内已被 tryCatch 内联执行等落账，去重
			}
			act := g.activation(e, m, iter)
			if _, isEntry := g.entryIdx[m]; isEntry {
				if ed, ok := g.entryEdge[m]; ok {
					act = &ed // 入口由 loop body 边激活（迭代起点）
				}
			}
			if rec.Status == core.NodeStatusWaiting || rec.Status == core.NodeStatusRunning {
				// 断点续跑/等待续跑：记录为准，重新进入（delay/send-await 自行续期）。
				if r := step(m, act); r.stopped() {
					return r
				}
				continue
			}
			if len(g.preds[m]) > 0 && act == nil && !e.mergeNeedsVerdict(m, iter) {
				// 全部前驱落定但无入边激活 → 跳过（跳过传播，对齐顶层 walk）。
				// 带 k 的 merge 已有失败分支时不走跳过传播，由 merge 落终判。
				if err := e.writeNode(ctx, m, iter, core.NodeStatusSkipped, nil, ""); err != nil {
					return bodyIterResult{infra: err}
				}
				continue
			}
			if r := step(m, act); r.stopped() {
				return r
			}
		}
	}

	// 3) 数组序追加（孤立成员 + 环等边走不到的兜底），去重。
	for _, id := range g.members {
		if isTerminal(e.recs[recKey(id, iter)].Status) {
			continue
		}
		if r := step(id, nil); r.stopped() {
			return r
		}
	}
	return bodyIterResult{}
}

// iterArray 是兼容路径：成员之间零边（旧图）时按 with.body 数组序逐个执行
// （现状语义，零回归）。执行序由数组决定，连线只作校验闭包与 catch 传播。
func (e *exec) iterArray(ctx context.Context, loop core.NodeSpec, g *bodyGraph, iter int, item any) bodyIterResult {
	fail := func(id string) bodyIterResult {
		// k 定数吸收：无 error 兜底、失败分支汇入带 k 的 merge → 由 merge 终判。
		if e.quorumAbsorbed(id) {
			return bodyIterResult{}
		}
		wake, broke, cerr := e.tryCatch(ctx, id, iter, item, iter)
		switch {
		case cerr != nil:
			return bodyIterResult{bizErr: cerr}
		case broke:
			return bodyIterResult{broke: true}
		case wake != nil:
			return bodyIterResult{wake: wake}
		}
		return bodyIterResult{}
	}
	for _, bid := range g.members {
		brec := e.recs[recKey(bid, iter)]
		switch brec.Status {
		case core.NodeStatusSucceeded:
			continue // 不重复执行已完成节点
		case core.NodeStatusFailed:
			// 断点续跑重入：此前失败的节点若有 error 兜底 → 兜底吸收继续脊柱。
			if r := fail(bid); r.stopped() {
				return r
			}
			continue
		}
		res := e.execNode(ctx, e.nodes[bid], iter, item, iter, nil)
		if res.err != nil {
			return bodyIterResult{infra: res.err}
		}
		if res.breakLoop {
			return bodyIterResult{broke: true}
		}
		switch res.status {
		case core.NodeStatusWaiting:
			w := res.wake
			return bodyIterResult{wake: &w}
		case core.NodeStatusFailed:
			// 语义（对齐顶层 walk 的 error 吸收）：失败节点接了 error 兜底
			// → 跑兜底分支，视为本迭代已处理，继续脊柱；无兜底才炸循环。
			if r := fail(bid); r.stopped() {
				return r
			}
		}
	}
	return bodyIterResult{}
}
