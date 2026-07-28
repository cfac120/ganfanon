package jwtx

import (
	"github.com/prometheus/client_golang/prometheus"
)

// RefreshTokenReuseTotal counts refresh token reuse detections (possible token theft).
// 导出供外部 _test.go 通过 testutil.ToFloat64 读取，避免 production 代码 import testutil。
var RefreshTokenReuseTotal = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "refresh_token_reuse_total",
		Help: "Total number of refresh token reuse detections (possible token theft).",
	},
)

func init() {
	if err := prometheus.Register(RefreshTokenReuseTotal); err != nil {
		if _, ok := err.(prometheus.AlreadyRegisteredError); !ok {
			panic("jwtx: failed to register metric: " + err.Error())
		}
	}
}
