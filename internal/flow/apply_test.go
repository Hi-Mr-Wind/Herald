package flow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// —— script 节点 apply：「应用到消息」语义（DSL §3「script 节点」）——

// captureProvider：捕获出站 core.Message 的假插件（断言 send 出站内容）。
type captureProvider struct {
	id, version string
	mu          sync.Mutex
	sent        []*core.Message
}

func (p *captureProvider) ID() string      { return p.id }
func (p *captureProvider) Version() string { return p.version }
func (p *captureProvider) Mode() core.Mode { return core.ModeOutbound }
func (p *captureProvider) Capabilities() core.Caps {
	return core.Caps{Modes: []core.Mode{core.ModeOutbound}}
}
func (p *captureProvider) Validate(json.RawMessage) error { return nil }
func (p *captureProvider) Send(_ context.Context, msg *core.Message, _ json.RawMessage) (*core.SendResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cp := *msg
	p.sent = append(p.sent, &cp)
	return &core.SendResult{OK: true, ExternalID: "ext-cap"}, nil
}

func (p *captureProvider) messages() []*core.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*core.Message(nil), p.sent...)
}

// newApplyEnv 组装带捕获插件的测试环境（渠道 ch-cap 走 captureProvider）。
func newApplyEnv(t *testing.T) (*memstore.MemStore, *plugin.Registry, *Runner, *captureProvider) {
	t.Helper()
	st := memstore.New()
	reg := plugin.NewRegistry()
	cp := &captureProvider{id: "cap-provider", version: "1.0.0"}
	if err := reg.Register(cp); err != nil {
		t.Fatal(err)
	}
	mustChannel(t, st, "ch-cap", "cap-provider")
	return st, reg, NewRunner(st, reg, obs.Nop(), nil), cp
}

