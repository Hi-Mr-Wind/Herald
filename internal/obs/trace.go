package obs

import (
	"context"
	"os"
	"strconv"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.24.0"
	"go.opentelemetry.io/otel/trace"
)

// tracerName 是全局 tracer 名称。
const tracerName = "herald"

// 消息 metadata 中的系统保留追踪键（跨异步边界传递）：
// enqueue 把自身 span 的 trace_id/span_id 写入消息 metadata，
// worker 读取后以 span link 关联（delivery.attempt → notify.enqueue）。
// 用户 metadata 的同名键会被覆盖（追踪关联优先）。
const (
	MetaTraceID = "trace_id"
	MetaSpanID  = "span_id"
)

// Attr 是 span 属性（otel attribute.KeyValue 的别名）。
// 用 String/Int 等构造：纯值拷贝，无反射，属性写入走轻量路径。
type Attr = attribute.KeyValue

// String/Int/Int64/Float64/Bool 构造 span 属性。
func String(k, v string) Attr  { return attribute.String(k, v) }
func Int(k string, v int) Attr { return attribute.Int(k, v) }
func Int64(k string, v int64) Attr {
	return attribute.Int64(k, v)
}
func Float64(k string, v float64) Attr {
	return attribute.Float64(k, v)
}
func Bool(k string, v bool) Attr { return attribute.Bool(k, v) }

// EndFunc 结束一个 span：可直接 end() 调用；保留 End() 方法兼容既有
// span.End() 调用形态。tracing 未初始化时返回的是空操作。
type EndFunc func()

// End 等价于直接执行 end()。
func (f EndFunc) End() { f() }

func nopEnd() {}

// StartSpan 用 otel.Tracer("herald") 创建 span 并把 span 放进返回的 ctx。
// attrs 在 span 开始时一次性写入；之后补充/覆盖用 SetAttrs。
//
// 未初始化（未调用 InitTracing）时全局是 OTel noop tracer：返回非录制 span、
// end 为空操作 —— 语义零开销，调用方不需要判断是否启用。
func StartSpan(ctx context.Context, name string, attrs ...Attr) (context.Context, EndFunc) {
	return startSpan(ctx, name, nil, attrs)
}

// StartSpanWithLink 同 StartSpan，但带一个 span link。异步/跨进程语义：
// 本 span 自成 trace，link 指向生产侧 span（如 delivery.attempt → notify.enqueue）。
func StartSpanWithLink(ctx context.Context, name string, link trace.Link, attrs ...Attr) (context.Context, EndFunc) {
	return startSpan(ctx, name, []trace.Link{link}, attrs)
}

func startSpan(ctx context.Context, name string, links []trace.Link, attrs []Attr) (context.Context, EndFunc) {
	var opts []trace.SpanStartOption
	if len(attrs) > 0 {
		opts = append(opts, trace.WithAttributes(attrs...))
	}
	if len(links) > 0 {
		opts = append(opts, trace.WithLinks(links...))
	}
	ctx, span := otel.Tracer(tracerName).Start(ctx, name, opts...)
	if !span.IsRecording() {
		// 未初始化/未采样：零开销快路径（不建闭包、下游属性写入也是 no-op）。
		return ctx, nopEnd
	}
	return ctx, func() { span.End() }
}

// SetAttrs 给 ctx 当前 span 补充属性（同 key 覆盖）。未初始化时是 no-op。
func SetAttrs(ctx context.Context, attrs ...Attr) {
	if len(attrs) == 0 {
		return
	}
	trace.SpanFromContext(ctx).SetAttributes(attrs...)
}

