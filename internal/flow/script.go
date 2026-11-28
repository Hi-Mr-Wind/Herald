package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// script 节点沙箱（DSL §3「script 节点」）：节点内跑一段 JS 做纯数据处理。
//
// 边界（与插件脚本运行时 ADR-0002 是两套沙箱，不复用宿主能力）：
//   - 纯计算：不注入 http/crypto/template 等任何 host 能力，只有与表达式
//     环境同形的只读绑定（payload/variables/params/priority/target/item/index/nodes）；
//   - 每次执行全新 goja VM（无跨执行状态、VM 不逃逸），编译结果按 source
//     全局缓存（编译一次，Run 多次）；
//   - 稳定性：超时 goja Interrupt 强制中断（缺省 2s、硬顶 30s、
//     limits.maxScriptMs 可收紧）；panic recover 转节点失败；调用深度限
//     1024（无限递归 → 栈溢出转节点失败）；eval/Function 动态代码入口移除，
//     多段/无限循环由超时兜底；
//   - 性能护栏：返回值必须 JSON 可序列化（对象/数组/标量），序列化后 ≤64KB。
const (
	// defaultScriptTimeoutMs 是 with.timeout_ms 缺省超时。
	defaultScriptTimeoutMs = 2000
	// maxScriptTimeoutMs 是超时硬顶（with.timeout_ms 与 limits.maxScriptMs 的合法上限）。
	maxScriptTimeoutMs = 30000
	// maxScriptOutputBytes 是节点输出序列化后的大小上限（64KB）。
	maxScriptOutputBytes = 64 * 1024
	// scriptMaxCallDepth 是 JS 调用栈深度上限（无限递归转栈溢出失败）。
	scriptMaxCallDepth = 1024
)

// 中断哨兵：vm.Interrupt 携带，JS try/catch 不可捕获，必然中断脚本。
var (
	errScriptTimeout   = errors.New("script: 执行超时")
	errScriptCancelled = errors.New("script: 执行被取消")
)

// —— apply：「应用到消息」语义（DSL §3「script 节点」）——
//
// with.apply=true 时，返回值含保留键 payload / variables 则应用为**消息上下文**：
// 后续节点的表达式/脚本绑定看到新值，send 发出去的内容也用新 payload/variables
// （消息记录同步更新——历史"所见即所发"）；其他键照旧是节点输出。
// 保留键从节点输出中消费（apply 只吞这两个键，防业务字段被误吞的对偶）。
// 作用域是**消息级**：fanout 分支里 apply 影响后续所有发送（非分支局部）；
// 同消息并发 apply 为 last-write-wins（后写覆盖）。缺省 apply=false = 纯计算。
const (
	applyKeyPayload   = "payload"
	applyKeyVariables = "variables"
)

// —— 编译缓存（性能：同 source 只编译一次，执行期复用 *goja.Program）——

var (
	scriptCacheMu sync.Mutex
	scriptCache   = map[string]*goja.Program{}
	// scriptCompiledTotal 是实际触发 goja.Compile 的次数（缓存未命中），
	// 供测试断言缓存命中；缓存命中不计数。
	scriptCompiledTotal atomic.Int64
)

// compileScript 编译脚本源码（带全局缓存）。源码包一层函数体以支持顶层
// return；包裹不引入换行，编译错误的行号与用户源码一致。
func compileScript(source string) (*goja.Program, error) {
	scriptCacheMu.Lock()
	defer scriptCacheMu.Unlock()
	if p, ok := scriptCache[source]; ok {
		return p, nil
	}
	wrapped := `function __script__(){"use strict";` + source + "\n}__script__()"
	prog, err := goja.Compile("script", wrapped, false)
	if err != nil {
		return nil, fmt.Errorf("脚本编译失败: %w", err)
	}
	scriptCompiledTotal.Add(1)
	scriptCache[source] = prog
	return prog, nil
}

