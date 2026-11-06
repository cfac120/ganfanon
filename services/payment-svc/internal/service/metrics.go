package service

import "github.com/prometheus/client_golang/prometheus"

// Metrics 是本服务两个已登记指标（GC52）的窄接口；测试注入 fake。
// payment_succeeded_after_cancel_total 的递增点在 order-svc（OR13 ③），本服务不实现。
type Metrics interface {
	IncReopenExhausted(paymentType string)
	IncRedisWriteFailed(op string)
}

// promMetrics 经传入 registerer 注册两个 CounterVec（生产传 prometheus.DefaultRegisterer，
// 与 otelx.StartMetricsServer 的 promhttp.Handler() 同表，OT7）。
type promMetrics struct {
	reopenExhausted  *prometheus.CounterVec
	redisWriteFailed *prometheus.CounterVec
}

// NewPromMetrics 构造并注册（MustRegister：重复注册 / 名字冲突即 panic，装配错误 fail-fast）。
func NewPromMetrics(registerer prometheus.Registerer) Metrics {
	m := &promMetrics{
		reopenExhausted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "payment_reopen_exhausted_total",
			Help: "支付单重开累计上限（5 张）拒绝次数，按 payment_type 分维（GC52）",
		}, []string{"payment_type"}),
		redisWriteFailed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "redis_write_failed_total",
			Help: "payment-svc Redis 写失败次数，按 op 分维（GC52；Query / Close 读 CONFIRM 键归 CONFIRM）",
		}, []string{"op"}),
	}
	registerer.MustRegister(m.reopenExhausted, m.redisWriteFailed)
	return m
}

func (m *promMetrics) IncReopenExhausted(paymentType string) {
	m.reopenExhausted.WithLabelValues(paymentType).Inc()
}

func (m *promMetrics) IncRedisWriteFailed(op string) {
	m.redisWriteFailed.WithLabelValues(op).Inc()
}