// RecordError 给 ctx 当前 span 记录失败事件（exception event + error 状态）。
func RecordError(ctx context.Context, err error) {
	if err == nil {
		return
	}
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// InjectTraceContext 把 ctx 当前 span 的 trace_id/span_id 注入消息 metadata
// （系统保留键 MetaTraceID/MetaSpanID），返回注入后的新 map，不修改入参。
// span 上下文无效（tracing 未初始化或无 span）时原样返回入参：零拷贝零写入。
func InjectTraceContext(ctx context.Context, meta map[string]string) map[string]string {
	sc := trace.SpanFromContext(ctx).SpanContext()
	if !sc.IsValid() {
		return meta
	}
	out := make(map[string]string, len(meta)+2)
	for k, v := range meta {
		out[k] = v
	}
	out[MetaTraceID] = sc.TraceID().String()
	out[MetaSpanID] = sc.SpanID().String()
	return out
}

// LinkFromMetadata 从消息 metadata 复原 enqueue span 上下文并构造 span link
// （异步边界关联）。meta 无合法 trace_id 时返回 false：消息不带链路信息，
// 调用方应起独立 trace。span_id 缺失/非法时 link 退化为 trace 级（SpanID 置零）。
func LinkFromMetadata(meta map[string]string) (trace.Link, bool) {
	raw := meta[MetaTraceID]
	if raw == "" {
		return trace.Link{}, false
	}
	tid, err := trace.TraceIDFromHex(raw)
	if err != nil {
		return trace.Link{}, false
	}
	cfg := trace.SpanContextConfig{TraceID: tid}
	if sid := meta[MetaSpanID]; sid != "" {
		if id, serr := trace.SpanIDFromHex(sid); serr == nil {
			cfg.SpanID = id
		}
	}
	return trace.Link{SpanContext: trace.NewSpanContext(cfg)}, true
}

// InitTracing 装配 OTel TracerProvider 并返回 shutdown 函数。
//   - endpoint 非空：otlptracehttp 导出器 + BatchProcessor + sdk TracerProvider。
//   - endpoint 为空：不装配，返回 nop shutdown。
//
// 采样完全交给 OTel SDK 配置：透传 OTEL_TRACES_SAMPLER / OTEL_TRACES_SAMPLER_ARG
// （always_on / always_off / traceidratio / parentbased_*；ratio 的 ARG 为 0~1 的
// 小数）。未设置或未知值用 SDK 缺省 ParentBased(AlwaysSample)；traceidratio 的
// ARG 非法按 0（不采样）处理。业务代码不做采样决策。
func InitTracing(ctx context.Context, endpoint string) (func(context.Context) error, error) {
	if endpoint == "" {
		return func(context.Context) error { return nil }, nil
	}

	exporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(endpoint),
	)
	if err != nil {
		return nil, err
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(resource.NewWithAttributes(
			semconv.SchemaURL,
			semconv.ServiceName(tracerName),
		)),
		sdktrace.WithSampler(samplerFromEnv()),
	)

	otel.SetTracerProvider(tp)

	return tp.Shutdown, nil
}

// samplerFromEnv 透传 OTel SDK 采样环境变量（见 InitTracing 注释）。
func samplerFromEnv() sdktrace.Sampler {
	switch os.Getenv("OTEL_TRACES_SAMPLER") {
	case "always_on":
		return sdktrace.AlwaysSample()
	case "always_off":
		return sdktrace.NeverSample()
	case "traceidratio":
		return sdktrace.TraceIDRatioBased(samplerRatioArg())
	case "parentbased_always_off":
		return sdktrace.ParentBased(sdktrace.NeverSample())
	case "parentbased_traceidratio":
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(samplerRatioArg()))
	case "", "parentbased_always_on":
		return sdktrace.ParentBased(sdktrace.AlwaysSample())
	default:
		// 未知值不猜：回退 SDK 缺省 ParentBased(AlwaysSample)。
		return sdktrace.ParentBased(sdktrace.AlwaysSample())
	}
}

// samplerRatioArg 解析 OTEL_TRACES_SAMPLER_ARG 为 [0,1] 比例；
// 非法按 0（不采样）处理，缺失同样为 0。
func samplerRatioArg() float64 {
	f, err := strconv.ParseFloat(os.Getenv("OTEL_TRACES_SAMPLER_ARG"), 64)
	if err != nil || f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}