// mustApplyMessage 创建与运行输入同 payload/variables 的消息锚点（生产路径
// enqueue/触发器均如此：消息记录与 run input 的上下文初始一致）。
func mustApplyMessage(t *testing.T, st store.Store, id string, payload map[string]any, variables map[string]string) {
	t.Helper()
	now := time.Now()
	if payload == nil {
		payload = map[string]any{}
	}
	if variables == nil {
		variables = map[string]string{}
	}
	msg := store.MessageRecord{
		ID:        id,
		RouteID:   "route-test",
		Payload:   payload,
		Variables: variables,
		Status:    core.MessageStatusQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if _, err := st.Enqueue(context.Background(), msg, nil); err != nil {
		t.Fatalf("创建消息: %v", err)
	}
}

// deliverLikeWorker 按 engine/worker.go 的同款构造模拟投递：worker.process 从
// GetMessage 读消息记录构造 core.Message（Payload/Variables 取自消息记录）再
// p.Send —— worker 无需改动即天然使用 apply 后的生效值。这里遍历消息下全部
// outbox 行逐条"投递"给捕获插件，返回出站消息列表。
func deliverLikeWorker(t *testing.T, st store.Store, p *captureProvider, messageID string) []*core.Message {
	t.Helper()
	detail, err := st.GetMessage(context.Background(), messageID)
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	for _, ob := range detail.Deliveries {
		msg := core.Message{
			ID:          ob.MessageID,
			RouteID:     detail.Message.RouteID,
			Format:      detail.Message.Format,
			Payload:     detail.Message.Payload,
			Variables:   detail.Message.Variables,
			Metadata:    detail.Message.Metadata,
			Attachments: detail.Message.Attachments,
			Priority:    detail.Message.Priority,
			CreatedAt:   detail.Message.CreatedAt,
		}
		if len(detail.Message.Targets) > 0 {
			msg.Targets = detail.Message.Targets
		} else if ob.Target != "" {
			msg.Targets = []core.Target{{Kind: "raw", ID: ob.Target}}
		}
		if _, serr := p.Send(context.Background(), &msg, ob.ConfigSnapshot); serr != nil {
			t.Fatalf("模拟投递 %s: %v", ob.ID, serr)
		}
	}
	return p.messages()
}

// messageCtx 读取消息记录的当前上下文与 metadata。
func messageCtx(t *testing.T, st store.Store, id string) (map[string]any, map[string]string, map[string]string) {
	t.Helper()
	d, err := st.GetMessage(context.Background(), id)
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	return d.Message.Payload, d.Message.Variables, d.Message.Metadata
}

// ① 生效链：script apply 改 title → 下游 script/transform 绑定读到新值 →
// send 模板与出站内容用新值（假 provider 断言）→ 消息历史"所见即所发"。
func TestApply_生效链与出站内容(t *testing.T) {
	st, _, r, cp := newApplyEnv(t)
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原", "body": "正文"},
		map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "script", "with": {"apply": true, "source": "var p = {}; for (var k in payload) { p[k] = payload[k]; } p.title = payload.title + '【标记】'; var v = {}; for (var k in variables) { v[k] = variables[k]; } v.marked = 'true'; return { payload: p, variables: v, my_extra: 42 };"}},
	    {"id": "tx", "type": "transform", "with": {"expr": "payload.title"}},
	    {"id": "s2", "type": "script", "with": {"source": "return { seen: payload.title, v: variables.marked };"}},
	    {"id": "send", "type": "send", "with": {"channel": "ch-cap", "template": "标题: {{ payload.title }} / marked={{ variables.marked }}"}}
	  ],
	  "edges": [
	    {"from": "s1", "to": "tx"},
	    {"from": "tx", "to": "s2"},
	    {"from": "s2", "to": "send"}
	  ]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原", "body": "正文"},
		Variables: map[string]string{"env": "prod"},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s）", got.Status, got.Error)
	}

	// 下游 transform 绑定读到新值。
	if v := outputAny(t, nodeRec(t, st, run.ID, "tx")); v != "原【标记】" {
		t.Fatalf("tx 输出 = %v，期望 原【标记】", v)
	}
	// 下游 script 绑定读到新值。
	s2out := outputMap(t, nodeRec(t, st, run.ID, "s2"))
	if s2out["seen"] != "原【标记】" || s2out["v"] != "true" {
		t.Fatalf("s2 输出 = %v", s2out)
	}
	// apply 节点输出：保留键被消费，其他键照旧是节点输出。
	s1out := outputMap(t, nodeRec(t, st, run.ID, "s1"))
	if s1out["my_extra"] != float64(42) {
		t.Fatalf("s1.my_extra = %v，期望 42", s1out["my_extra"])
	}
	if _, ok := s1out["payload"]; ok {
		t.Fatalf("s1 输出不应含被消费的 payload 键: %v", s1out)
	}
	if _, ok := s1out["variables"]; ok {
		t.Fatalf("s1 输出不应含被消费的 variables 键: %v", s1out)
	}

	// send 模板用新值。
	sendOut := outputMap(t, nodeRec(t, st, run.ID, "send"))
	text, _ := sendOut["text"].(string)
	if !strings.Contains(text, "原【标记】") || !strings.Contains(text, "marked=true") {
		t.Fatalf("send 模板文本 = %q", text)
	}

	// 历史保真：消息记录即生效值（所见即所发）。
	payload, variables, _ := messageCtx(t, st, "msg-1")
	if payload["title"] != "原【标记】" || payload["body"] != "正文" {
		t.Fatalf("消息 payload = %v", payload)
	}
	if variables["marked"] != "true" || variables["env"] != "prod" {
		t.Fatalf("消息 variables = %v", variables)
	}

	// 出站内容用新 payload/variables（worker 同款构造 → 假 provider 断言）。
	sent := deliverLikeWorker(t, st, cp, "msg-1")
	if len(sent) != 1 {
		t.Fatalf("出站消息 = %d 条，期望 1", len(sent))
	}
	if sent[0].Payload["title"] != "原【标记】" {
		t.Fatalf("出站 payload = %v", sent[0].Payload)
	}
	if sent[0].Variables["marked"] != "true" || sent[0].Variables["env"] != "prod" {
		t.Fatalf("出站 variables = %v", sent[0].Variables)
	}
}

