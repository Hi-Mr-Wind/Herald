package engine_test

// 链路追踪测试：enqueue→attempt 的 trace_id 传递与 span link 断言（SpanRecorder）。
//
// 断言的 span 树形状：
//   - notify.enqueue：入队子 span（API 调用时挂 http span 下），属性
//     route_id/message_id/deduped；
//   - delivery.attempt：投递尝试 span，自成 trace，以 span link 指向
//     enqueue span（异步语义）；消息 metadata 无 trace_id 时独立 trace。

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/obs"
)

// traceRecorder 装配 SpanRecorder（恒采样），测试结束恢复 noop provider。
func traceRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(sr),
	)
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(noop.NewTracerProvider())
	})
	return sr
}

// waitSpan 轮询等待指定名称的已结束 span（worker 异步落账）。
func waitSpan(t *testing.T, sr *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, sp := range sr.Ended() {
			if sp.Name() == name {
				return sp
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("未等到 span %q（共 %d 个已结束）", name, len(sr.Ended()))
	return nil
}

// spanAttrMap 属性 key→字符串化 value（bool/int 等同样适用）。
func spanAttrMap(sp sdktrace.ReadOnlySpan) map[string]string {
	m := map[string]string{}
	for _, kv := range sp.Attributes() {
		m[string(kv.Key)] = fmt.Sprint(kv.Value.AsInterface())
	}
	return m
}

func TestTrace_Enqueue写trace_id与span属性(t *testing.T) {
	sr := traceRecorder(t)
	st, _, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})

	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{
		RouteID: "r-main", Payload: map[string]any{"title": "hi"},
	})
	if err != nil || !res.Created {
		t.Fatalf("Enqueue = %+v, %v", res, err)
	}

	sp := waitSpan(t, sr, "notify.enqueue")
	attrs := spanAttrMap(sp)
	if attrs["route_id"] != "r-main" {
		t.Errorf("route_id = %q", attrs["route_id"])
	}
	if attrs["message_id"] != res.MessageID {
		t.Errorf("message_id = %q，想要 %q", attrs["message_id"], res.MessageID)
	}
	if attrs["deduped"] != "false" {
		t.Errorf("deduped = %q，想要 false", attrs["deduped"])
	}

	// trace_id 传递：消息 metadata 携带 enqueue span 的 trace_id/span_id。
	d := detail(t, st, res.MessageID)
	if d.Message.Metadata[obs.MetaTraceID] != sp.SpanContext().TraceID().String() {
		t.Errorf("metadata trace_id = %q，想要 %q",
			d.Message.Metadata[obs.MetaTraceID], sp.SpanContext().TraceID())
	}
	if d.Message.Metadata[obs.MetaSpanID] != sp.SpanContext().SpanID().String() {
		t.Errorf("metadata span_id = %q，想要 %q",
			d.Message.Metadata[obs.MetaSpanID], sp.SpanContext().SpanID())
	}
}

func TestTrace_Enqueue去重命中Deduped属性(t *testing.T) {
	sr := traceRecorder(t)
	_, _, enq := setupStrategy(t,
		`{"type":"fanout","dedup_window":"5m","dedup_key_expr":"payload.alert_id"}`,
		[]string{"ch-a"}, okFn)
	enq.Dedup = newFakeDedup()

	r1, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{
		RouteID: "r-pol", Payload: map[string]any{"alert_id": "A1"},
	})
	if err != nil || !r1.Created {
		t.Fatalf("首条应创建: %+v, %v", r1, err)
	}
	if _, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{
		RouteID: "r-pol", Payload: map[string]any{"alert_id": "A1"},
	}); err != nil {
		t.Fatal(err)
	}

	// 第二条（去重命中）的 span：deduped=true、message_id=首条消息 ID。
	for _, sp := range sr.Ended() {
		if sp.Name() != "notify.enqueue" {
			continue
		}
		attrs := spanAttrMap(sp)
		if attrs["deduped"] == "true" {
			if attrs["message_id"] != r1.MessageID {
				t.Errorf("去重命中 message_id = %q，想要首条 %q", attrs["message_id"], r1.MessageID)
			}
			return
		}
	}
	t.Error("没有 deduped=true 的 notify.enqueue span")
}

