// Package scriptjs 实现 script-js 脚本运行时（goja，ADR-0002），
// 契约见 docs/specs/plugin-spec.md §4/§5/§8/§10 与 internal/plugin/runtime.go。
//
// 脚本只做协议适配（构造请求/签名/解析响应），重试与路由策略由引擎执行（ADR-0001）。
// 脚本入口为全局函数 send(msg, config, host)，同步语义；超时由宿主用
// goja Interrupt 中断，不依赖脚本自觉。
package scriptjs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/plugin"
)

const (
	// runtimeName 是 plugin.yaml 的 runtime 字段值。
	runtimeName = "script-js"
	// entryFunc 是脚本必须暴露的全局入口函数名。
	entryFunc = "send"
	// interruptedMsg 是超时/中断统一返回的错误文案（结果可重试，error 为 nil）。
	interruptedMsg = "脚本执行超时/中断"
	// maxRespBytes 与声明式执行器一致：HTTP 响应体最多读 1MB，超出丢弃。
	maxRespBytes = 1 << 20
	// reportTruncateBytes 测试报告摘要截断长度（2KB）。
	reportTruncateBytes = 2 << 10
	// logMaxBytes host.log 输出截断长度（2KB）。
	logMaxBytes = 2 << 10
)

// errInterrupt 是宿主触发 vm.Interrupt 的哨兵值：
// 所有超时/取消中断都用它，JS try/catch 无法捕获，必然中断脚本。
var errInterrupt = errors.New("script-js: 执行被宿主中断")

// 断言接口实现完整。
var (
	_ plugin.Runtime       = (*scriptRuntime)(nil)
	_ plugin.ScriptProgram = (*program)(nil)
	_ plugin.Tester        = (*program)(nil)
)

// scriptRuntime 是 script-js 的运行时实现。
// Compile 按内容 hash 缓存编译结果：同样的 (entry, src, caps, lim) 只探测一次。
type scriptRuntime struct {
	mu    sync.Mutex
	cache map[string]*program
}

// New 创建 script-js 运行时。
func New() plugin.Runtime {
	return &scriptRuntime{cache: make(map[string]*program)}
}

// Name 返回运行时标识（plugin.yaml 的 runtime 字段值）。
func (r *scriptRuntime) Name() string { return runtimeName }

// Compile 编译入口脚本并校验契约：
//   - goja.Compile 得到 *goja.Program（编译一次，之后每次 Send 复用，不再重编译）；
//   - 运行时探测：脚本顶层在"裸环境"执行后，typeof send === "function" 必须成立，
//     否则 Compile 报错。顶层执行环境与 Send 阶段一致（不注入 host/msg/config），
//     顶层只应做函数定义，不会有宿主能力副作用。
func (r *scriptRuntime) Compile(entry string, src []byte, caps plugin.Caps, lim plugin.Limits) (plugin.ScriptProgram, error) {
	name := entry
	if name == "" {
		name = "script.js"
	}
	sum := sha256.Sum256(src)
	key := fmt.Sprintf("%s|%s|%+v|%+v", name, hex.EncodeToString(sum[:]), caps, lim)

	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.cache[key]; ok {
		return p, nil
	}

	prog, err := goja.Compile(name, string(src), false)
	if err != nil {
		return nil, fmt.Errorf("编译脚本 %s: %w", name, err)
	}
	vm := goja.New()
	if _, err := vm.RunProgram(prog); err != nil {
		return nil, fmt.Errorf("执行脚本 %s 顶层: %w", name, err)
	}
	isFn, err := vm.RunString(`typeof ` + entryFunc + ` === "function"`)
	if err != nil {
		return nil, fmt.Errorf("探测脚本 %s 入口函数: %w", name, err)
	}
	if !isFn.ToBoolean() {
		return nil, fmt.Errorf("脚本 %s 缺少全局 %s 函数", name, entryFunc)
	}

	p := &program{entry: name, prog: prog, caps: caps, lim: lim}
	r.cache[key] = p
	return p, nil
}