// ② 历史保真：首次 apply 把原始 payload/variables 快照进 metadata
// （__original_payload / __original_variables，可审计恢复）；再次 apply 不覆盖快照。
func TestApply_metadata原值快照与保留(t *testing.T) {
	st, _, r, _ := newApplyEnv(t)
	origPayload := map[string]any{"title": "原"}
	origVars := map[string]string{"env": "prod"}
	mustApplyMessage(t, st, "msg-1", origPayload, origVars)
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "a1", "type": "script", "with": {"apply": true, "source": "return { payload: { title: '一改' }, variables: { env: 'stage' } };"}},
	    {"id": "a2", "type": "script", "with": {"apply": true, "source": "return { payload: { title: '二改' } };"}}
	  ],
	  "edges": [{"from": "a1", "to": "a2"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s）", got.Status, got.Error)
	}

	payload, variables, meta := messageCtx(t, st, "msg-1")
	if payload["title"] != "二改" {
		t.Fatalf("消息 payload = %v，期望最终生效值 二改", payload)
	}
	if variables["env"] != "stage" {
		t.Fatalf("消息 variables = %v（a2 未返回 variables，应保持 a1 生效值）", variables)
	}
	// 快照 = 首次 apply 前的原值（JSON 文本），二次 apply 不覆盖。
	if meta[store.MetadataOriginalPayload] != `{"title":"原"}` {
		t.Fatalf("__original_payload = %q", meta[store.MetadataOriginalPayload])
	}
	if meta[store.MetadataOriginalVariables] != `{"env":"prod"}` {
		t.Fatalf("__original_variables = %q", meta[store.MetadataOriginalVariables])
	}
}

// ③ 零回归：apply 缺省/false = 纯计算——返回值原样落节点输出（业务字段 payload
// 不被误吞），消息上下文与下游绑定不受影响。
func TestApply_缺省纯计算零回归(t *testing.T) {
	for _, applyJSON := range []string{"", `, "apply": false`} {
		st, _, r, _ := newApplyEnv(t)
		mustApplyMessage(t, st, "msg-1",
			map[string]any{"title": "原"}, map[string]string{"env": "prod"})
		spec := mustSpec(t, `{
		  "trigger": {"type": "api"},
		  "nodes": [
		    {"id": "s1", "type": "script", "with": {"source": "return { payload: { title: '改' }, variables: { marked: 'true' }, my_extra: 1 };"`+applyJSON+`}},
		    {"id": "tx", "type": "transform", "with": {"expr": "payload.title"}}
		  ],
		  "edges": [{"from": "s1", "to": "tx"}]
		}`)
		run := mustStart(t, st, "msg-1", spec, Input{
			Payload:   map[string]any{"title": "原"},
			Variables: map[string]string{"env": "prod"},
		})
		if err := r.Execute(context.Background(), run); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
			t.Fatalf("run 状态 = %s（error=%s）", got.Status, got.Error)
		}
		// 返回值原样是节点输出（payload 业务字段不被吞）。
		s1out := outputMap(t, nodeRec(t, st, run.ID, "s1"))
		if p, ok := s1out["payload"].(map[string]any); !ok || p["title"] != "改" {
			t.Fatalf("s1 输出应原样含 payload 业务字段: %v", s1out)
		}
		if s1out["my_extra"] != float64(1) {
			t.Fatalf("s1.my_extra = %v", s1out["my_extra"])
		}
		// 下游绑定不受影响。
		if v := outputAny(t, nodeRec(t, st, run.ID, "tx")); v != "原" {
			t.Fatalf("tx 输出 = %v，期望 原（apply 未开启不应改变上下文）", v)
		}
		// 消息上下文与 metadata 不动。
		payload, variables, meta := messageCtx(t, st, "msg-1")
		if payload["title"] != "原" || variables["marked"] != "" {
			t.Fatalf("消息上下文不应被改: %v / %v", payload, variables)
		}
		if _, ok := meta[store.MetadataOriginalPayload]; ok {
			t.Fatalf("不应写入原值快照: %v", meta)
		}
	}
}

// ④ apply:true 但返回值无 payload/variables 键 = 无操作（不写库、不动上下文）。
func TestApply_无保留键无操作(t *testing.T) {
	st, _, r, _ := newApplyEnv(t)
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原"}, map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "script", "with": {"apply": true, "source": "return { my_extra: 7 };"}},
	    {"id": "tx", "type": "transform", "with": {"expr": "payload.title"}}
	  ],
	  "edges": [{"from": "s1", "to": "tx"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s）", got.Status, got.Error)
	}
	if v := outputMap(t, nodeRec(t, st, run.ID, "s1"))["my_extra"]; v != float64(7) {
		t.Fatalf("s1.my_extra = %v", v)
	}
	if v := outputAny(t, nodeRec(t, st, run.ID, "tx")); v != "原" {
		t.Fatalf("tx 输出 = %v，期望 原", v)
	}
	payload, variables, meta := messageCtx(t, st, "msg-1")
	if payload["title"] != "原" || variables["env"] != "prod" {
		t.Fatalf("消息上下文不应被改: %v / %v", payload, variables)
	}
	if len(meta) != 0 {
		t.Fatalf("无操作不应写 metadata: %v", meta)
	}
}

