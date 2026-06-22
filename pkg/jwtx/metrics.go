package jwtx

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

var refreshTokenReuseTotal = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "refresh_token_reuse_total",
		Help: "Total number of refresh token reuse detections (possible token theft).",
	},
)

func init() {
	prometheus.MustRegister(refreshTokenReuseTotal)
}

// RefreshTokenReuseTotal returns the current value of the refresh_token_reuse_total counter.
// Intended for testing only.
func RefreshTokenReuseTotal() float64 {
	return testutil.ToFloat64(refreshTokenReuseTotal)
}
