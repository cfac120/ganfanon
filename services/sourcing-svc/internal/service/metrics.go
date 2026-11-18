package service

import (
	"github.com/prometheus/client_golang/prometheus"
)

// Metrics 服务自有指标（GC52 只登记两项；公共 HTTP / gRPC / Outbox / consumer / JWT 指标
// 复用 pkg、不复制实现）。定义与递增点在本包（组件④⑤），注册接线由组件⑦完成——
// 构造不注册：组件⑨以 prometheus.DefaultRegisterer 显式注册。
type Metrics struct {
	// RankingFailed 截止 / 排序事务失败且保持 OPEN 的计数（无标签；
	// 正常 <3 分支与幂等命中不计，S7 / GC52）。
	RankingFailed prometheus.Counter
	// RedisWriteFailed leader 锁写失败计数（op=lock_acquire / lock_renew，
	// 取值域见 GC28 ⑤）。
	RedisWriteFailed *prometheus.CounterVec
}

// 锁操作 op 取值（GC28 ⑤ 登记：四个 leader 服务共用同一取值域）。
const (
	OpLockAcquire = "lock_acquire"
	OpLockRenew   = "lock_renew"
)

// NewMetrics 构造未注册的指标对象（注册由组件⑦接线到 DefaultRegisterer）。
func NewMetrics() *Metrics {
	return &Metrics{
		RankingFailed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "sourcing_ranking_failed_total",
			Help: "sourcing deadline/ranking transaction failures that left the sourcing OPEN (normal <3 and idempotent hits excluded).",
		}),
		RedisWriteFailed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "redis_write_failed_total",
			Help: "Redis write failures by operation (lock_acquire / lock_renew for leader locks).",
		}, []string{"op"}),
	}
}

// InitSeries 预初始化两个锁 op 序列（GC28 ⑤：/metrics 恒可见两序列）。
func (m *Metrics) InitSeries() {
	if m == nil || m.RedisWriteFailed == nil {
		return
	}
	m.RedisWriteFailed.WithLabelValues(OpLockAcquire)
	m.RedisWriteFailed.WithLabelValues(OpLockRenew)
}

// RankingFailedInc 截止 / 排序事务失败计数（nil 安全：测试与未接线场景不 panic）。
func (m *Metrics) RankingFailedInc() {
	if m == nil || m.RankingFailed == nil {
		return
	}
	m.RankingFailed.Inc()
}

// RedisWriteFailedInc 锁写失败计数（op 取值域见 GC28 ⑤）。
func (m *Metrics) RedisWriteFailedInc(op string) {
	if m == nil || m.RedisWriteFailed == nil {
		return
	}
	m.RedisWriteFailed.WithLabelValues(op).Inc()
}
