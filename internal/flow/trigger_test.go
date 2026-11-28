package flow

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/mqtt"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// —— fake mqtt.Client（记录 Subscribe 调用）——

type fakeSub struct {
	opts      mqtt.SubscribeOpts
	handler   mqtt.Handler
	cancelled bool
}

// fakeMQTT 实现 mqtt.Client：只记录订阅，Publish/Close 无操作。
type fakeMQTT struct {
	mu     sync.Mutex
	subs   []fakeSub
	subErr error // 非 nil 时 Subscribe 返回它
}

func (f *fakeMQTT) Publish(ctx context.Context, o mqtt.PublishOpts) error { return nil }

func (f *fakeMQTT) Subscribe(ctx context.Context, o mqtt.SubscribeOpts, h mqtt.Handler) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.subErr != nil {
		return nil, f.subErr
	}
	idx := len(f.subs)
	f.subs = append(f.subs, fakeSub{opts: o, handler: h})
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.subs[idx].cancelled = true
	}, nil
}

func (f *fakeMQTT) Close() error { return nil }

// live 返回未取消的订阅（按建立顺序）。
func (f *fakeMQTT) live() []fakeSub {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeSub
	for _, s := range f.subs {
		if !s.cancelled {
			out = append(out, s)
		}
	}
	return out
}

// —— payload 映射（DSL §2「MQTT 触发器」）——

func TestMapTriggerPayload(t *testing.T) {
	// JSON object → 直接作 payload。
	m := mapTriggerPayload(`{"k":"v","n":1}`)
	if m["k"] != "v" || m["n"] != float64(1) {
		t.Fatalf("JSON object 映射错误: %+v", m)
	}
	// JSON array → {"value": 解析值}。
	m = mapTriggerPayload(`[1,2]`)
	arr, ok := m["value"].([]any)
	if !ok || len(arr) != 2 {
		t.Fatalf("JSON array 映射错误: %+v", m)
	}
	// JSON 标量 → {"value": 解析值}。
	m = mapTriggerPayload(`42`)
	if m["value"] != float64(42) {
		t.Fatalf("JSON 标量映射错误: %+v", m)
	}
	// 纯文本 / 非法 JSON → {"text": 原文}（解析失败不算错误）。
	for _, raw := range []string{"hello world", `{"bad`, "", "null-ish"} {
		m = mapTriggerPayload(raw)
		if len(m) != 1 || m["text"] != raw {
			t.Fatalf("文本 %q 映射错误: %+v", raw, m)
		}
	}
}

// —— ${ENV:NAME} 插值（DSL §2）——

func TestResolveEnvRefs(t *testing.T) {
	t.Setenv("TRIG_SECRET", "s3cret")

	got, err := resolveEnvRefs("password", "${ENV:TRIG_SECRET}")
	if err != nil || got != "s3cret" {
		t.Fatalf("单引用解析: got=%q err=%v", got, err)
	}
	got, err = resolveEnvRefs("topic", "alerts/${ENV:TRIG_SECRET}/#")
	if err != nil || got != "alerts/s3cret/#" {
		t.Fatalf("内嵌引用解析: got=%q err=%v", got, err)
	}
	// 解析不到（未设置）→ 失败。
	if _, err := resolveEnvRefs("username", "u-${ENV:TRIG_NOT_SET}"); err == nil {
		t.Fatal("未设置变量应解析失败")
	}
	// 解析不到（空值）→ 失败。
	t.Setenv("TRIG_EMPTY", "")
	if _, err := resolveEnvRefs("password", "${ENV:TRIG_EMPTY}"); err == nil {
		t.Fatal("空变量应解析失败")
	}
	// 无插值原样返回。
	got, err = resolveEnvRefs("topic", "plain/topic")
	if err != nil || got != "plain/topic" {
		t.Fatalf("无插值: got=%q err=%v", got, err)
	}
}

// —— trigger.config → SubscribeOpts ——

func TestParseMQTTTrigger(t *testing.T) {
	t.Setenv("TRIG_PW", "pw-value")

	cfg := json.RawMessage(`{
	  "host": "broker.internal", "port": 1883, "topic": "alerts/${ENV:TRIG_PW}/#", "qos": 1,
	  "client_id": "herald-alerts", "username": "u", "password": "${ENV:TRIG_PW}",
	  "tls": true }`)
	opts, err := parseMQTTTrigger(cfg)
	if err != nil {
		t.Fatalf("parseMQTTTrigger: %v", err)
	}
	if opts.Host != "broker.internal" || opts.Port != 1883 || opts.Topic != "alerts/pw-value/#" ||
		opts.QoS != 1 || opts.ClientID != "herald-alerts" || opts.Username != "u" ||
		opts.Password != "pw-value" || !opts.TLS {
		t.Fatalf("订阅参数错误: %+v", opts)
	}

	// 缺省值：port=1883、qos=0。
	opts, err = parseMQTTTrigger(json.RawMessage(`{"host":"h","topic":"t"}`))
	if err != nil || opts.Port != 1883 || opts.QoS != 0 {
		t.Fatalf("缺省值错误: opts=%+v err=%v", opts, err)
	}

	cases := []struct {
		name string
		cfg  string
	}{
		{"缺少 config", ``},
		{"config 非法 JSON", `{`},
		{"缺少 host", `{"topic":"t"}`},
		{"缺少 topic", `{"host":"h"}`},
		{"qos 非法", `{"host":"h","topic":"t","qos":2}`},
		{"port 非法", `{"host":"h","topic":"t","port":-1}`},
		{"ENV 解析失败", `{"host":"h","topic":"t","password":"${ENV:TRIG_NOT_SET}"}`},
	}
	for _, c := range cases {
		var raw json.RawMessage
		if c.cfg != "" {
			raw = json.RawMessage(c.cfg)
		}
		if _, err := parseMQTTTrigger(raw); err == nil {
			t.Fatalf("%s 应报错", c.name)
		}
	}
}

