package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
)

// Runner 是 Pipeline DSL 执行器：阻塞轮询认领到期运行并执行（仿 engine.Worker.Run）。
type Runner struct {
	st      store.Store
	plugins *plugin.Registry
	m       obs.Metrics
	log     *slog.Logger

	// MaxAttempts 控制 send 节点动态展开的 outbox 行的 max_attempts（默认 5，<=0 按 5）。
	MaxAttempts int
}

// NewRunner 组装执行器。m 为 nil 时用 obs.Nop()，log 为 nil 时用 slog.Default()。
// run 级指标暂无专用出口（obs.Metrics 仅有投递维度），保持 Nop 可跑，见汇报取舍。
func NewRunner(st store.Store, plugins *plugin.Registry, m obs.Metrics, log *slog.Logger) *Runner {
	if m == nil {
		m = obs.Nop()
	}
	if log == nil {
		log = slog.Default()
	}
	return &Runner{st: st, plugins: plugins, m: m, log: log, MaxAttempts: defaultMaxAttempts}
}

func (r *Runner) maxAttempts() int {
	if r.MaxAttempts <= 0 {
		return defaultMaxAttempts
	}
	return r.MaxAttempts
}

// instanceOwner 生成本进程的租约持有者标识。
func instanceOwner() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("flow-%s-%d", host, os.Getpid())
}

