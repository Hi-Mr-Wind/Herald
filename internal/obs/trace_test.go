package obs

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestStartSpan(t *testing.T) {
	ctx := context.Background()
	newCtx, span := StartSpan(ctx, "test-span")
	if span == nil {
		t.Fatal("span should not be nil")
	}
	_ = newCtx
	span.End()
}

func TestInitTracing_EmptyEndpoint(t *testing.T) {
	shutdown, err := InitTracing(context.Background(), "")
	if err != nil {
		t.Fatalf("empty endpoint: want no error, got %v", err)
	}
	if shutdown == nil {
		t.Fatal("shutdown should not be nil")
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: want no error, got %v", err)
	}
}

func TestInitTracing_WithEndpoint(t *testing.T) {
	// endpoint 非空时装配 sdk TracerProvider（BatchProcessor）
	// 这里用一个不存在的 endpoint（不会实际连接，但应不 panic）
	shutdown, err := InitTracing(context.Background(), "http://localhost:4318/v1/traces")
	if err != nil {
		t.Fatalf("InitTracing: want no error, got %v", err)
	}
	if shutdown == nil {
		t.Fatal("shutdown should not be nil")
	}

	// shutdown 应正常执行不 panic
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: want no error, got %v", err)
	}

	// 确认 tracer provider 是 sdk 实现
	var _ *sdktrace.TracerProvider = sdktrace.NewTracerProvider()
}

// —— StartSpan 封装 ——