// program 是已编译脚本的可执行形态：实现 plugin.ScriptProgram（Send）
// 与 plugin.Tester（TestSend，脱敏试发报告）。字段只读，可被并发 Send 共享。
type program struct {
	entry string
	prog  *goja.Program
	caps  plugin.Caps
	lim   plugin.Limits
}

// Send 在全新 VM 中执行一次 send(msg, config, host)：
//   - JS 异常/语法错/返回值契约不符 → error（适配器 bug，不可重试）；
//   - ctx 超时/取消 → vm.Interrupt 中断，返回 OK=false、Retryable=true 的结果
//     且 error 为 nil（可重试，与声明式网络错误语义一致）。
func (p *program) Send(ctx context.Context, msg plugin.ScriptMessage, config json.RawMessage) (*plugin.ScriptResult, error) {
	return p.run(ctx, msg, config, nil)
}

// TestSend 实现 plugin.Tester（plugin-spec §10）：用样例消息执行 send()，
// 把 host.http 实际发出的请求（方法/URL/头/体，敏感头打码）与响应摘要
// （状态 + 前 2KB 正文）汇总进 plugin.TestReport；JS 异常映射为 Report.Error。
func (p *program) TestSend(ctx context.Context, msg *core.Message, config json.RawMessage) (plugin.TestReport, error) {
	rec := &recorder{}
	res, err := p.run(ctx, messageFromCore(msg), config, rec)
	report := plugin.TestReport{
		Request:  strings.Join(rec.requests, "\n---\n"),
		Response: strings.Join(rec.responses, "\n---\n"),
	}
	if err != nil {
		report.Error = err.Error()
		return report, nil
	}
	report.OK = res.OK
	report.ExternalID = res.ExternalID
	report.Error = res.Error
	return report, nil
}