// ⑤ payload 必须是 JSON 对象：null/数组/标量 → 节点失败（消息上下文不动）。
func TestApply_payload非对象失败(t *testing.T) {
	for _, bad := range []string{"null", "'str'", "[1, 2]", "42", "true"} {
		st, _, r, _ := newApplyEnv(t)
		mustApplyMessage(t, st, "msg-1",
			map[string]any{"title": "原"}, map[string]string{"env": "prod"})
		spec := mustSpec(t, `{
		  "trigger": {"type": "api"},
		  "nodes": [
		    {"id": "s1", "type": "script", "with": {"apply": true, "source": "return { payload: `+bad+` };"}}
		  ],
		  "edges": []
		}`)
		run := mustStart(t, st, "msg-1", spec, Input{
			Payload:   map[string]any{"title": "原"},
			Variables: map[string]string{"env": "prod"},
		})
		if err := r.Execute(context.Background(), run); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		got := fetchRun(t, st, run.ID)
		if got.Status != core.RunStatusFailed || !strings.Contains(got.Error, "payload 必须是 JSON 对象") {
			t.Fatalf("payload=%s: run = %s / %s", bad, got.Status, got.Error)
		}
		payload, _, meta := messageCtx(t, st, "msg-1")
		if payload["title"] != "原" {
			t.Fatalf("失败不应改消息: %v", payload)
		}
		if len(meta) != 0 {
			t.Fatalf("失败不应写快照: %v", meta)
		}
	}
}

// ⑥ variables 必须是字符串值 map：非对象 / 值非字符串（含 null）→ 节点失败。
func TestApply_variables形状失败(t *testing.T) {
	for _, bad := range []string{"null", "'str'", "['a']", "{a: 1}", "{a: null}", "{a: {x: 1}}", "{a: true}"} {
		st, _, r, _ := newApplyEnv(t)
		mustApplyMessage(t, st, "msg-1",
			map[string]any{"title": "原"}, map[string]string{"env": "prod"})
		spec := mustSpec(t, `{
		  "trigger": {"type": "api"},
		  "nodes": [
		    {"id": "s1", "type": "script", "with": {"apply": true, "source": "return { variables: `+bad+` };"}}
		  ],
		  "edges": []
		}`)
		run := mustStart(t, st, "msg-1", spec, Input{
			Payload:   map[string]any{"title": "原"},
			Variables: map[string]string{"env": "prod"},
		})
		if err := r.Execute(context.Background(), run); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		got := fetchRun(t, st, run.ID)
		if got.Status != core.RunStatusFailed || !strings.Contains(got.Error, "variables 必须是字符串值 map") {
			t.Fatalf("variables=%s: run = %s / %s", bad, got.Status, got.Error)
		}
		_, variables, _ := messageCtx(t, st, "msg-1")
		if variables["env"] != "prod" {
			t.Fatalf("失败不应改消息 variables: %v", variables)
		}
	}
}

// ⑦ 仅单键生效：只返回 payload → variables 保持；只返回 variables → payload 保持。
func TestApply_仅单键生效(t *testing.T) {
	st, _, r, _ := newApplyEnv(t)
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原"}, map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "a1", "type": "script", "with": {"apply": true, "source": "return { payload: { title: '只改payload' } };"}},
	    {"id": "a2", "type": "script", "with": {"apply": true, "source": "return { variables: { env: 'prod', marked: 'true' } };"}}
	  ],
	  "edges": [{"from": "a1", "to": "a2"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s）", got.Status, got.Error)
	}
	payload, variables, _ := messageCtx(t, st, "msg-1")
	if payload["title"] != "只改payload" {
		t.Fatalf("payload = %v", payload)
	}
	// a1 未返回 variables → 保持原值；a2 未返回 payload → 保持 a1 生效值。
	if variables["env"] != "prod" || variables["marked"] != "true" {
		t.Fatalf("variables = %v", variables)
	}
}

