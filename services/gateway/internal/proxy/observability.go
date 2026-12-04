package proxy

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// NewBusinessMetricsHandler 返回业务端口 :8080 的 /metrics handler（GC52）。
//
// 复用 promhttp 默认 registry：http_request_duration_seconds 来自 middleware.HTTPMetrics()、
// grpc_circuit_breaker_state / grpc_retry_attempts_total 来自 pkg/grpcx、
// auth_revocation_check_unavailable_total 来自 pkg/middleware。
// 本服务不新增登记外指标、不调 otelx.StartMetricsServer、无独立 METRICS_PORT。
//
// 由 internal/router 注册为独立的无鉴权/无限流路由；GW17 的受信代理拒绝在 NormalizeClientIP 内完成。
func NewBusinessMetricsHandler() http.Handler {
	return promhttp.Handler()
}
