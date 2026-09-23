package jwtx

import (
	"github.com/prometheus/client_golang/prometheus"
)

// RefreshTokenReuseTotal counts refresh token reuse detections (possible token theft).
// 指标定义留在本包（GC52 既有指标），**递增点在 user-svc U24 的复用判定处**（§3.5
// 「API 归属」）；导出供外部 _test.go 通过 testutil.ToFloat64 读取，避免 production
// 代码 import testutil。
var RefreshTokenReuseTotal = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "refresh_token_reuse_total",
		Help: "Total number of refresh token reuse detections (possible token theft).",
	},
)

// AuthRevocationCheckUnavailableTotal 统计 access token 吊销检查因 store 不可用而降级的次数
// （M4 / GC37 校验侧；指标表登记口径：> 0 持续 5min → 告警）。
var AuthRevocationCheckUnavailableTotal = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "auth_revocation_check_unavailable_total",
	Help: "Total number of access-token revocation checks skipped because the revocation store was unavailable (M4: fallback to exp-only).",
})

func init() {
	for _, c := range []prometheus.Collector{RefreshTokenReuseTotal, AuthRevocationCheckUnavailableTotal} {
		if err := prometheus.Register(c); err != nil {
			if _, ok := err.(prometheus.AlreadyRegisteredError); !ok {
				panic("jwtx: failed to register metric: " + err.Error())
			}
		}
	}
}
