package api_test

// 链路追踪测试：HTTP 入口 span → notify.enqueue 子 span 的树形关系，
// 以及一次 notify 全链路（HTTP → 入队 → worker 投递）的 trace_id 传递
// 与 delivery.attempt 的 span link（SpanRecorder）。

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/engine"
)

// apiTraceRecorder 装配 SpanRecorder（恒采样），测试结束恢复 noop provider。
func apiTraceRecorder(t *testing.T) *tracetest.SpanRecorder {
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

// apiWaitSpan 轮询等待指定名称的已结束 span。
func apiWaitSpan(t *testing.T, sr *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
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

// apiSpanAttrs 属性 key→字符串化 value。
func apiSpanAttrs(sp sdktrace.ReadOnlySpan) map[string]string {
	m := map[string]string{}
	for _, kv := range sp.Attributes() {
		m[string(kv.Key)] = fmt.Sprint(kv.Value.AsInterface())
	}
	return m
}

func TestTrace_HTTP入口到Enqueue的Span树(t *testing.T) {
	sr := apiTraceRecorder(t)
	h := newHarness(t, "")
	h.bootstrap(t)

	resp, out := h.do(t, "POST", "/v1/notify", map[string]any{
		"route_id": "r-main", "payload": map[string]any{"title": "hi"},
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notify: %d %v", resp.StatusCode, out)
	}
	msgID, _ := out["message_id"].(string)

	httpSpan := apiWaitSpan(t, sr, "http POST /v1/notify")
	enqSpan := apiWaitSpan(t, sr, "notify.enqueue")

	// 树形：notify.enqueue 是 http span 的子 span（同 trace、parent 指向 http span）。
	if enqSpan.Parent().SpanID() != httpSpan.SpanContext().SpanID() {
		t.Errorf("enqueue parent = %s，想要 http span %s",
			enqSpan.Parent().SpanID(), httpSpan.SpanContext().SpanID())
	}
	if enqSpan.SpanContext().TraceID() != httpSpan.SpanContext().TraceID() {
		t.Errorf("enqueue trace = %s，http trace = %s（应同 trace）",
			enqSpan.SpanContext().TraceID(), httpSpan.SpanContext().TraceID())
	}

	// 入口 span 属性：http.method/status、actor、message_id。
	attrs := apiSpanAttrs(httpSpan)
	for k, want := range map[string]string{
		"http.method": "POST",
		"http.status": "202",
		"message_id":  msgID,
	} {
		if attrs[k] != want {
			t.Errorf("http span 属性 %s = %q，想要 %q", k, attrs[k], want)
		}
	}
	if attrs["actor"] == "" {
		t.Errorf("http span 缺 actor 属性: %v", attrs)
	}
}

func TestTrace_一次Notify全链路关联(t *testing.T) {
	sr := apiTraceRecorder(t)
	h := newHarness(t, "")
	h.bootstrap(t)

	_, out := h.do(t, "POST", "/v1/notify", map[string]any{
		"route_id": "r-main", "payload": map[string]any{"title": "hi"},
	})
	msgID, _ := out["message_id"].(string)

	// worker 同进程投递（同全局 TracerProvider）。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &engine.Worker{
		Store: h.st, Plugins: h.reg,
		Policy:  engine.RetryPolicy{MaxAttempts: 3, BaseBackoff: time.Millisecond, MaxBackoff: 10 * time.Millisecond},
		Workers: 2, Poll: 5 * time.Millisecond, Lease: 2 * time.Second, Timeout: time.Second,
	}
	go func() { _ = w.Run(ctx) }()

	deadline := time.Now().Add(3 * time.Second)
	sent := false
	for time.Now().Before(deadline) {
		_, o := h.do(t, "GET", "/v1/messages/"+msgID, nil)
		if o["status"] == core.MessageStatusSent {
			sent = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !sent {
		t.Fatal("全链路未在超时内送达")
	}

	httpSpan := apiWaitSpan(t, sr, "http POST /v1/notify")
	enqSpan := apiWaitSpan(t, sr, "notify.enqueue")
	att := apiWaitSpan(t, sr, "delivery.attempt")

	// 全链路关联：attempt 的 link 精确指向 enqueue span，link trace 即入口 trace。
	if len(att.Links()) != 1 {
		t.Fatalf("delivery.attempt 应有 1 个 link，得到 %d", len(att.Links()))
	}
	link := att.Links()[0].SpanContext
	if link.TraceID() != httpSpan.SpanContext().TraceID() {
		t.Errorf("link trace_id = %s，想要入口 trace %s",
			link.TraceID(), httpSpan.SpanContext().TraceID())
	}
	if link.SpanID() != enqSpan.SpanContext().SpanID() {
		t.Errorf("link span_id = %s，想要 enqueue span %s",
			link.SpanID(), enqSpan.SpanContext().SpanID())
	}
}
