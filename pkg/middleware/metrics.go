package middleware

import (
	"errors"

	"github.com/prometheus/client_golang/prometheus"
)

// AuthRevocationCheckUnavailableTotal 统计 access token 吊销检查因 store 不可用而降级的次数
// （> 0 持续 5min → 告警）。唯一递增点即 [verifyAccessToken]（`JWTAuthWithRevocation` /
// `OptionalJWTAuth` 中间件与 token 级入口 [TokenAuthenticator] 共用）。
var (
	AuthRevocationCheckUnavailableTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "auth_revocation_check_unavailable_total",
		Help: "Total number of access-token revocation checks skipped because the revocation store was unavailable (M4: fallback to exp-only).",
	})
)

func init() {
	// 直接注册（勿套「切片 + 循环」）：AlreadyRegisteredError 分支里必须能把
	// 「已注册的那个实例」写回包变量——否则包变量仍指向自己那个从未被注册的
	// collector，Inc() 全部打进无人暴露的计数器，/metrics 上永远看不到该指标，
	// 「Redis 不可用降级」告警静默失效（fail-silent）。且测试与生产读同一个
	// 包变量，回归网也发现不了这个分叉。
	if err := prometheus.Register(AuthRevocationCheckUnavailableTotal); err != nil {
		are, ok := errors.AsType[prometheus.AlreadyRegisteredError](err)
		if !ok {
			panic("middleware: failed to register metric: " + err.Error())
		}
		existing, ok := are.ExistingCollector.(prometheus.Counter)
		if !ok {
			panic("middleware: registered collector is not a prometheus.Counter")
		}
		AuthRevocationCheckUnavailableTotal = existing
	}
}