// ⑧ 校验（API 400）：apply 非布尔 → 拒绝；script 之外节点带 apply → 拒绝。
func TestApply_校验严格(t *testing.T) {
	base := func(with string, typ string) string {
		return `{"trigger":{"type":"api"},"nodes":[{"id":"n1","type":"` + typ + `","with":` + with + `}],"edges":[]}`
	}
	for _, tc := range []struct {
		name, spec, want string
	}{
		{"apply字符串", base(`{"source":"return 1;","apply":"true"}`, "script"), "with.apply 必须为布尔值"},
		{"apply数字", base(`{"source":"return 1;","apply":1}`, "script"), "with.apply 必须为布尔值"},
		{"apply的null", base(`{"source":"return 1;","apply":null}`, "script"), "with.apply 必须为布尔值"},
		{"apply对象", base(`{"source":"return 1;","apply":{}}`, "script"), "with.apply 必须为布尔值"},
		{"transform带apply", base(`{"expr":"1","apply":true}`, "transform"), "不支持 with.apply"},
		{"send带apply", base(`{"channel":"c","apply":false}`, "send"), "不支持 with.apply"},
		{"condition带apply", base(`{"expr":"true","apply":true}`, "condition"), "不支持 with.apply"},
	} {
		err := Validate(mustSpec(t, tc.spec))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: Validate = %v，期望包含 %q", tc.name, err, tc.want)
		}
	}
	// 合法：script 带 apply:true/false 都通过。
	for _, with := range []string{`{"source":"return 1;","apply":true}`, `{"source":"return 1;","apply":false}`, `{"source":"return 1;"}`} {
		if err := Validate(mustSpec(t, base(with, "script"))); err != nil {
			t.Fatalf("with=%s: Validate = %v", with, err)
		}
	}
}

// ⑨ 挂起唤醒/断点续跑后 apply 生效值不丢：下游绑定与 send 出站都用新值
// （消息记录是唯一真相源，syncAppliedContext 对齐）。
func TestApply_挂起唤醒后续跑仍见新值(t *testing.T) {
	st, _, r, cp := newApplyEnv(t)
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原"}, map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "script", "with": {"apply": true, "source": "return { payload: { title: payload.title + '【标记】' } };"}},
	    {"id": "d1", "type": "delay", "with": {"duration": "30ms"}},
	    {"id": "tx", "type": "transform", "with": {"expr": "payload.title"}},
	    {"id": "send", "type": "send", "with": {"channel": "ch-cap", "template": "{{ payload.title }}"}}
	  ],
	  "edges": [
	    {"from": "s1", "to": "d1"},
	    {"from": "d1", "to": "tx"},
	    {"from": "tx", "to": "send"}
	  ]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})

	// 阶段一：apply 生效，delay 挂起。
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("阶段一: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusWaiting {
		t.Fatalf("run 应 waiting: %s", got.Status)
	}
	assertNodeStatus(t, st, run.ID, "tx", core.NodeStatusPending)

	// 阶段二：到期唤醒续跑（新 Execute —— env 重建自 run.Input，靠消息记录对齐）。
	woken := waitClaimed(t, st, run.ID)
	if err := r.Execute(context.Background(), woken); err != nil {
		t.Fatalf("阶段二: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s）", got.Status, got.Error)
	}
	// 续跑后的下游绑定读到 apply 生效值。
	if v := outputAny(t, nodeRec(t, st, run.ID, "tx")); v != "原【标记】" {
		t.Fatalf("tx 输出 = %v，期望 原【标记】（续跑后应保持 apply 生效值）", v)
	}
	// 续跑后 send 的模板与出站内容都用新值。
	sendOut := outputMap(t, nodeRec(t, st, run.ID, "send"))
	if text, _ := sendOut["text"].(string); !strings.Contains(text, "原【标记】") {
		t.Fatalf("send 模板文本 = %q", text)
	}
	sent := deliverLikeWorker(t, st, cp, "msg-1")
	if len(sent) != 1 || sent[0].Payload["title"] != "原【标记】" {
		t.Fatalf("出站内容 = %+v", sent)
	}
}

