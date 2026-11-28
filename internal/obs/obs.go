// Package obs 定义可观测性契约：指标与链路追踪。
// Prometheus 实现与 OTel 封装在本包内；引擎只依赖 Metrics 接口（Nop 可测）。
package obs

import "time"

// DeliveryOutcome 是一次投递尝试的结果分类（指标 label）。
type DeliveryOutcome string

const (
	OutcomeOK         DeliveryOutcome = "ok"         // 成功
	OutcomeRetry      DeliveryOutcome = "retry"      // 可重试失败
	OutcomeDead       DeliveryOutcome = "dead"       // 进死信
	OutcomeSuppressed DeliveryOutcome = "suppressed" // 被策略抑制（failover/quorum 抑制后续）
	OutcomeError      DeliveryOutcome = "error"      // 适配器错误
)

// Metrics 是引擎与 API 的指标出口。实现必须并发安全；Nop() 为无操作实现。
type Metrics interface {
	// NotifyReceived 收到一次通知调用（route 维度）。
	NotifyReceived(routeID string)
	// DeliveryAttempt 一次投递尝试落账（channel/provider/outcome/duration）。
	DeliveryAttempt(channelID, providerID string, outcome DeliveryOutcome, dur time.Duration)
	// RateLimited 渠道触发限流。
	RateLimited(channelID string)
	// BreakerTransition 熔断器状态迁移。
	BreakerTransition(channelID string, from, to string)
	// StrategySuppressed 入队时被策略抑制（去重/免打扰丢弃等，reason: dedup/quiet）。
	StrategySuppressed(routeID, reason string)
}

// Nop 返回无操作实现。
func Nop() Metrics { return nopMetrics{} }

type nopMetrics struct{}

func (nopMetrics) NotifyReceived(string)                                          {}
func (nopMetrics) DeliveryAttempt(string, string, DeliveryOutcome, time.Duration) {}
func (nopMetrics) RateLimited(string)                                             {}
func (nopMetrics) BreakerTransition(string, string, string)                       {}
func (nopMetrics) StrategySuppressed(string, string)                              {}