// run 是一次 send() 的完整执行。
//
// VM 策略：每次调用新建 goja.Runtime，复用编译期 Program（不重编译）。
// 脚本逻辑短，新建 VM 开销可忽略；换来的是调用间全局状态零残留、
// Interrupt 状态无需清理、并发 Send 天然安全 —— 比"复用 VM + 重置全局"更不易出错。
//
// 资源限制（plugin-spec §8）：
//   - Timeout：time.AfterFunc + vm.Interrupt 强制中断（ctx 截止更早则以 ctx 为准），
//     同时宿主阻塞调用（HTTP/SMTP）拿到带同一截止的 ctx，两条路径一起兜底；
//   - MaxDepth：vm.SetMaxCallStackSize 限制调用深度；
//   - MaxInputBytes：校验 msg+config 序列化大小；
//   - MaxSteps：本版仅记录、不强制 —— goja 没有步数/指令计数钩子，无法在不改上游的
//     前提下精确计量；失控脚本由超时中断兜底。后续版本如接入 JS 引擎计数器再启用。
func (p *program) run(ctx context.Context, msg plugin.ScriptMessage, config json.RawMessage, rec *recorder) (*plugin.ScriptResult, error) {
	if ctx.Err() != nil {
		return &plugin.ScriptResult{OK: false, Retryable: true, Error: interruptedMsg}, nil
	}
	// MaxInputBytes：msg+config 序列化大小校验（超限属适配器输入错误，不可重试）。
	if p.lim.MaxInputBytes > 0 {
		mb, err := json.Marshal(msg)
		if err != nil {
			return nil, fmt.Errorf("序列化消息: %w", err)
		}
		if size := len(mb) + len(config); size > p.lim.MaxInputBytes {
			return nil, fmt.Errorf("输入超过 MaxInputBytes 限制: %d > %d", size, p.lim.MaxInputBytes)
		}
	}
	cfgMap, err := parseConfig(config)
	if err != nil {
		return nil, err
	}
	msgMap := msgToMap(msg)

	vm := goja.New()
	if p.lim.MaxDepth > 0 {
		vm.SetMaxCallStackSize(p.lim.MaxDepth)
	}

	// 有效超时 = lim.Timeout 与 ctx 截止取更早者（都没有则不设限）。
	to := p.lim.Timeout
	if d, ok := ctx.Deadline(); ok {
		if remain := time.Until(d); to <= 0 || remain < to {
			to = remain
		}
	}
	runCtx := ctx
	var cancel context.CancelFunc
	if to > 0 {
		runCtx, cancel = context.WithTimeout(ctx, to)
	} else {
		runCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	// timer + vm.Interrupt：到点强制中断脚本（脚本即使阻塞在宿主调用中，
	// runCtx 到期也会结束调用，返回后下一条字节码即触发 InterruptedError）。
	stop := make(chan struct{})
	defer close(stop)
	if to > 0 {
		timer := time.AfterFunc(to, func() { vm.Interrupt(errInterrupt) })
		defer timer.Stop()
	}
	go func() {
		select {
		case <-ctx.Done(): // 外部取消/超时
			vm.Interrupt(errInterrupt)
		case <-stop:
		}
	}()

	// 顶层定义阶段：裸环境执行，不注入任何宿主能力（与 Compile 探测一致）。
	if _, err := vm.RunProgram(p.prog); err != nil {
		return p.aborted(ctx, err)
	}

	fn, ok := goja.AssertFunction(vm.Get(entryFunc))
	if !ok {
		// Compile 已校验，这里只是防御。
		return nil, fmt.Errorf("脚本 %s 缺少全局 %s 函数", p.entry, entryFunc)
	}

	// send(msg, config, host)：三个值既作为参数传入、也注入为全局，
	// 脚本用形参或全局两种写法都可以。
	env := &hostEnv{vm: vm, ctx: runCtx, caps: p.caps, msg: msgMap, config: cfgMap, rec: rec}
	_ = vm.Set("msg", msgMap)
	_ = vm.Set("config", cfgMap)
	_ = vm.Set("host", env.hostObject())

	ret, err := fn(goja.Undefined(), vm.ToValue(msgMap), vm.ToValue(cfgMap), vm.Get("host"))
	if err != nil {
		return p.aborted(ctx, err)
	}
	return mapResult(vm, ret)
}

// aborted 把执行中断/异常翻译为结果或错误：
//   - 超时/中断（含 ctx 取消，即便异常以网络错误形式浮出）→ 可重试结果、error 为 nil；
//   - 其余 JS 异常 → error（适配器脚本 bug，不可重试）。
func (p *program) aborted(ctx context.Context, err error) (*plugin.ScriptResult, error) {
	var igo *goja.InterruptedError
	if errors.As(err, &igo) {
		return &plugin.ScriptResult{OK: false, Retryable: true, Error: interruptedMsg}, nil
	}
	if ctx.Err() != nil {
		return &plugin.ScriptResult{OK: false, Retryable: true, Error: interruptedMsg}, nil
	}
	return nil, fmt.Errorf("执行脚本 %s: %w", p.entry, err)
}

// mapResult 把 send() 返回值映射为 ScriptResult。
// 返回非对象、缺 ok、字段类型不符都视为脚本契约错误，返回 error。
func mapResult(vm *goja.Runtime, v goja.Value) (*plugin.ScriptResult, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, errors.New("send() 返回值不是对象")
	}
	var m map[string]any
	var expErr error
	// 返回值可能带 getter，导出过程在 vm.Try 里执行，异常不外泄成 Go panic。
	if ex := vm.Try(func() {
		expErr = vm.ExportTo(v, &m)
	}); ex != nil {
		return nil, fmt.Errorf("读取 send() 返回值: %s", ex.Error())
	}
	if expErr != nil || m == nil {
		return nil, errors.New("send() 返回值不是对象")
	}

	res := &plugin.ScriptResult{}
	raw, ok := m["ok"]
	if !ok || raw == nil {
		return nil, errors.New("send() 返回值缺少 ok 字段")
	}
	b, ok := raw.(bool)
	if !ok {
		return nil, fmt.Errorf("send() 返回值 ok 字段类型不符: 期望布尔，实际 %T", raw)
	}
	res.OK = b

	if raw, ok := m["external_id"]; ok && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("send() 返回值 external_id 字段类型不符: 期望字符串，实际 %T", raw)
		}
		res.ExternalID = s
	}
	if raw, ok := m["retryable"]; ok && raw != nil {
		b, ok := raw.(bool)
		if !ok {
			return nil, fmt.Errorf("send() 返回值 retryable 字段类型不符: 期望布尔，实际 %T", raw)
		}
		res.Retryable = b
	}
	if raw, ok := m["error"]; ok && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("send() 返回值 error 字段类型不符: 期望字符串，实际 %T", raw)
		}
		res.Error = s
	}
	return res, nil
}