// ⑩ loop 内 apply 按迭代生效：每次迭代在上一次 apply 的基础上继续。
func TestApply_loop内按迭代生效(t *testing.T) {
	st, _, r, _ := newApplyEnv(t)
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原"}, map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "l1", "type": "loop", "with": {"count": 3, "body": ["sc"], "maxIterations": 10}},
	    {"id": "sc", "type": "script", "with": {"apply": true, "source": "var p = {}; for (var k in payload) { p[k] = payload[k]; } p.n = (p.n || 0) + 1; return { payload: p };"}},
	    {"id": "after", "type": "transform", "with": {"expr": "payload.n"}}
	  ],
	  "edges": [{"from": "l1", "to": "after", "when": "done"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		rec := fetchRun(t, st, run.ID)
		t.Fatalf("run 状态 = %s（error=%s）", rec.Status, rec.Error)
	}
	// 每次迭代读到上一次 apply 的值：1+1+1 → 3（若不按迭代生效则恒为 1）。
	payload, _, _ := messageCtx(t, st, "msg-1")
	if payload["n"] != float64(3) {
		t.Fatalf("消息 payload.n = %v，期望 3（按迭代累计生效）", payload["n"])
	}
	// 消息级作用域：loop 后节点读到最终生效值。
	if v := outputAny(t, nodeRec(t, st, run.ID, "after")); v != float64(3) {
		t.Fatalf("after 输出 = %v，期望 3", v)
	}
}

// ⑪ 消息级作用域：fanout 分支里的 apply 影响后续所有发送（非分支局部）。
func TestApply_fanout消息级作用域(t *testing.T) {
	st, _, r, cp := newApplyEnv(t)
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原"}, map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "script", "with": {"apply": true, "source": "return { payload: { title: payload.title + '【标记】' } };"}},
	    {"id": "fan", "type": "fanout"},
	    {"id": "sa", "type": "send", "with": {"channel": "ch-cap", "target": "ta"}},
	    {"id": "sb", "type": "send", "with": {"channel": "ch-cap", "target": "tb"}}
	  ],
	  "edges": [
	    {"from": "s1", "to": "fan"},
	    {"from": "fan", "to": "sa"},
	    {"from": "fan", "to": "sb"}
	  ]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		rec := fetchRun(t, st, run.ID)
		t.Fatalf("run 状态 = %s（error=%s）", rec.Status, rec.Error)
	}
	sent := deliverLikeWorker(t, st, cp, "msg-1")
	if len(sent) != 2 {
		t.Fatalf("出站 = %d 条，期望 2（两个分支各一条）", len(sent))
	}
	for i, m := range sent {
		if m.Payload["title"] != "原【标记】" {
			t.Fatalf("第 %d 条出站 payload = %v，期望带标记（消息级作用域）", i, m.Payload)
		}
	}
}

// ⑫ dry：只同步 env（预览所见即所得），不落库。
func TestApply_dryRun只同步env不落库(t *testing.T) {
	st, reg, _, _ := newApplyEnv(t)
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原"}, map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "script", "with": {"apply": true, "source": "return { payload: { title: payload.title + '【标记】' } };"}},
	    {"id": "tx", "type": "transform", "with": {"expr": "payload.title"}}
	  ],
	  "edges": [{"from": "s1", "to": "tx"}]
	}`)
	preview, err := DryRun(context.Background(), st, reg, spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	// 预览：下游节点所见即所得（新值）。
	var txPrev *NodePreview
	for i := range preview.Nodes {
		if preview.Nodes[i].ID == "tx" {
			txPrev = &preview.Nodes[i]
		}
	}
	if txPrev == nil || !strings.Contains(txPrev.OutputPreview, "原【标记】") {
		t.Fatalf("tx 预览 = %+v，期望含 原【标记】", txPrev)
	}
	// 不落库：消息上下文与 metadata 不动。
	payload, variables, meta := messageCtx(t, st, "msg-1")
	if payload["title"] != "原" || variables["env"] != "prod" {
		t.Fatalf("dry 不应改消息: %v / %v", payload, variables)
	}
	if len(meta) != 0 {
		t.Fatalf("dry 不应写快照: %v", meta)
	}
}

// failApplyStore：UpdateMessageContext 恒失败的存储包装（断言"更新失败=节点失败"）。
type failApplyStore struct{ store.Store }

func (failApplyStore) UpdateMessageContext(context.Context, string, map[string]any, map[string]string, *store.OriginalContext) error {
	return errors.New("db down")
}

// ⑬ 原子性：store 更新失败 → 节点失败（走 error 边），env 不被污染。
func TestApply_更新失败节点失败且env不改(t *testing.T) {
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(testProvider{id: "test-provider", version: "1.2.3"}); err != nil {
		t.Fatal(err)
	}
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原"}, map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "script", "with": {"apply": true, "source": "return { payload: { title: '改' } };"}},
	    {"id": "eh", "type": "error-handler"},
	    {"id": "tx", "type": "transform", "with": {"expr": "payload.title"}}
	  ],
	  "edges": [
	    {"from": "s1", "to": "eh", "when": "error"},
	    {"from": "eh", "to": "tx"}
	  ]
	}`)
	// 存储除 UpdateMessageContext 外均委托 memstore。
	r := NewRunner(failApplyStore{st}, reg, obs.Nop(), nil)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s），error 分支应兜底", got.Status, got.Error)
	}
	assertNodeStatus(t, st, run.ID, "s1", core.NodeStatusFailed)
	rec := nodeRec(t, st, run.ID, "s1")
	if !strings.Contains(rec.Error, "更新消息上下文") || !strings.Contains(rec.Error, "db down") {
		t.Fatalf("s1 错误 = %q", rec.Error)
	}
	// env 未被污染：兜底下游读到原值。
	if v := outputAny(t, nodeRec(t, st, run.ID, "tx")); v != "原" {
		t.Fatalf("tx 输出 = %v，期望 原（更新失败不得动 env）", v)
	}
	payload, _, meta := messageCtx(t, st, "msg-1")
	if payload["title"] != "原" || len(meta) != 0 {
		t.Fatalf("更新失败不应改消息: %v / %v", payload, meta)
	}
}