// scriptPrologueSrc 是每次执行前的沙箱预置：把 __script_env（env 的 JSON
// 文本）解析为普通 JS 对象、深冻结后以只读全局绑定注入（与表达式环境同形），
// 随后删除临时全局与 eval/Function 动态代码入口。
const scriptPrologueSrc = `(function () {
  var env = JSON.parse(__script_env);
  delete globalThis.__script_env;
  function freeze(v) {
    if (v === null || typeof v !== "object" || Object.isFrozen(v)) { return; }
    Object.freeze(v);
    var ks = Object.keys(v);
    for (var i = 0; i < ks.length; i++) { freeze(v[ks[i]]); }
  }
  var keys = Object.keys(env);
  for (var i = 0; i < keys.length; i++) {
    var k = keys[i];
    try {
      Object.defineProperty(globalThis, k, { value: env[k], writable: false, configurable: false, enumerable: true });
    } catch (e) {}
    freeze(env[k]);
  }
  try { delete globalThis.eval; } catch (e) {}
  try { delete globalThis.Function; } catch (e) {}
})()`

// prologue 编译一次、所有执行共享（不计入 scriptCompiledTotal）。
var (
	prologueOnce sync.Once
	prologueProg *goja.Program
	prologueErr  error
)

// scriptTimeout 解析有效超时（毫秒 → Duration）：
// with.timeout_ms 缺省 2s、硬顶 30s；limits.maxScriptMs 只收紧不放宽。
func scriptTimeout(withMs, limitMs int) time.Duration {
	ms := withMs
	if ms <= 0 {
		ms = defaultScriptTimeoutMs
	}
	if ms > maxScriptTimeoutMs {
		ms = maxScriptTimeoutMs
	}
	if limitMs > 0 && limitMs < ms {
		ms = limitMs
	}
	return time.Duration(ms) * time.Millisecond
}

// runScript 在全新 VM 中执行一次已编译脚本（env 为表达式环境同形的 map）。
//
// 稳定性：
//   - 超时：time.AfterFunc + vm.Interrupt 强制中断（ctx 取消同理）；
//     执行结束后 timer.Stop + ClearInterrupt 清除滞留中断标志（VM 即弃，
//     中断触发与结果导出互斥，避免误伤导出阶段）；
//   - panic recover 转错误；vm.SetMaxCallStackSize(1024) 兜无限递归；
//   - 返回 undefined/null → 输出 {}；返回值必须 JSON 可序列化
//     （对象/数组/标量），序列化后 ≤64KB，超限报"输出过大"。
func runScript(ctx context.Context, prog *goja.Program, env map[string]any, timeout time.Duration) (out any, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("脚本执行 panic: %v", r)
		}
	}()
	if timeout <= 0 {
		timeout = time.Duration(defaultScriptTimeoutMs) * time.Millisecond
	}
	// 绑定走 JSON 拷贝：脚本拿不到宿主数据结构，改写也只动副本。
	envJSON, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("脚本绑定序列化失败: %w", err)
	}
	vm := goja.New() // 全新 VM：无跨执行状态、不逃逸
	vm.SetMaxCallStackSize(scriptMaxCallDepth)
	if err := vm.Set("__script_env", string(envJSON)); err != nil {
		return nil, fmt.Errorf("脚本绑定注入失败: %w", err)
	}

	// Interrupt 触发与结果导出互斥：脚本结束后才到点的中断不误伤导出。
	var inflight sync.Mutex
	timer := time.AfterFunc(timeout, func() {
		inflight.Lock()
		defer inflight.Unlock()
		vm.Interrupt(errScriptTimeout)
	})
	defer timer.Stop()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			inflight.Lock()
			defer inflight.Unlock()
			vm.Interrupt(errScriptCancelled)
		case <-stop:
		}
	}()

	prologueOnce.Do(func() {
		prologueProg, prologueErr = goja.Compile("script-prologue", scriptPrologueSrc, false)
	})
	if prologueErr != nil {
		return nil, fmt.Errorf("脚本沙箱初始化失败: %w", prologueErr)
	}
	if _, err := vm.RunProgram(prologueProg); err != nil {
		return nil, scriptRunError(err)
	}
	v, err := vm.RunProgram(prog)
	if err != nil {
		return nil, scriptRunError(err)
	}

	inflight.Lock()
	defer inflight.Unlock()
	timer.Stop()
	vm.ClearInterrupt() // 清除滞留中断标志

	// 返回值导出（getter 异常在 vm.Try 内消化，不外泄成 Go panic）。
	var exported any
	if ex := vm.Try(func() { exported = v.Export() }); ex != nil {
		return nil, fmt.Errorf("脚本返回值读取失败: %s", ex.Error())
	}
	if exported == nil { // undefined / null → 输出 {}
		exported = map[string]any{}
	}
	raw, merr := json.Marshal(exported)
	if merr != nil {
		return nil, fmt.Errorf("脚本返回值不可 JSON 序列化: %w", merr)
	}
	if len(raw) > maxScriptOutputBytes {
		return nil, fmt.Errorf("脚本输出过大: %d 字节 > %d 字节上限", len(raw), maxScriptOutputBytes)
	}
	return exported, nil
}