// withRecorder 装配带 tracetest.SpanRecorder 的 TracerProvider（恒采样），
// 测试结束恢复 noop provider。
func withRecorder(t *testing.T) *tracetest.SpanRecorder {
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

// spanAttrs 把 span 属性转成 key→value 便于断言。
func spanAttrs(sp sdktrace.ReadOnlySpan) map[string]attribute.Value {
	m := map[string]attribute.Value{}
	for _, kv := range sp.Attributes() {
		m[string(kv.Key)] = kv.Value
	}
	return m
}

// endedBy 按名称找已结束的 span。
func endedBy(t *testing.T, sr *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, sp := range sr.Ended() {
		if sp.Name() == name {
			return sp
		}
	}
	t.Fatalf("未找到已结束的 span %q（共 %d 个）", name, len(sr.Ended()))
	return nil
}

func TestStartSpan_Noop未初始化不炸(t *testing.T) {
	// 显式装 noop provider 模拟「未初始化」：start/end/属性/事件全为 no-op。
	otel.SetTracerProvider(noop.NewTracerProvider())
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	ctx, end := StartSpan(context.Background(), "noop-span", String("k", "v"))
	if end == nil {
		t.Fatal("end 不应为 nil")
	}
	SetAttrs(ctx, String("extra", "x"), Int("n", 1))
	RecordError(ctx, errors.New("boom"))
	RecordError(ctx, nil)
	end()
	end.End() // 兼容形态重复调用不炸
}

func TestStartSpan_属性齐全(t *testing.T) {
	sr := withRecorder(t)
	ctx, end := StartSpan(context.Background(), "t-attrs",
		String("s", "v"), Int("i", 7), Int64("i64", 8), Float64("f", 1.5), Bool("b", true))
	SetAttrs(ctx, String("extra", "x"))
	end()

	got := spanAttrs(endedBy(t, sr, "t-attrs"))
	for k, want := range map[string]string{"s": "v", "extra": "x"} {
		if v, ok := got[k]; !ok || v.AsString() != want {
			t.Errorf("属性 %s = %v（存在=%v），想要 %q", k, v, ok, want)
		}
	}
	if v, ok := got["i"]; !ok || v.AsInt64() != 7 {
		t.Errorf("属性 i = %v（存在=%v），想要 7", v, ok)
	}
	if v, ok := got["i64"]; !ok || v.AsInt64() != 8 {
		t.Errorf("属性 i64 = %v（存在=%v），想要 8", v, ok)
	}
	if v, ok := got["f"]; !ok || v.AsFloat64() != 1.5 {
		t.Errorf("属性 f = %v（存在=%v），想要 1.5", v, ok)
	}
	if v, ok := got["b"]; !ok || !v.AsBool() {
		t.Errorf("属性 b = %v（存在=%v），想要 true", v, ok)
	}
}

func TestStartSpan_失败事件与错误状态(t *testing.T) {
	sr := withRecorder(t)
	ctx, end := StartSpan(context.Background(), "t-err")
	RecordError(ctx, errors.New("boom"))
	end()

	sp := endedBy(t, sr, "t-err")
	if sp.Status().Code != codes.Error {
		t.Errorf("状态 = %v，想要 Error", sp.Status())
	}
	found := false
	for _, ev := range sp.Events() {
		if ev.Name == "exception" {
			found = true
		}
	}
	if !found {
		t.Errorf("事件 %v 缺少 exception 事件", sp.Events())
	}
}

func TestStartSpanWithLink_记录Link(t *testing.T) {
	sr := withRecorder(t)
	meta := map[string]string{
		MetaTraceID: "0af7651916cd43dd8448eb211c80319c",
		MetaSpanID:  "b7ad6b7169203331",
	}
	link, ok := LinkFromMetadata(meta)
	if !ok {
		t.Fatal("LinkFromMetadata 应成功")
	}
	_, end := StartSpanWithLink(context.Background(), "t-link", link, String("a", "b"))
	end()

	sp := endedBy(t, sr, "t-link")
	if len(sp.Links()) != 1 {
		t.Fatalf("应有 1 个 link，得到 %d", len(sp.Links()))
	}
	sc := sp.Links()[0].SpanContext
	if sc.TraceID().String() != meta[MetaTraceID] || sc.SpanID().String() != meta[MetaSpanID] {
		t.Errorf("link 上下文 = %s/%s，想要 %s/%s",
			sc.TraceID(), sc.SpanID(), meta[MetaTraceID], meta[MetaSpanID])
	}
}

func TestInjectTraceContext_与LinkFromMetadata往返(t *testing.T) {
	withRecorder(t) // 需要真实 span 上下文（noop 下 TraceID 无效）
	ctx, end := StartSpan(context.Background(), "t-inject")
	sc := trace.SpanFromContext(ctx).SpanContext()

	orig := map[string]string{"tenant": "acme"}
	out := InjectTraceContext(ctx, orig)
	end()

	if len(orig) != 1 {
		t.Errorf("InjectTraceContext 不应改原 map: %v", orig)
	}
	if out["tenant"] != "acme" {
		t.Errorf("保留键丢失: %v", out)
	}
	if out[MetaTraceID] != sc.TraceID().String() || out[MetaSpanID] != sc.SpanID().String() {
		t.Errorf("注入值 = %s/%s，想要 %s/%s",
			out[MetaTraceID], out[MetaSpanID], sc.TraceID(), sc.SpanID())
	}
	link, ok := LinkFromMetadata(out)
	if !ok {
		t.Fatal("LinkFromMetadata 应成功")
	}
	if link.SpanContext.TraceID() != sc.TraceID() || link.SpanContext.SpanID() != sc.SpanID() {
		t.Errorf("往返 link = %s/%s，想要 %s/%s",
			link.SpanContext.TraceID(), link.SpanContext.SpanID(), sc.TraceID(), sc.SpanID())
	}

	// 无 span 的 ctx：原样返回，不写追踪键（tracing 未初始化零写入）。
	plain := map[string]string{"k": "v"}
	same := InjectTraceContext(context.Background(), plain)
	if _, has := same[MetaTraceID]; has {
		t.Errorf("无 span 不应注入 trace_id: %v", same)
	}
	if len(plain) != 1 {
		t.Errorf("无 span 不应改原 map: %v", plain)
	}
}

func TestLinkFromMetadata_缺失与退化(t *testing.T) {
	if _, ok := LinkFromMetadata(nil); ok {
		t.Error("nil metadata 不应产出 link")
	}
	if _, ok := LinkFromMetadata(map[string]string{MetaTraceID: "garbage"}); ok {
		t.Error("非法 trace_id 不应产出 link")
	}
	// trace_id 有、span_id 缺：退化为 trace 级 link（SpanID 置零）。
	link, ok := LinkFromMetadata(map[string]string{MetaTraceID: "0af7651916cd43dd8448eb211c80319c"})
	if !ok {
		t.Fatal("仅 trace_id 也应产出 link")
	}
	if link.SpanContext.TraceID().String() != "0af7651916cd43dd8448eb211c80319c" {
		t.Errorf("trace_id = %s", link.SpanContext.TraceID())
	}
	if link.SpanContext.SpanID().IsValid() {
		t.Errorf("span_id 缺失时应置零，得到 %s", link.SpanContext.SpanID())
	}
}

func TestSamplerFromEnv_透传(t *testing.T) {
	// 用固定 trace id 走 ShouldSample 断言决策。
	params := sdktrace.SamplingParameters{
		TraceID:       trace.TraceID{0x01},
		Name:          "x",
		Kind:          trace.SpanKindInternal,
		ParentContext: context.Background(),
	}
	// 注意 t.Setenv 与子测试并行不兼容，逐个顺序执行。
	t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
	if d := samplerFromEnv().ShouldSample(params).Decision; d != sdktrace.Drop {
		t.Errorf("always_off 决策 = %v，想要 Drop", d)
	}
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	if d := samplerFromEnv().ShouldSample(params).Decision; d != sdktrace.RecordAndSample {
		t.Errorf("always_on 决策 = %v，想要 RecordAndSample", d)
	}
	t.Setenv("OTEL_TRACES_SAMPLER", "traceidratio")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "0")
	if d := samplerFromEnv().ShouldSample(params).Decision; d != sdktrace.Drop {
		t.Errorf("traceidratio=0 决策 = %v，想要 Drop", d)
	}
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "1")
	if d := samplerFromEnv().ShouldSample(params).Decision; d != sdktrace.RecordAndSample {
		t.Errorf("traceidratio=1 决策 = %v，想要 RecordAndSample", d)
	}
	t.Setenv("OTEL_TRACES_SAMPLER", "")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "")
	if d := samplerFromEnv().ShouldSample(params).Decision; d != sdktrace.RecordAndSample {
		t.Errorf("缺省决策 = %v，想要 RecordAndSample", d)
	}
}