// Run 阻塞轮询：ClaimRuns → 执行到期运行直到等待/完成，循环至 ctx 取消。
func (r *Runner) Run(ctx context.Context, poll time.Duration) error {
	if poll <= 0 {
		poll = defaultPoll
	}
	owner := instanceOwner()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		batch, err := r.st.ClaimRuns(ctx, owner, time.Now(), runLease, claimBatch)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			r.log.Error("flow: 认领运行失败", "err", err)
		}
		for _, run := range batch {
			if err := r.Execute(ctx, run); err != nil && ctx.Err() == nil {
				r.log.Error("flow: 执行运行失败", "run", run.ID, "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// StartRun 创建运行（status=queued）供 engine 入队时调用。spec 先过 Validate 再快照入 run 行。
func StartRun(ctx context.Context, st store.Store, routeID, messageID string, spec core.PipelineSpec, input Input) (store.RunRecord, error) {
	if err := Validate(spec); err != nil {
		return store.RunRecord{}, fmt.Errorf("flow: 工作流校验失败: %w", err)
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return store.RunRecord{}, fmt.Errorf("flow: 序列化运行规格: %w", err)
	}
	inputJSON, err := json.Marshal(input)
	if err != nil {
		return store.RunRecord{}, fmt.Errorf("flow: 序列化运行输入: %w", err)
	}
	now := time.Now()
	rec := store.RunRecord{
		ID:        core.NewID("run"),
		RouteID:   routeID,
		MessageID: messageID,
		Spec:      specJSON,
		Input:     inputJSON,
		Status:    core.RunStatusQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.CreateRun(ctx, rec); err != nil {
		return rec, fmt.Errorf("flow: 创建运行 %s: %w", rec.ID, err)
	}
	return rec, nil
}

// Execute 执行单个运行（含断点续跑；Run() 内部调用；导出供测试/手动驱动）。
// 已有终态节点记录不重复执行；waiting 节点（delay/send-await）重新进入等待判定。
//
// 返回约定：run 到达业务终态（succeeded/failed）或挂起（waiting）均返回 nil
// （状态以 run 行为准）；仅基础设施错误与 ctx 取消返回 error。
func (r *Runner) Execute(ctx context.Context, run store.RunRecord) error {
	spec, err := decodeSpec(run.Spec)
	if err == nil {
		err = Validate(spec)
	}
	if err != nil {
		r.setRun(ctx, &run, core.RunStatusFailed, fmt.Sprintf("工作流校验失败: %v", err), nil)
		return fmt.Errorf("flow: 运行 %s: %w", run.ID, err)
	}
	var input Input
	if len(run.Input) > 0 {
		if uerr := json.Unmarshal(run.Input, &input); uerr != nil {
			r.setRun(ctx, &run, core.RunStatusFailed, fmt.Sprintf("运行输入解析失败: %v", uerr), nil)
			return fmt.Errorf("flow: 运行 %s 输入: %w", run.ID, uerr)
		}
	}

	var recs []store.NodeRunRecord
	if recs, err = r.st.ListNodeRuns(ctx, run.ID); err != nil {
		return fmt.Errorf("flow: 读取运行 %s 节点记录: %w", run.ID, err)
	}

	e := newExec(r, &run, spec, input, recs, false)
	// 续租 + 置 running（断点续跑锚点：已有节点记录在 walk 中跳过）。
	if err := e.writeRun(ctx, core.RunStatusRunning, "", nil); err != nil {
		return err
	}
	return e.walk(ctx)
}

// setRun 更新运行行（失败路径用）。
func (r *Runner) setRun(ctx context.Context, run *store.RunRecord, status, errMsg string, wake *time.Time) {
	now := time.Now()
	run.Status = status
	run.Error = errMsg
	run.WakeAt = wake
	run.UpdatedAt = now
	if err := r.st.UpdateRun(ctx, *run); err != nil {
		r.log.Error("flow: 更新运行状态失败", "run", run.ID, "err", err)
	}
}

// decodeSpec 解析运行规格快照：兼容裸 PipelineSpec 与 DSL 顶层文档
// （{"apiVersion":...,"spec":{...}} 包裹）两种形态。
func decodeSpec(raw json.RawMessage) (core.PipelineSpec, error) {
	var spec core.PipelineSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return spec, fmt.Errorf("解析 PipelineSpec: %w", err)
	}
	if len(spec.Nodes) > 0 {
		return spec, nil
	}
	var wrap struct {
		Spec *core.PipelineSpec `json:"spec"`
	}
	if err := json.Unmarshal(raw, &wrap); err == nil && wrap.Spec != nil {
		return *wrap.Spec, nil
	}
	return spec, nil
}

// ---------------------------------------------------------------------------
// 执行器运行时状态
// ---------------------------------------------------------------------------

// exec 是单次执行的运行时状态。
type exec struct {
	r       *Runner
	st      store.Store
	plugins *plugin.Registry
	log     *slog.Logger
	dry     bool

	run   *store.RunRecord
	spec  core.PipelineSpec
	input Input

	// recs：节点运行记录（key = nodeID|iteration），断点续跑的唯一依据。
	recs map[string]store.NodeRunRecord

	// 图索引。
	nodes    map[string]core.NodeSpec
	bodyOf   map[string]string          // body 成员与 catch 子图 → 所属 loop 节点 ID
	preds    map[string][]core.EdgeSpec // 求值图入边（body/catch 子图除外）
	succs    map[string][]core.EdgeSpec // 求值图出边（body/catch 子图除外）
	allSuccs map[string][]core.EdgeSpec // 全量出边（tryCatch 兜底传播用）
	extras   []string                   // loop.as 自定义绑定名（编译缓存键）
	asOf     map[string]string          // loop 节点 ID → 绑定名（默认 item）
	deferred map[string]bool            // 本 Execute 已确认仍在等待的节点

	// bodyGraphs 是每个 loop 的 body 边驱动执行图（Phase 1 画布所见即所得）。
	bodyGraphs map[string]*bodyGraph

	parked bool
	wake   time.Time
	failed bool

	wouldSend map[string][]string // dry：节点 → 将投递的渠道 ID

	// overrides 是干跑注入的节点模拟结果（nodeID → 注入）；非 dry 运行恒为空。
	overrides map[string]NodeOverride

	deadline  time.Time
	lastRenew time.Time
}

func newExec(r *Runner, run *store.RunRecord, spec core.PipelineSpec, input Input, recs []store.NodeRunRecord, dry bool) *exec {
	e := &exec{
		r: r, st: r.st, plugins: r.plugins, log: r.log, dry: dry,
		run: run, spec: spec, input: input,
		recs:       make(map[string]store.NodeRunRecord, len(recs)),
		nodes:      make(map[string]core.NodeSpec, len(spec.Nodes)),
		bodyOf:     map[string]string{},
		preds:      map[string][]core.EdgeSpec{},
		succs:      map[string][]core.EdgeSpec{},
		allSuccs:   map[string][]core.EdgeSpec{},
		asOf:       map[string]string{},
		deferred:   map[string]bool{},
		bodyGraphs: map[string]*bodyGraph{},
		wouldSend:  map[string][]string{},
	}
	for _, rec := range recs {
		e.recs[recKey(rec.NodeID, rec.Iteration)] = rec
	}
	for _, n := range spec.Nodes {
		e.nodes[n.ID] = n
	}
	// body 归属与 loop 绑定名。
	for _, n := range spec.Nodes {
		if n.Type != TypeLoop {
			continue
		}
		var w loopWith
		_ = json.Unmarshal(n.With, &w)
		as := w.As
		if as == "" {
			as = "item"
		}
		e.asOf[n.ID] = as
		for _, b := range w.Body {
			if _, ok := e.nodes[b]; ok && e.bodyOf[b] == "" {
				e.bodyOf[b] = n.ID
			}
		}
		// catch 子图：body 成员 error 边的目标及其下游同样归 loop 驱动
		// （不参与 walk 独立调度 —— 否则兜底 send 会开跑就发一遍），
		// 失败时由 execLoop 的 tryCatch 内联执行吸收。
		q := []string{}
		for _, ed := range spec.Edges {
			if e.bodyOf[ed.From] == n.ID && ed.When == "error" {
				q = append(q, ed.To)
			}
		}
		for len(q) > 0 {
			id := q[0]
			q = q[1:]
			if id == n.ID {
				continue // 回连 loop = 迭代收尾
			}
			if _, ok := e.nodes[id]; !ok || e.bodyOf[id] != "" {
				continue
			}
			e.bodyOf[id] = n.ID
			for _, ed := range spec.Edges {
				if ed.From == id {
					q = append(q, ed.To)
				}
			}
		}
	}
	// 全量出边（含 body/catch 子图）：tryCatch 兜底传播用。
	for _, ed := range spec.Edges {
		e.allSuccs[ed.From] = append(e.allSuccs[ed.From], ed)
	}
	// body 执行图（边驱动 mini-walk 用）：节点定义序 + 每 loop 一张。
	defIdx := make(map[string]int, len(spec.Nodes))
	for i, n := range spec.Nodes {
		defIdx[n.ID] = i
	}
	for _, n := range spec.Nodes {
		if n.Type != TypeLoop {
			continue
		}
		var w loopWith
		_ = json.Unmarshal(n.With, &w)
		e.bodyGraphs[n.ID] = buildBodyGraph(n, w, e.nodes, defIdx, spec.Edges)
	}
	// 求值图：body/catch 子图由 loop 驱动，不参与前驱/激活判定。
	for _, ed := range spec.Edges {
		if e.bodyOf[ed.From] != "" || e.bodyOf[ed.To] != "" {
			continue
		}
		e.preds[ed.To] = append(e.preds[ed.To], ed)
		e.succs[ed.From] = append(e.succs[ed.From], ed)
	}
	e.extras = sortedExtras(spec)

	dur := defaultDeadline
	if spec.Limits.Deadline != "" {
		if d, err := time.ParseDuration(spec.Limits.Deadline); err == nil && d > 0 {
			dur = d
		}
	}
	e.deadline = run.CreatedAt.Add(dur)
	e.lastRenew = time.Now()
	return e
}

// recKey 节点记录幂等键：(run_id, node_id, iteration)。
func recKey(nodeID string, iteration int) string {
	return fmt.Sprintf("%s|%d", nodeID, iteration)
}

func isTerminal(status string) bool {
	return status == core.NodeStatusSucceeded ||
		status == core.NodeStatusFailed ||
		status == core.NodeStatusSkipped
}

// recMap 把节点记录 Output 解析为 map。
func recMap(rec store.NodeRunRecord) map[string]any {
	if len(rec.Output) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Output, &m); err != nil {
		return nil
	}
	return m
}

// recBool 读取记录 output 中的 bool 字段（condition 的 result）。
func recBool(rec store.NodeRunRecord, field string) bool {
	m := recMap(rec)
	if m == nil {
		return false
	}
	b, _ := m[field].(bool)
	return b
}

// recString 读取记录 output 中的字符串字段（switch 的 value）。
func recString(rec store.NodeRunRecord, field string) string {
	m := recMap(rec)
	if m == nil {
		return ""
	}
	s, _ := m[field].(string)
	return s
}

// nodeOutput 取节点输出（按记录 Output 反序列化）。
func (e *exec) nodeOutput(nodeID string, iteration int) any {
	rec := e.recs[recKey(nodeID, iteration)]
	if len(rec.Output) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(rec.Output, &v); err != nil {
		return nil
	}
	return v
}

// predNodes 返回节点求值入边的来源节点 ID（去重、排序，保证确定性）。
func (e *exec) predNodes(nodeID string) []string {
	seen := map[string]bool{}
	var out []string
	for _, ed := range e.preds[nodeID] {
		if !seen[ed.From] {
			seen[ed.From] = true
			out = append(out, ed.From)
		}
	}
	sort.Strings(out)
	return out
}

// nodeIterOf 返回节点记录的迭代键：body 节点用所属迭代，顶层用 -1。
func (e *exec) nodeIterOf(nodeID string, iteration int) int {
	if iteration >= 0 && e.bodyOf[nodeID] != "" {
		return iteration
	}
	return -1
}

// predNodesIter 返回节点在指定迭代的求值前驱：body 节点取成员子图前驱
// （同 loop 子图、同迭代求值，画出来就是跑出来），顶层节点取求值图前驱。
func (e *exec) predNodesIter(nodeID string, iteration int) []string {
	if iteration >= 0 && e.bodyOf[nodeID] != "" {
		seen := map[string]bool{}
		var out []string
		for _, ed := range e.spec.Edges {
			if ed.To != nodeID || ed.From == e.bodyOf[nodeID] {
				continue // 后者排除所属 loop 的入口边
			}
			if e.bodyOf[ed.From] != e.bodyOf[nodeID] {
				continue
			}
			if !seen[ed.From] {
				seen[ed.From] = true
				out = append(out, ed.From)
			}
		}
		sort.Strings(out)
		return out
	}
	return e.predNodes(nodeID)
}

// hasErrorEdge 节点是否有 error 出边（失败被 error 分支吸收的依据）。
func (e *exec) hasErrorEdge(nodeID string) bool {
	for _, ed := range e.succs[nodeID] {
		if ed.When == "error" {
			return true
		}
	}
	return false
}

// ready 节点全部前驱已终态（body 节点由 loop 驱动，恒不进入求值图）。
// 带 k 的 merge 特化（DSL §3「merge 节点」）：k 条入边分支已成功汇入
// 或全部前驱已终态即触发——不必等满（提前成功语义）；普通 merge 判定不变。
func (e *exec) ready(nodeID string) bool {
	if k := e.mergeKOf(nodeID); k > 0 {
		if succ, _, _ := e.quorumBranches(nodeID, -1); len(succ) >= k {
			return true
		}
	}
	for _, ed := range e.preds[nodeID] {
		rec := e.recs[recKey(ed.From, -1)]
		if !isTerminal(rec.Status) {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// merge k 定数（quorum）判定
// ---------------------------------------------------------------------------

// mergeKOf 返回节点的 k 定数（非 merge 或 k<=0 → 0）。
func (e *exec) mergeKOf(nodeID string) int {
	n, ok := e.nodes[nodeID]
	if !ok || n.Type != TypeMerge {
		return 0
	}
	return mergeK(n)
}

// quorumBranches 统计 merge 在本迭代的入边分支状态（分支 = 入边来源节点，
// predNodesIter 已去重升序，故两个列表天然按节点 id 升序）：
//   - succeeded：源节点 succeeded 且入边被激活（数据真实汇入；condition/switch
//     未走中的标签边不算汇入）——计入定数；
//   - failed：源节点 failed（分支失败是定数 merge 的一等输入）；
//   - allSettled：全部分支已终态（succeeded/failed/skipped；waiting/未启动不算）。
func (e *exec) quorumBranches(mergeID string, iteration int) (succeeded, failed []string, allSettled bool) {
	succeeded, failed = []string{}, []string{}
	allSettled = true
	for _, p := range e.predNodesIter(mergeID, iteration) {
		rec := e.recs[recKey(p, e.nodeIterOf(p, iteration))]
		switch {
		case e.mergeBranchDelivered(mergeID, p, iteration):
			succeeded = append(succeeded, p)
		case rec.Status == core.NodeStatusFailed:
			failed = append(failed, p)
		}
		if !isTerminal(rec.Status) {
			allSettled = false
		}
	}
	return succeeded, failed, allSettled
}

// mergeBranchDelivered 判定 merge 的一条入边分支（源 srcID）已成功汇入：
// 源节点 succeeded 且 srcID→merge 至少一条入边在本迭代激活。
func (e *exec) mergeBranchDelivered(mergeID, srcID string, iteration int) bool {
	if e.recs[recKey(srcID, e.nodeIterOf(srcID, iteration))].Status != core.NodeStatusSucceeded {
		return false
	}
	inBody := iteration >= 0 && e.bodyOf[mergeID] != ""
	var g *bodyGraph
	if inBody {
		g = e.bodyGraphs[e.bodyOf[mergeID]]
	}
	for _, ed := range e.spec.Edges {
		if ed.From != srcID || ed.To != mergeID {
			continue
		}
		if inBody {
			if e.bodyEdgeActive(g, ed, iteration) {
				return true
			}
		} else if e.edgeActive(ed, iteration) {
			return true
		}
	}
	return false
}

// quorumHasFailed 判定 merge 是否已有失败分支（定数语义必须落终判而非跳过传播）。
func (e *exec) quorumHasFailed(mergeID string, iteration int) bool {
	for _, p := range e.predNodesIter(mergeID, iteration) {
		if e.recs[recKey(p, e.nodeIterOf(p, iteration))].Status == core.NodeStatusFailed {
			return true
		}
	}
	return false
}

// mergeNeedsVerdict：带 k 的 merge 已有失败分支 → 必须由 merge 落终判
// （成功/失败/错误文本），不能走"无入边激活 → skipped"的跳过传播。
func (e *exec) mergeNeedsVerdict(mergeID string, iteration int) bool {
	return e.mergeKOf(mergeID) > 0 && e.quorumHasFailed(mergeID, iteration)
}

// hasErrorOut 节点是否有 error 出边（含 body/catch 子图；hasErrorEdge 仅覆盖求值图）。
func (e *exec) hasErrorOut(nodeID string) bool {
	for _, ed := range e.allSuccs[nodeID] {
		if ed.When == "error" {
			return true
		}
	}
	return false
}

// quorumFeedsMerge 判定节点是否至少一条数据出边指向带 k 的 merge（它是某定数
// merge 的入边分支）。分支失败是定数 merge 的一等输入（output.failed 即这些分支）。
func (e *exec) quorumFeedsMerge(nodeID string) bool {
	for _, ed := range e.allSuccs[nodeID] {
		if ed.When == "error" {
			continue
		}
		if e.mergeKOf(ed.To) > 0 {
			return true
		}
	}
	return false
}

// quorumAbsorbed 判定节点失败是否被下游 k 定数 merge 吸收：无 error 兜底出边
// （有 error 边照旧走 error 兜底，既有语义不变）、且至少汇入一个带 k 的 merge。
// 被吸收的失败不再直接判运行/迭代失败，由 merge 出终判（DSL §3「merge 节点」）。
func (e *exec) quorumAbsorbed(nodeID string) bool {
	return !e.hasErrorOut(nodeID) && e.quorumFeedsMerge(nodeID)
}

// activatedIn 返回节点被激活的一条入边（error-handler 上下文用）；nil = 无激活入边。
func (e *exec) activatedIn(nodeID string, iteration int) *core.EdgeSpec {
	preds := e.preds[nodeID]
	for i := range preds {
		if e.edgeActive(preds[i], iteration) {
			return &preds[i]
		}
	}
	return nil
}

// edgeActive 判定求值边是否被激活：
//   - 前驱 succeeded：空标签恒放行；condition 按 result 放行 true/false；
//     switch 按 value 匹配 case 键，无 case 命中时放行 default；loop 放行 done；
//   - 前驱 failed：仅 "error" 边激活；skipped/等待中：不激活（跳过传播）。
func (e *exec) edgeActive(ed core.EdgeSpec, iteration int) bool {
	srcIter := -1
	if e.bodyOf[ed.From] != "" {
		srcIter = iteration
	}
	rec := e.recs[recKey(ed.From, srcIter)]
	src := e.nodes[ed.From]
	switch rec.Status {
	case core.NodeStatusFailed:
		return ed.When == "error"
	case core.NodeStatusSucceeded:
		switch {
		case ed.When == "":
			return true
		case ed.When == "error" || ed.When == "body":
			return false
		case ed.When == "done":
			return src.Type == TypeLoop
		case src.Type == TypeCondition:
			if ed.When != "true" && ed.When != "false" {
				return false
			}
			return recBool(rec, "result") == (ed.When == "true")
		case src.Type == TypeSwitch:
			return e.switchEdgeActive(ed, rec)
		default:
			return false
		}
	}
	return false
}

// switchEdgeActive：case 键命中则放行；无任何 case 边命中时放行 "default" 边。
func (e *exec) switchEdgeActive(ed core.EdgeSpec, rec store.NodeRunRecord) bool {
	return e.switchEdgeActiveIn(e.succs[rec.NodeID], ed, rec)
}

// switchEdgeActiveIn：switchEdgeActive 的子图版（succs 传成员出边或求值图出边）。
func (e *exec) switchEdgeActiveIn(succs []core.EdgeSpec, ed core.EdgeSpec, rec store.NodeRunRecord) bool {
	val := recString(rec, "value")
	if ed.When == val {
		return true
	}
	if ed.When != "default" {
		return false
	}
	for _, other := range succs {
		switch other.When {
		case "", "default", "error", "body", "done":
			continue
		}
		if other.When == val {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// 持久化
// ---------------------------------------------------------------------------

// writeNode 幂等写入节点记录（dry 模式只留内存）。output 为 nil 表示不改已有 Output。
func (e *exec) writeNode(ctx context.Context, nodeID string, iteration int, status string, output any, errMsg string) error {
	key := recKey(nodeID, iteration)
	rec := e.recs[key]
	now := time.Now()
	if rec.ID == "" {
		rec = store.NodeRunRecord{
			ID:        core.NewID("nr"),
			RunID:     e.run.ID,
			NodeID:    nodeID,
			Iteration: iteration,
			StartedAt: &now,
		}
	}
	rec.Status = status
	rec.Error = errMsg
	rec.UpdatedAt = now
	if output != nil {
		b, err := json.Marshal(output)
		if err != nil {
			return fmt.Errorf("flow: 序列化节点 %s 输出: %w", nodeID, err)
		}
		rec.Output = b
	}
	if isTerminal(status) {
		fin := now
		rec.FinishedAt = &fin
	}
	if !e.dry {
		if err := e.st.UpsertNodeRun(ctx, rec); err != nil {
			return fmt.Errorf("flow: 写入节点 %s 运行记录: %w", nodeID, err)
		}
	}
	e.recs[key] = rec
	return nil
}

// writeRun 更新运行行（状态/错误/唤醒/租约一体）。dry 模式跳过。
// 租约仅在 running 时持有；waiting/终态释放租约，保证 WakeAt 到期可被
// ClaimRuns 及时认领（否则要等租约过期才唤醒）。
func (e *exec) writeRun(ctx context.Context, status, errMsg string, wake *time.Time) error {
	if e.dry {
		return nil
	}
	now := time.Now()
	e.run.Status = status
	e.run.Error = errMsg
	e.run.WakeAt = wake
	e.run.UpdatedAt = now
	if status == core.RunStatusRunning {
		lease := now.Add(runLease)
		e.run.LeaseOwner = instanceOwner()
		e.run.LeaseUntil = &lease
		e.lastRenew = now
	} else {
		e.run.LeaseOwner = ""
		e.run.LeaseUntil = nil
	}
	if err := e.st.UpdateRun(ctx, *e.run); err != nil {
		return fmt.Errorf("flow: 更新运行 %s: %w", e.run.ID, err)
	}
	return nil
}

// maybeRenew 长执行中的租约续期。
func (e *exec) maybeRenew(ctx context.Context) {
	if e.dry || time.Since(e.lastRenew) < renewEvery {
		return
	}
	e.lastRenew = time.Now()
	lease := e.lastRenew.Add(runLease)
	e.run.LeaseUntil = &lease
	e.run.UpdatedAt = e.lastRenew
	if err := e.st.UpdateRun(ctx, *e.run); err != nil {
		e.log.Warn("flow: 运行续租失败", "run", e.run.ID, "err", err)
	}
}

// failRun 落账运行失败（Error 带原因）。
func (e *exec) failRun(ctx context.Context, reason string) error {
	e.failed = true
	return e.writeRun(ctx, core.RunStatusFailed, reason, nil)
}

// ---------------------------------------------------------------------------
// 图求值
// ---------------------------------------------------------------------------

// walk 驱动图求值直到：全部节点终态（run succeeded）/ 需要等待（run waiting）/
// 失败（run failed）/ ctx 取消。返回 error 仅为基础设施错误或 ctx 取消。
func (e *exec) walk(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if time.Now().After(e.deadline) {
			return e.failRun(ctx, "运行超过 deadline")
		}
		e.maybeRenew(ctx)

		progress := false
		for _, n := range e.spec.Nodes {
			if e.bodyOf[n.ID] != "" {
				continue // body 节点由 loop 内联驱动
			}
			if e.deferred[n.ID] {
				continue // 本 Execute 已确认等待，不再重复轮询
			}
			rec := e.recs[recKey(n.ID, -1)]
			if isTerminal(rec.Status) {
				// 断点续跑：失败记录若无 error 边/下游 k 定数 merge 吸收 → 运行失败
				// （含崩溃前未落账的情况）。
				if rec.Status == core.NodeStatusFailed && !e.hasErrorEdge(n.ID) && !e.quorumAbsorbed(n.ID) {
					return e.failRun(ctx, fmt.Sprintf("节点 %s 失败: %s", n.ID, rec.Error))
				}
				continue
			}
			if !e.ready(n.ID) {
				continue
			}
			act := e.activatedIn(n.ID, -1)
			if len(e.preds[n.ID]) > 0 && act == nil && !e.mergeNeedsVerdict(n.ID, -1) {
				// 无入边被激活 → 跳过（跳过传播由终态记录自然延续）。
				// 带 k 的 merge 已有失败分支时不走跳过传播，由 merge 落终判。
				if err := e.writeNode(ctx, n.ID, -1, core.NodeStatusSkipped, nil, ""); err != nil {
					return err
				}
				progress = true
				continue
			}
			res := e.execNode(ctx, n, -1, nil, 0, act)
			if res.err != nil {
				return res.err
			}
			switch res.status {
			case core.NodeStatusWaiting:
				// 继续处理其余就绪节点（分支互不阻塞），最后统一挂起。
				e.deferred[n.ID] = true
				e.parked = true
				if e.wake.IsZero() || res.wake.Before(e.wake) {
					e.wake = res.wake
				}
			default:
				progress = true
				if res.status == core.NodeStatusFailed && !e.hasErrorEdge(n.ID) && !e.quorumAbsorbed(n.ID) {
					return e.failRun(ctx, fmt.Sprintf("节点 %s 失败: %s", n.ID, res.errMsg))
				}
			}
		}

		if e.failed {
			return nil
		}
		if e.parked {
			if e.wake.After(e.deadline) {
				return e.failRun(ctx, "等待唤醒时间超出运行 deadline")
			}
			return e.writeRun(ctx, core.RunStatusWaiting, "", &e.wake)
		}
		if e.allTerminal() {
			return e.writeRun(ctx, core.RunStatusSucceeded, "", nil)
		}
		if !progress {
			// Validate 已拒绝环，此处兜底防挂死。
			return e.failRun(ctx, "图执行停滞（存在环或不可达节点）")
		}
	}
}

// allTerminal 全部非 body 节点均已终态。
func (e *exec) allTerminal() bool {
	for _, n := range e.spec.Nodes {
		if e.bodyOf[n.ID] != "" {
			continue
		}
		if !isTerminal(e.recs[recKey(n.ID, -1)].Status) {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// 表达式 / 模板环境
// ---------------------------------------------------------------------------

// env 构造表达式环境：payload、variables、params、target、item、index、nodes。
// params = payload 覆盖声明的 ParamSpec 默认值；loop.as 自定义绑定名与 item 同值。
func (e *exec) env(nodeID string, item any, index int) map[string]any {
	params := make(map[string]any, len(e.input.Payload)+len(e.input.Params)+len(e.spec.Params))
	for k, v := range e.input.Payload {
		params[k] = v
	}
	// 显式控制参数覆盖 payload 派生值。
	for k, v := range e.input.Params {
		params[k] = v
	}
	// spec.params 默认值只补缺。
	for _, p := range e.spec.Params {
		if _, ok := params[p.Name]; !ok && p.Default != nil {
			params[p.Name] = p.Default
		}
	}
	env := map[string]any{
		"payload":   e.input.Payload,
		"variables": e.input.Variables,
		"params":    params,
		"priority":  e.input.Priority,
		"target":    e.input.Targets,
		"item":      item,
		"index":     index,
		"nodes":     e.nodesOutputs(),
	}
	// loop 绑定名别名（vars[as] = item）。
	if loopID := e.bodyOf[nodeID]; loopID != "" {
		if as := e.asOf[loopID]; as != "" && as != "item" {
			env[as] = item
		}
	}
	return env
}

// nodesOutputs 组装 nodes 环境（map[nodeID]output，取最新迭代的输出）。
func (e *exec) nodesOutputs() map[string]any {
	best := map[string]int{}
	for _, rec := range e.recs {
		if len(rec.Output) == 0 {
			continue
		}
		if prev, ok := best[rec.NodeID]; ok && prev > rec.Iteration {
			continue
		}
		best[rec.NodeID] = rec.Iteration
	}
	out := make(map[string]any, len(best))
	for _, rec := range e.recs {
		if len(rec.Output) == 0 {
			continue
		}
		if best[rec.NodeID] != rec.Iteration {
			continue
		}
		var v any
		if err := json.Unmarshal(rec.Output, &v); err == nil {
			if m, ok := v.(map[string]any); ok {
				// 兼容两种引用：nodes.<id>.<字段> 与 nodes.<id>.output.<字段>（浅拷贝防递归）。
				alias := make(map[string]any, len(m)+1)
				for k, val := range m {
					alias[k] = val
				}
				alias["output"] = m
				v = alias
			}
			out[rec.NodeID] = v
		}
	}
	return out
}

// templateData 模板上下文：payload/variables/nodes/item（及 params/target/index）。
func (e *exec) templateData(nodeID string, item any, index int) map[string]any {
	return e.env(nodeID, item, index)
}

// mergeOutputs 按前驱 ID 归并前驱输出（确定性、不丢信息）。
// iteration：body 前驱取同迭代记录，顶层前驱取 -1。
func (e *exec) mergeOutputs(predIDs []string, iteration int) map[string]any {
	out := make(map[string]any, len(predIDs))
	for _, id := range predIDs {
		out[id] = e.nodeOutput(id, e.nodeIterOf(id, iteration))
	}
	return out
}