// ⑭ 返回对象/标量等非 map 返回值：无保留键 → 无操作（照旧落输出）。
func TestApply_非对象返回值无操作(t *testing.T) {
	st, _, r, _ := newApplyEnv(t)
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原"}, map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "script", "with": {"apply": true, "source": "return [1, 2];"}},
	    {"id": "s2", "type": "script", "with": {"apply": true, "source": "return '标量';"}}
	  ],
	  "edges": [{"from": "s1", "to": "s2"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s）", got.Status, got.Error)
	}
	if v := outputAny(t, nodeRec(t, st, run.ID, "s1")); len(v.([]any)) != 2 {
		t.Fatalf("s1 输出 = %v", v)
	}
	if v := outputAny(t, nodeRec(t, st, run.ID, "s2")); v != "标量" {
		t.Fatalf("s2 输出 = %v", v)
	}
	payload, variables, meta := messageCtx(t, st, "msg-1")
	if payload["title"] != "原" || variables["env"] != "prod" || len(meta) != 0 {
		t.Fatalf("非对象返回值不应改消息: %v / %v / %v", payload, variables, meta)
	}
}

// ⑮ 文档示例同款（对象展开 ...payload / ...variables）：与用户对齐的语义示例
// 原样可跑（goja 支持对象展开），整体替换 + 展开保留原字段。
func TestApply_文档示例展开语法(t *testing.T) {
	st, _, r, _ := newApplyEnv(t)
	mustApplyMessage(t, st, "msg-1",
		map[string]any{"title": "原"}, map[string]string{"env": "prod"})
	spec := mustSpec(t, `{
	  "trigger": {"type": "api"},
	  "nodes": [
	    {"id": "s1", "type": "script", "with": {"apply": true, "source": "return { payload: { ...payload, title: payload.title + '【标记】' }, variables: { ...variables, marked: 'true' }, my_extra: 1 };"}},
	    {"id": "tx", "type": "transform", "with": {"expr": "payload.title"}}
	  ],
	  "edges": [{"from": "s1", "to": "tx"}]
	}`)
	run := mustStart(t, st, "msg-1", spec, Input{
		Payload:   map[string]any{"title": "原"},
		Variables: map[string]string{"env": "prod"},
	})
	if err := r.Execute(context.Background(), run); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := fetchRun(t, st, run.ID); got.Status != core.RunStatusSucceeded {
		t.Fatalf("run 状态 = %s（error=%s）", got.Status, got.Error)
	}
	if v := outputAny(t, nodeRec(t, st, run.ID, "tx")); v != "原【标记】" {
		t.Fatalf("tx 输出 = %v", v)
	}
	payload, variables, meta := messageCtx(t, st, "msg-1")
	if payload["title"] != "原【标记】" || variables["marked"] != "true" || variables["env"] != "prod" {
		t.Fatalf("消息上下文 = %v / %v", payload, variables)
	}
	if meta[store.MetadataOriginalPayload] != `{"title":"原"}` {
		t.Fatalf("__original_payload = %q", meta[store.MetadataOriginalPayload])
	}
}
