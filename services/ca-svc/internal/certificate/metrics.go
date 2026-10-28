package certificate

import "github.com/prometheus/client_golang/prometheus"

var (
	// caCRLFallbackTotal 统计 Redis CRL 不可用时的降级次数。
	// ca-svc 内降级仅发生于 VerifySignature 单一场景，无需 service/method 标签。
	caCRLFallbackTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "ca_crl_fallback_total",
			Help: "Total times of CA-svc Redis CRL fallback.",
		},
	)

	// caCertificatesIssuedTotal 统计成功签发的证书数量（CA2：仅行落库成功后递增）。
	caCertificatesIssuedTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "ca_certificates_issued_total",
			Help: "Total number of certificates issued.",
		},
	)

	// caCertificatesRevokedTotal 统计成功吊销的证书数量（不含幂等重复吊销，CA4）。
	caCertificatesRevokedTotal = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "ca_certificates_revoked_total",
			Help: "Total number of certificates revoked (excluding idempotent re-revokes).",
		},
	)

	// caSignatureVerificationsTotal 统计验签结果分布，按 result 标签区分（CA3）。
	caSignatureVerificationsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "ca_signature_verifications_total",
			Help: "Total number of signature verifications, partitioned by result.",
		},
		[]string{"result"},
	)
)

func init() {
	for _, c := range []prometheus.Collector{
		caCRLFallbackTotal,
		caCertificatesIssuedTotal,
		caCertificatesRevokedTotal,
		caSignatureVerificationsTotal,
	} {
		if err := prometheus.Register(c); err != nil {
			if _, ok := err.(prometheus.AlreadyRegisteredError); !ok {
				panic("certificate: failed to register metric: " + err.Error())
			}
		}
	}
}