// —— TriggerManager.Reconcile：订阅建立/更新/删除 ——

const trigWorkflow = `{
  "trigger": {"type": "mqtt", "config": %s},
  "nodes": [{"id": "t1", "type": "transform", "with": {"expr": "1"}}],
  "edges": []
}`

func mustTriggerRoute(t *testing.T, st store.Store, id, config string) {
	t.Helper()
	now := time.Now()
	if err := st.CreateRoute(context.Background(), store.RouteRecord{
		ID: id, Name: id, Enabled: true,
		Workflow:  json.RawMessage(strings.Replace(trigWorkflow, "%s", config, 1)),
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateRoute %s: %v", id, err)
	}
}

func TestTriggerManagerReconcile(t *testing.T) {
	st := memstore.New()
	fake := &fakeMQTT{}
	var buf bytes.Buffer
	m := NewTriggerManager(st, fake, slog.New(slog.NewTextHandler(&buf, nil)))
	ctx := context.Background()

	// 建立：r1 订阅 topic-a。
	mustTriggerRoute(t, st, "r1", `{"host":"b","topic":"topic-a","qos":1}`)
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	live := fake.live()
	if len(live) != 1 || live[0].opts.Topic != "topic-a" || live[0].opts.QoS != 1 {
		t.Fatalf("建立订阅错误: %+v", live)
	}

	// 无变化：不重建。
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := len(fake.subs); got != 1 {
		t.Fatalf("无变化不应重建订阅，Subscribe 调用 %d 次", got)
	}

	// 更新：r1 改 topic → 旧订阅取消、新订阅建立。
	now := time.Now()
	r1, err := st.GetRoute(ctx, "r1")
	if err != nil {
		t.Fatalf("GetRoute: %v", err)
	}
	r1.Workflow = json.RawMessage(strings.Replace(trigWorkflow, "%s",
		`{"host":"b","topic":"topic-b"}`, 1))
	r1.UpdatedAt = now
	if err := st.UpdateRoute(ctx, *r1); err != nil {
		t.Fatalf("UpdateRoute: %v", err)
	}
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	live = fake.live()
	if len(live) != 1 || live[0].opts.Topic != "topic-b" {
		t.Fatalf("更新订阅错误: %+v", live)
	}
	if len(fake.subs) != 2 || !fake.subs[0].cancelled {
		t.Fatalf("旧订阅应取消: %+v", fake.subs)
	}

	// 同 topic 多路由 = 各自独立订阅。
	mustTriggerRoute(t, st, "r2", `{"host":"b","topic":"topic-b"}`)
	// 非 mqtt 触发器不订阅。
	mustTriggerRoute(t, st, "r3", `{"host":"b","topic":"topic-x"}`)
	r3, _ := st.GetRoute(ctx, "r3")
	r3.Workflow = json.RawMessage(strings.Replace(trigWorkflow, "%s", `{}`, 1))
	r3.Workflow = json.RawMessage(strings.Replace(string(r3.Workflow),
		`"type": "mqtt"`, `"type": "api"`, 1))
	r3.UpdatedAt = now
	if err := st.UpdateRoute(ctx, *r3); err != nil {
		t.Fatalf("UpdateRoute r3: %v", err)
	}
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	live = fake.live()
	if len(live) != 2 {
		t.Fatalf("应有 2 条独立订阅（r1+r2），实际 %+v", live)
	}

	// 删除：r2 删除 → 订阅取消。
	if err := st.DeleteRoute(ctx, "r2"); err != nil {
		t.Fatalf("DeleteRoute: %v", err)
	}
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	live = fake.live()
	if len(live) != 1 || live[0].opts.Topic != "topic-b" {
		t.Fatalf("删除后应仅剩 r1: %+v", live)
	}

	// Shutdown：全部取消，幂等。
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if len(fake.live()) != 0 {
		t.Fatalf("Shutdown 后不应有活跃订阅: %+v", fake.live())
	}
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown 幂等: %v", err)
	}
}

