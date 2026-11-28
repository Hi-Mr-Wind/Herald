package engine

import (
	"math"
	"math/rand"
	"time"
)

// RetryPolicy 控制单渠道投递的重试行为。
// 重试决策在引擎（ADR-0001）：Provider 只声明失败是否可重试。
type RetryPolicy struct {
	MaxAttempts int           // 最大尝试次数（含首次）
	BaseBackoff time.Duration // 首次退避
	MaxBackoff  time.Duration // 退避上限
	Jitter      float64       // 抖动比例（±），如 0.2 表示 ±20%
}

// NextBackoff 计算第 attempts 次尝试失败后的退避：指数增长 + 抖动，封顶 MaxBackoff。
func (p RetryPolicy) NextBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := float64(p.BaseBackoff) * math.Pow(2, float64(attempts-1))
	if max := float64(p.MaxBackoff); d > max {
		d = max
	}
	if p.Jitter > 0 {
		delta := (rand.Float64()*2 - 1) * p.Jitter
		d *= 1 + delta
	}
	if d < 0 {
		d = 0
	}
	return time.Duration(d)
}