// scriptRunError 把 goja 执行错误翻译为节点失败文案。
func scriptRunError(err error) error {
	var so *goja.StackOverflowError
	if errors.As(err, &so) {
		return fmt.Errorf("脚本调用栈溢出（疑似无限递归）: %w", err)
	}
	var igo *goja.InterruptedError
	if errors.As(err, &igo) {
		if v, ok := igo.Value().(error); ok && errors.Is(v, errScriptCancelled) {
			return fmt.Errorf("脚本执行被取消: %w", err)
		}
		return fmt.Errorf("脚本执行超时: %w", err)
	}
	return fmt.Errorf("脚本执行失败: %w", err)
}

// execScript：with.source 在只读沙箱内执行，返回值即节点输出
// （下游 nodes.<id>.<字段> / nodes.<id>.output.<字段> 引用照常）。
//
// apply（with.apply=true，DSL §3「script 节点」）：返回值含 payload / variables
// 保留键时应用为消息上下文——先落库（store.UpdateMessageContext，失败=节点失败，
// 原子性），再同步覆盖本运行 env（后续节点立即可见）；被应用的保留键从节点输出
// 消费（其他键照旧是节点输出）。返回值不含保留键 = 无操作。
func (e *exec) execScript(ctx context.Context, n core.NodeSpec, iteration int, item any, index int) nodeResult {
	var w scriptWith
	if err := parseWith(n, &w); err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	prog, err := compileScript(w.Source)
	if err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	out, err := runScript(ctx, prog, e.env(n.ID, item, index), scriptTimeout(w.TimeoutMs, e.spec.Limits.MaxScriptMs))
	if err != nil {
		return e.failNode(ctx, n.ID, iteration, err.Error())
	}
	nodeOut := out
	if w.Apply {
		nodeOut, err = e.applyContext(ctx, out)
		if err != nil {
			return e.failNode(ctx, n.ID, iteration, err.Error())
		}
	}
	return e.okNode(ctx, n.ID, iteration, nodeOut)
}

// applyContext 执行「应用到消息」（DSL §3「script 节点」apply）。
// 返回 (消费保留键后的节点输出, 错误)：
//   - 返回值非对象或不含 payload/variables 键 → 无操作（原样返回，不写库不动 env）；
//   - payload 必须是 JSON 对象、variables 必须是字符串值 map（违反 → 错误=节点失败，
//     不写库不动 env）；
//   - 非 dry：store.UpdateMessageContext 落库（含首次原值快照 __original_*，
//     首次 apply 保留原值可审计恢复），更新失败 = 节点失败（原子性：先落库后
//     动 env，失败时 env 不变）；成功后同步覆盖本运行 env 的 payload/variables
//     （后续节点立即可见）；
//   - dry：只同步 env（干跑预览所见即所得），不落库。
func (e *exec) applyContext(ctx context.Context, out any) (any, error) {
	m, ok := out.(map[string]any)
	if !ok {
		return out, nil // 非对象返回值：无保留键，无操作
	}
	rawP, hasP := m[applyKeyPayload]
	rawV, hasV := m[applyKeyVariables]
	if !hasP && !hasV {
		return out, nil // 无保留键：无操作
	}
	newPayload := e.input.Payload
	if hasP {
		p, err := applyPayloadObject(rawP)
		if err != nil {
			return nil, err
		}
		newPayload = p
	}
	newVars := e.input.Variables
	if hasV {
		v, err := applyVariablesMap(rawV)
		if err != nil {
			return nil, err
		}
		newVars = v
	}
	if !e.dry {
		if e.run.MessageID == "" {
			return nil, errors.New("apply 需要消息锚点（运行未关联消息）")
		}
		orig := &store.OriginalContext{Payload: e.input.Payload, Variables: e.input.Variables}
		if err := e.st.UpdateMessageContext(ctx, e.run.MessageID, newPayload, newVars, orig); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("消息 %q 不存在（apply 需要消息锚点）", e.run.MessageID)
			}
			return nil, fmt.Errorf("更新消息上下文: %w", err)
		}
	}
	// 同步覆盖本次运行 env（后续节点立即可见；消息级作用域）。
	e.input.Payload = newPayload
	e.input.Variables = newVars
	// 节点输出消费保留键（其他键照旧是节点输出）。
	rest := make(map[string]any, len(m))
	for k, v := range m {
		if k == applyKeyPayload || k == applyKeyVariables {
			continue
		}
		rest[k] = v
	}
	return rest, nil
}

