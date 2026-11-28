package obs

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// ---------------------------------------------------------------------------
// Prom —— Prometheus 指标实现
// ---------------------------------------------------------------------------

// Prom 用 prometheus/client_golang 实现 Metrics 接口。
// 自备 Registerer，避免重复注册 panic。
type Prom struct {
	notifyReceived     *prometheus.CounterVec
	deliveryAttempts   *prometheus.CounterVec
	deliveryDuration   *prometheus.HistogramVec
	rateLimited        *prometheus.CounterVec
	breakerTransitions *prometheus.CounterVec
	strategySuppressed *prometheus.CounterVec

	registry *prometheus.Registry
}

// NewProm 返回 Prometheus 指标实现。reg 为 nil 时使用新 Registry。
func NewProm(reg prometheus.Registerer) *Prom {
	if reg == nil {
		reg = prometheus.NewRegistry()
	}

	p := &Prom{
		notifyReceived: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "herald_notify_received_total",
			Help: "Total notification requests received per route.",
		}, []string{"route"}),
		deliveryAttempts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "herald_delivery_attempts_total",
			Help: "Total delivery attempts per channel/provider/outcome.",
		}, []string{"channel", "provider", "outcome"}),
		deliveryDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "herald_delivery_duration_seconds",
			Help:    "Delivery attempt duration in seconds per channel/provider.",
			Buckets: prometheus.DefBuckets,
		}, []string{"channel", "provider"}),
		rateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "herald_rate_limited_total",
			Help: "Total rate-limited events per channel.",
		}, []string{"channel"}),
		breakerTransitions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "herald_breaker_transitions_total",
			Help: "Total breaker state transitions per channel.",
		}, []string{"channel", "from", "to"}),
		strategySuppressed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "herald_strategy_suppressed_total",
			Help: "Total strategy-suppressed events per route/reason.",
		}, []string{"route", "reason"}),
	}

	reg.MustRegister(
		p.notifyReceived,
		p.deliveryAttempts,
		p.deliveryDuration,
		p.rateLimited,
		p.breakerTransitions,
		p.strategySuppressed,
	)

	// 保存 registry 供 Handler() 使用
	if r, ok := reg.(*prometheus.Registry); ok {
		p.registry = r
	} else {
		p.registry = prometheus.NewRegistry()
		_ = p.registry
	}

	return p
}

// Handler 返回 /metrics HTTP handler。
func (p *Prom) Handler() http.Handler {
	if p.registry != nil {
		return promhttp.HandlerFor(p.registry, promhttp.HandlerOpts{})
	}
	return promhttp.Handler()
}

// NotifyReceived 实现 Metrics。
func (p *Prom) NotifyReceived(routeID string) {
	p.notifyReceived.WithLabelValues(routeID).Inc()
}

// DeliveryAttempt 实现 Metrics。
func (p *Prom) DeliveryAttempt(channelID, providerID string, outcome DeliveryOutcome, dur time.Duration) {
	p.deliveryAttempts.WithLabelValues(channelID, providerID, string(outcome)).Inc()
	p.deliveryDuration.WithLabelValues(channelID, providerID).Observe(dur.Seconds())
}

// RateLimited 实现 Metrics。
func (p *Prom) RateLimited(channelID string) {
	p.rateLimited.WithLabelValues(channelID).Inc()
}

// BreakerTransition 实现 Metrics。
func (p *Prom) BreakerTransition(channelID string, from, to string) {
	p.breakerTransitions.WithLabelValues(channelID, from, to).Inc()
}

// StrategySuppressed 实现 Metrics。
func (p *Prom) StrategySuppressed(routeID, reason string) {
	p.strategySuppressed.WithLabelValues(routeID, reason).Inc()
}