// 配置非法（含 ENV 解析失败）→ 订阅失败并记日志，不影响其他路由。
func TestTriggerManagerReconcileEnvFailure(t *testing.T) {
	st := memstore.New()
	fake := &fakeMQTT{}
	var buf bytes.Buffer
	m := NewTriggerManager(st, fake, slog.New(slog.NewTextHandler(&buf, nil)))
	ctx := context.Background()

	mustTriggerRoute(t, st, "bad", `{"host":"b","topic":"t","password":"${ENV:TRIG_NOT_SET}"}`)
	mustTriggerRoute(t, st, "good", `{"host":"b","topic":"t"}`)
	err := m.Reconcile(ctx)
	if err == nil || !strings.Contains(err.Error(), "TRIG_NOT_SET") {
		t.Fatalf("ENV 解析失败应聚合进错误: %v", err)
	}
	if live := fake.live(); len(live) != 1 {
		t.Fatalf("仅 good 路由应订阅: %+v", live)
	}
	if !strings.Contains(buf.String(), "环境变量") {
		t.Fatalf("订阅失败应记日志: %s", buf.String())
	}
}

// —— 消息 → 消息锚点 + 运行 ——

func TestTriggerManagerMessageStartsRun(t *testing.T) {
	st := memstore.New()
	fake := &fakeMQTT{}
	m := NewTriggerManager(st, fake, slog.Default())
	ctx := context.Background()

	mustTriggerRoute(t, st, "r1", `{"host":"b","topic":"alerts/#","qos":1}`)
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	handler := fake.live()[0].handler

	// JSON payload。
	at := time.Now()
	handler(mqtt.Message{Topic: "alerts/1", Payload: `{"k":"v"}`, QoS: 1, Retain: true, At: at})

	msgs, err := st.ListMessages(ctx, store.MessageFilter{RouteID: "r1"})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("应有 1 条消息锚点: %v %+v", err, msgs)
	}
	msg := msgs[0]
	if msg.Payload["k"] != "v" {
		t.Fatalf("锚点 payload 映射错误: %+v", msg.Payload)
	}
	if msg.Variables["mqtt_topic"] != "alerts/1" || msg.Variables["mqtt_qos"] != "1" ||
		msg.Variables["mqtt_retain"] != "true" {
		t.Fatalf("锚点 variables 错误: %+v", msg.Variables)
	}
	if msg.Status != "queued" || msg.ID == "" {
		t.Fatalf("锚点状态/ID 错误: %+v", msg)
	}

	runs, err := st.ListRuns(ctx, "r1", 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("应有 1 次运行: %v %+v", err, runs)
	}
	run := runs[0]
	if run.MessageID != msg.ID {
		t.Fatalf("运行应锚定消息: run.message=%s msg=%s", run.MessageID, msg.ID)
	}
	var input Input
	if err := json.Unmarshal(run.Input, &input); err != nil {
		t.Fatalf("运行输入解析: %v", err)
	}
	if input.Payload["k"] != "v" || input.Variables["mqtt_topic"] != "alerts/1" {
		t.Fatalf("运行输入错误: %+v", input)
	}
	var spec core.PipelineSpec
	if err := json.Unmarshal(run.Spec, &spec); err != nil || spec.Trigger.Type != "mqtt" {
		t.Fatalf("运行应快照 DSL: %v", err)
	}

	// 纯文本 payload → {"text": 原文}。
	handler(mqtt.Message{Topic: "alerts/2", Payload: "plain text"})
	msgs, err = st.ListMessages(ctx, store.MessageFilter{RouteID: "r1"})
	if err != nil || len(msgs) != 2 {
		t.Fatalf("应有 2 条消息锚点: %v %+v", err, msgs)
	}
	found := false
	for _, mm := range msgs {
		if tv, ok := mm.Payload["text"]; ok {
			if tv != "plain text" {
				t.Fatalf("文本 payload 映射错误: %+v", mm.Payload)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("应有文本 payload 的消息锚点: %+v", msgs)
	}
	runs, _ = st.ListRuns(ctx, "r1", 10)
	if len(runs) != 2 {
		t.Fatalf("每条消息应触发一次运行: %+v", runs)
	}
}

// —— panic 隔离 ——

// panicEnqueueStore 在 Enqueue 时 panic（模拟存储层炸掉）。
type panicEnqueueStore struct {
	store.Store
}

func (panicEnqueueStore) Enqueue(ctx context.Context, msg store.MessageRecord, outs []store.OutboxRecord) (store.EnqueueResult, error) {
	panic("store exploded")
}

func TestTriggerManagerHandlerPanicIsolated(t *testing.T) {
	st := memstore.New()
	fake := &fakeMQTT{}
	var buf bytes.Buffer
	m := NewTriggerManager(panicEnqueueStore{st}, fake, slog.New(slog.NewTextHandler(&buf, nil)))
	ctx := context.Background()

	mustTriggerRoute(t, st, "r1", `{"host":"b","topic":"t"}`)
	if err := m.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// handler 内 panic 不得逃逸（否则打崩 mqtt 客户端回调）。
	fake.live()[0].handler(mqtt.Message{Topic: "t", Payload: "{}"})
	if !strings.Contains(buf.String(), "已隔离") {
		t.Fatalf("panic 应被隔离并记日志: %s", buf.String())
	}
	// 订阅不受影响。
	if len(fake.live()) != 1 {
		t.Fatalf("panic 后订阅应保持: %+v", fake.live())
	}
}
