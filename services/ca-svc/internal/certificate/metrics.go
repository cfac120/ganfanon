package certificate

import "github.com/prometheus/client_golang/prometheus"

var (
	// CACRLFallbackTotal 统计 Redis CRL 不可用时的降级次数。
	// ca-svc 内降级仅发生于 VerifySignature 单一场景，无需 service/method 标签。
	CACRLFallbackTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "ca_crl_fallback_total",
			Help: "Total times of CA-svc Redis CRL fallback.",
		},
	)

	// CACertificatesIssuedTotal 统计成功签发的证书数量。
	CACertificatesIssuedTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "ca_certificates_issued_total",
			Help: "Total number of certificates issued.",
		},
	)

	// CACertificatesRevokedTotal 统计成功吊销的证书数量（不含幂等重复吊销）。
	CACertificatesRevokedTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "ca_certificates_revoked_total",
			Help: "Total number of certificates revoked (excluding idempotent re-revokes).",
		},
	)

	// CASignatureVerificationsTotal 统计验签结果分布，按 result 标签区分。
	CASignatureVerificationsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "ca_signature_verifications_total",
			Help: "Total number of signature verifications, partitioned by result.",
		},
		[]string{"result"},
	)
)

func init() {
	for _, c := range []prometheus.Collector{
		CACRLFallbackTotal,
		CACertificatesIssuedTotal,
		CACertificatesRevokedTotal,
		CASignatureVerificationsTotal,
	} {
		if err := prometheus.Register(c); err != nil {
			if _, ok := err.(prometheus.AlreadyRegisteredError); !ok {
				panic("certificate: failed to register metric: " + err.Error())
			}
		}
	}
}
