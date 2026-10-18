package jwtx

import (
	"github.com/prometheus/client_golang/prometheus"
)

// RefreshTokenReuseTotal counts refresh token reuse detections (possible token theft).
// 指标定义留在本包，**递增点在 user-svc 的 refresh token 复用判定处**；导出供外部
// _test.go 通过 testutil.ToFloat64 读取，避免 production 代码 import testutil。
var RefreshTokenReuseTotal = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "refresh_token_reuse_total",
		Help: "Total number of refresh token reuse detections (possible token theft).",
	},
)

func init() {
	if err := prometheus.Register(RefreshTokenReuseTotal); err != nil {
		are, ok := err.(prometheus.AlreadyRegisteredError)
		if !ok {
			panic("jwtx: failed to register metric: " + err.Error())
		}
		// 必须回填为已注册的那个实例：否则包变量仍指向从未注册的 collector，
		// user-svc 的 Inc() 全部打进无人暴露的计数器 → /metrics 上永远看不到该指标，
		// 凭据泄露告警静默失效（且测试与生产读同源，回归也发现不了）。
		c, ok := are.ExistingCollector.(prometheus.Counter)
		if !ok {
			panic("jwtx: registered collector for refresh_token_reuse_total is not a Counter")
		}
		RefreshTokenReuseTotal = c
	}
}
