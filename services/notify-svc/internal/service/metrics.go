package service

import "github.com/prometheus/client_golang/prometheus"

// 本服务专属指标（GC52 登记，仅此两个；公共指标复用 pkg，不复制）：
//   - kafka_dlq_total{consumer_group,topic} 由 outbox.NewConsumerMetrics 提供
//   - auth_revocation_check_unavailable_total 由 pkg/middleware 定义
//   - http_request_duration_seconds 由 middleware.HTTPMetrics() 提供
const (
	metricEmailAttachmentFailed = "notify_email_attachment_failed_total"
	metricTargetRolesFailed     = "notify_target_roles_resolve_failed_total"

	// ReasonURLExpired / ReasonDownloadFailed 是附件失败的两个 reason 取值（N20）：
	// 不得把非过期失败误记为 URL 过期。
	ReasonURLExpired     = "url_expired"
	ReasonDownloadFailed = "download_failed"
)

// Metrics 是本服务专属指标集合（类型在组件④声明，构造与注册见 NewMetrics）。
type Metrics struct {
	EmailAttachmentFailed    *prometheus.CounterVec
	TargetRolesResolveFailed prometheus.Counter
}

// NewMetrics 构造并注册指标；reg 为 nil 时用默认注册表。
// 两个 reason 序列启动即 Add(0) 预建，保证 /metrics 启动就暴露（GC52）。
// 重复注册复用既有 collector，不 panic。
func NewMetrics(reg prometheus.Registerer) *Metrics {
	if reg == nil {
		reg = prometheus.DefaultRegisterer
	}
	m := &Metrics{
		EmailAttachmentFailed: registerCounterVec(reg, prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: metricEmailAttachmentFailed,
			Help: "Bill-of-lading attachment failures by reason (url_expired / download_failed).",
		}, []string{"reason"})),
		TargetRolesResolveFailed: registerCounter(reg, prometheus.NewCounter(prometheus.CounterOpts{
			Name: metricTargetRolesFailed,
			Help: "target_roles resolution failures via user-svc ListUserIDsByRole (notification #22).",
		})),
	}
	m.EmailAttachmentFailed.WithLabelValues(ReasonURLExpired).Add(0)
	m.EmailAttachmentFailed.WithLabelValues(ReasonDownloadFailed).Add(0)
	return m
}

func registerCounterVec(reg prometheus.Registerer, c *prometheus.CounterVec) *prometheus.CounterVec {
	err := reg.Register(c)
	if err == nil {
		return c
	}
	if are, ok := err.(prometheus.AlreadyRegisteredError); ok {
		if existing, ok := are.ExistingCollector.(*prometheus.CounterVec); ok {
			return existing
		}
	}
	panic("service: register " + metricEmailAttachmentFailed + ": " + err.Error())
}

func registerCounter(reg prometheus.Registerer, c prometheus.Counter) prometheus.Counter {
	err := reg.Register(c)
	if err == nil {
		return c
	}
	if are, ok := err.(prometheus.AlreadyRegisteredError); ok {
		if existing, ok := are.ExistingCollector.(prometheus.Counter); ok {
			return existing
		}
	}
	panic("service: register " + metricTargetRolesFailed + ": " + err.Error())
}