func TestTrace_DeliveryAttempt_Link指向Enqueue(t *testing.T) {
	sr := traceRecorder(t)
	st, reg, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true, ExternalID: "ext-1"}, nil
	})

	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{
		RouteID: "r-main", Payload: map[string]any{"title": "hi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	runWorker(t, st, reg)
	waitStatus(t, st, res.MessageID, core.MessageStatusSent, 3*time.Second)

	enqSpan := waitSpan(t, sr, "notify.enqueue")
	att := waitSpan(t, sr, "delivery.attempt")

	// link 断言：attempt 以 span link 指向 enqueue span（trace_id 跨异步边界传递）。
	if len(att.Links()) != 1 {
		t.Fatalf("delivery.attempt 应有 1 个 link，得到 %d", len(att.Links()))
	}
	link := att.Links()[0].SpanContext
	if link.TraceID() != enqSpan.SpanContext().TraceID() {
		t.Errorf("link trace_id = %s，想要 %s（trace_id 未传递）",
			link.TraceID(), enqSpan.SpanContext().TraceID())
	}
	if link.SpanID() != enqSpan.SpanContext().SpanID() {
		t.Errorf("link span_id = %s，想要 %s（应精确指向 enqueue span）",
			link.SpanID(), enqSpan.SpanContext().SpanID())
	}
	// 异步语义：attempt 自成 trace（独立根 span，非 enqueue 的子 span）。
	if att.SpanContext().TraceID() == enqSpan.SpanContext().TraceID() {
		t.Error("delivery.attempt 不应与 enqueue 同 trace（应自成 trace + link）")
	}
	if att.Parent().SpanID().IsValid() {
		t.Errorf("delivery.attempt 应为根 span，parent = %v", att.Parent())
	}

	// 属性齐全：channel_id/provider_id/attempt/outcome/latency_ms。
	attrs := spanAttrMap(att)
	for k, want := range map[string]string{
		"channel_id": "ch-main", "provider_id": "webhook-test",
		"message_id": res.MessageID, "attempt": "1", "outcome": "ok",
	} {
		if attrs[k] != want {
			t.Errorf("属性 %s = %q，想要 %q", k, attrs[k], want)
		}
	}
	if _, ok := attrs["latency_ms"]; !ok {
		t.Errorf("缺少 latency_ms 属性: %v", attrs)
	}
}

func TestTrace_无trace_id时独立Trace无Link(t *testing.T) {
	// 入队阶段 tracing 未初始化（消息 metadata 不带 trace_id），worker 阶段启用：
	// delivery.attempt 应为无 link 的独立 trace。
	otel.SetTracerProvider(noop.NewTracerProvider())
	st, reg, enq := setup(t, func(*core.Message, json.RawMessage) (*core.SendResult, error) {
		return &core.SendResult{OK: true}, nil
	})
	res, err := enq.Enqueue(context.Background(), engine.EnqueueRequest{
		RouteID: "r-main", Payload: map[string]any{"title": "hi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := detail(t, st, res.MessageID).Message.Metadata[obs.MetaTraceID]; has {
		t.Fatal("tracing 未初始化时不应写 trace_id")
	}

	sr := traceRecorder(t)
	runWorker(t, st, reg)
	waitStatus(t, st, res.MessageID, core.MessageStatusSent, 3*time.Second)

	att := waitSpan(t, sr, "delivery.attempt")
	if len(att.Links()) != 0 {
		t.Errorf("消息无 trace_id 时不应有 link: %v", att.Links())
	}
	if !att.SpanContext().IsValid() {
		t.Error("attempt span 上下文应有效")
	}
}
