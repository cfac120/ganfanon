package order

import (
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// PromMetrics GC52 服务自有指标（显式注入 registerer 注册；公共 HTTP/gRPC/
// Outbox/consumer/JWT 指标复用 pkg 不复制；payment_reopen_exhausted_total 由
// payment-svc 产生，本服务无递增点）。预置全序列使 /metrics 启动即暴露。
type PromMetrics struct {
	sagaFailure     *prometheus.CounterVec
	afterCancel     prometheus.Counter
	afterCompleted  prometheus.Counter
	stuck           *prometheus.GaugeVec
	uploadRejected  *prometheus.CounterVec
	presignRejected *prometheus.CounterVec
	redisFailed     *prometheus.CounterVec
}

// 回流拒绝 reason 值域（GC29 / GC39 本服务判据：大小 / MIME / 对象缺失）。
const (
	RejectSizeExceeded = "size_exceeded"
	RejectMIMEMismatch = "mime_mismatch"
	RejectHeadMissing  = "head_missing"
)

// NewPromMetrics 注册并预置全部自有序列。
func NewPromMetrics(reg prometheus.Registerer) *PromMetrics {
	f := promauto.With(reg)
	m := &PromMetrics{
		sagaFailure: f.NewCounterVec(prometheus.CounterOpts{
			Name: "order_saga_compensation_failure_total",
			Help: "Saga 补偿十次耗尽计数（action ∈ 五类 Saga action，仅耗尽时递增）",
		}, []string{"action"}),
		afterCancel: f.NewCounter(prometheus.CounterOpts{
			Name: "payment_succeeded_after_cancel_total",
			Help: "取消后发现迟到 SUCCESS 并触发自动退款的次数",
		}),
		afterCompleted: f.NewCounter(prometheus.CounterOpts{
			Name: "payment_succeeded_after_completed_total",
			Help: "人工完结后发现竞态新 SUCCESS 并触发自动退款的次数",
		}),
		stuck: f.NewGaugeVec(prometheus.GaugeOpts{
			Name: "order_stuck_count",
			Help: "当前滞留订单数（四档逐轮 Set，无匹配置 0；Gauge 不用 _total 后缀）",
		}, []string{"status"}),
		uploadRejected: f.NewCounterVec(prometheus.CounterOpts{
			Name: "upload_rejected_total",
			Help: "媒体回流复核拒绝计数（reason ∈ size_exceeded / mime_mismatch / head_missing）",
		}, []string{"reason"}),
		presignRejected: f.NewCounterVec(prometheus.CounterOpts{
			Name: "upload_presign_rejected_total",
			Help: "预签名限流拒绝计数（reason ∈ daily_quota / concurrent_limit，GC29a）",
		}, []string{"reason"}),
		redisFailed: f.NewCounterVec(prometheus.CounterOpts{
			Name: "redis_write_failed_total",
			Help: "Redis 写失败计数（本服务 op ∈ lock_acquire / lock_renew）",
		}, []string{"op"}),
	}
	for _, a := range []string{
		string(model.SagaCancelPending), string(model.SagaCancelBeforeProduction), string(model.SagaCancelInProduction),
		string(model.SagaRefundAfterCancel), string(model.SagaRefundAfterCompleted),
	} {
		m.sagaFailure.WithLabelValues(a)
	}
	for _, s := range []string{"PENDING", "SOURCING", "SOURCING_REVIEW", "SHIPPED"} {
		m.stuck.WithLabelValues(s).Set(0)
	}
	for _, r := range []string{RejectSizeExceeded, RejectMIMEMismatch, RejectHeadMissing} {
		m.uploadRejected.WithLabelValues(r)
	}
	for _, r := range []string{"daily_quota", "concurrent_limit"} {
		m.presignRejected.WithLabelValues(r)
	}
	for _, op := range []string{"lock_acquire", "lock_renew"} {
		m.redisFailed.WithLabelValues(op)
	}
	return m
}

func (m *PromMetrics) IncSagaCompensationFailure(action string) {
	m.sagaFailure.WithLabelValues(action).Inc()
}
func (m *PromMetrics) IncPaymentSucceededAfterCancel()    { m.afterCancel.Inc() }
func (m *PromMetrics) IncPaymentSucceededAfterCompleted() { m.afterCompleted.Inc() }
func (m *PromMetrics) SetStuckCount(status string, count int) {
	m.stuck.WithLabelValues(status).Set(float64(count))
}
func (m *PromMetrics) IncUploadRejected(reason string) {
	m.uploadRejected.WithLabelValues(reason).Inc()
}
func (m *PromMetrics) IncUploadPresignRejected(reason string) {
	m.presignRejected.WithLabelValues(reason).Inc()
}
func (m *PromMetrics) IncRedisWriteFailed(op string) { m.redisFailed.WithLabelValues(op).Inc() }