// applyPayloadObject 校验并归一 apply 的 payload：必须是 JSON 对象（null/数组/
// 标量 → 错误，节点失败）。经 JSON 往返归一（数字统一 float64，与 API 入参同型）。
func applyPayloadObject(v any) (map[string]any, error) {
	if v == nil {
		return nil, errors.New("apply 的 payload 必须是 JSON 对象（得到 null）")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("apply 的 payload 不可序列化: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		return nil, errors.New("apply 的 payload 必须是 JSON 对象")
	}
	return m, nil
}

// applyVariablesMap 校验并归一 apply 的 variables：必须是字符串值 map
// （非对象 / 值非字符串（含 null）→ 错误，节点失败）。
func applyVariablesMap(v any) (map[string]string, error) {
	if v == nil {
		return nil, errors.New("apply 的 variables 必须是字符串值 map（得到 null）")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("apply 的 variables 不可序列化: %w", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil || raw == nil {
		return nil, errors.New("apply 的 variables 必须是字符串值 map")
	}
	out := make(map[string]string, len(raw))
	for k, val := range raw {
		s, ok := val.(string)
		if !ok {
			return nil, fmt.Errorf("apply 的 variables 必须是字符串值 map（键 %q 的值不是字符串）", k)
		}
		out[k] = s
	}
	return out, nil
}

// isApplyNode 判定 script 节点是否带 with.apply=true。
func isApplyNode(n core.NodeSpec) bool {
	if n.Type != TypeScript || len(n.With) == 0 {
		return false
	}
	var w scriptWith
	if err := json.Unmarshal(n.With, &w); err != nil {
		return false
	}
	return w.Apply
}

// applySyncedKey 是 e.recs 内的"上下文已对齐"哨兵键。recKey 形如 "<nodeID>|<iteration>"，
// 而节点 ID 经 Validate 必非空——空 ID 键与任何真实记录不可能冲突；e.recs 的所有读方
// 都只按真实节点 ID 取值（nodesOutputs 跳过无 Output 条目），哨兵对图求值完全不可见。
// 用途：syncAppliedContext 每次执行对齐一次即可——applyContext 同步维护 env 与消息
// 记录，二者此后恒同步，无需逐节点/逐迭代重复读库。
const applySyncedKey = "|-1"

// syncAppliedContext 把本运行 env 的 payload/variables 对齐消息记录（消息上下文的
// 唯一真相源，DSL §3「script 节点」apply）：apply 的生效值在挂起唤醒/断点续跑后
// 不丢——下游表达式/脚本绑定与 send 模板立即看到新值（send 出站内容本就由 worker
// 从消息记录构造 core.Message，天然用新 payload/variables，见 engine/worker.go）。
//
// 触发条件（零 apply 的运行零开销零行为变化）：本运行已存在 apply 节点记录。
// 消息已删时保持现状（send/apply 等锚点操作自行报错）。
// 注意：apply 的落库与节点记录落账之间存在极小崩溃窗口，重跑按 at-least-once
// 语义可能重复应用（与 send 节点动态展开 outbox 同款窗口，见 docs）。
func (e *exec) syncAppliedContext(ctx context.Context) error {
	if e.dry || e.run.MessageID == "" {
		return nil
	}
	if _, ok := e.recs[applySyncedKey]; ok {
		return nil // 本执行已对齐过（applyContext 之后恒同步）
	}
	applied := false
	for _, rec := range e.recs {
		if n, ok := e.nodes[rec.NodeID]; ok && isApplyNode(n) {
			applied = true
			break
		}
	}
	if !applied {
		return nil
	}
	detail, err := e.st.GetMessage(ctx, e.run.MessageID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("flow: 读取消息 %s 上下文: %w", e.run.MessageID, err)
	}
	e.input.Payload = detail.Message.Payload
	e.input.Variables = detail.Message.Variables
	e.recs[applySyncedKey] = store.NodeRunRecord{ID: applySyncedKey}
	return nil
}