// msgToMap 把脚本消息展开为注入脚本的 map
// （键固定为 target/targets/payload/variables/priority；targets 为 [{kind,id}]）。
func msgToMap(msg plugin.ScriptMessage) map[string]any {
	m := map[string]any{
		"target":      msg.Target,
		"targets":     []map[string]any{},
		"format":      msg.Format,
		"payload":     map[string]any{},
		"variables":   map[string]string{},
		"metadata":    map[string]string{},
		"attachments": []any{},
		"priority":    msg.Priority,
		"created_at":  msg.CreatedAt.Format(time.RFC3339),
	}
	for _, t := range msg.Targets {
		m["targets"] = append(m["targets"].([]map[string]any), map[string]any{"kind": t.Kind, "id": t.ID})
	}
	if msg.Payload != nil {
		m["payload"] = msg.Payload
	}
	if msg.Variables != nil {
		m["variables"] = msg.Variables
	}
	if msg.Metadata != nil {
		m["metadata"] = msg.Metadata
	}
	if len(msg.Attachments) > 0 {
		atts := make([]any, 0, len(msg.Attachments))
		for _, a := range msg.Attachments {
			// map 化：脚本看到的键是 json 标签（type/url/name/mime/size），
			// 与 targets 同款，避免 Go 字段名泄漏到脚本边界。
			atts = append(atts, map[string]any{
				"type": a.Type,
				"url":  a.URL,
				"name": a.Name,
				"mime": a.MIME,
				"size": a.Size,
			})
		}
		m["attachments"] = atts
	}
	return m
}

// parseConfig 把渠道配置解析为注入脚本的 map（必须是 JSON 对象；空配置视为空对象）。
func parseConfig(cfg json.RawMessage) (map[string]any, error) {
	if len(cfg) == 0 {
		return map[string]any{}, nil
	}
	var m map[string]any
	if err := json.Unmarshal(cfg, &m); err != nil {
		return nil, fmt.Errorf("解析渠道配置: %w", err)
	}
	if m == nil {
		return map[string]any{}, nil
	}
	return m, nil
}

// messageFromCore 把 core.Message 适配为脚本边界消息（target 取首个接收方 ID，
// 与声明式执行器 msgMap 的 target 语义一致）。
func messageFromCore(msg *core.Message) plugin.ScriptMessage {
	sm := plugin.ScriptMessage{
		Payload:   map[string]any{},
		Variables: map[string]string{},
	}
	if msg == nil {
		return sm
	}
	if msg.Payload != nil {
		sm.Payload = msg.Payload
	}
	if msg.Variables != nil {
		sm.Variables = msg.Variables
	}
	sm.Priority = string(msg.Priority)
	if len(msg.Targets) > 0 {
		sm.Target = msg.Targets[0].ID
	}
	return sm
}
