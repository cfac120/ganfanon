package integration

import (
	"net/http"
	"net/netip"
	"testing"

	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMetrics_TrustedProxyRejectedOnBusinessPort 受信代理（Ingress）转入的 /metrics 在业务端口
// 一律 404（GW17）；Prometheus / kubelet 直连仍可达。
func TestMetrics_TrustedProxyRejectedOnBusinessPort(t *testing.T) {
	opt := defaultOptions()
	opt.trusted = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	g := newTestGateway(t, opt)

	req := request(http.MethodGet, "/metrics")
	req.RemoteAddr = "10.0.0.1:5555" // 受信 Ingress 转入
	w := g.do(t, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	assert.JSONEq(t, `{"code":40400,"message":"not found","trace_id":""}`, w.Body.String())

	req = request(http.MethodGet, "/metrics")
	req.RemoteAddr = "203.0.113.9:5555" // 直连
	require.Equal(t, http.StatusOK, g.do(t, req).Code)
}

// TestMetrics_PathLabelBounded 未命中路由带不同真实 ID / 付款单号时，path 标签恒为 "-"，
// 不形成无界序列（GC52）。
func TestMetrics_PathLabelBounded(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	middleware.HTTPRequestDurationSeconds.Reset()
	for _, id := range []string{"o1", "o2", "PAY-9", "PAY-10"} {
		require.Equal(t, http.StatusNotFound, g.do(t, request(http.MethodGet, "/api/v1/unknown/"+id)).Code)
	}
	assert.Equal(t, 1, promtest.CollectAndCount(middleware.HTTPRequestDurationSeconds),
		"四个不同 ID 只形成一个时间序列，标签基数有界")

	paths := map[string]bool{}
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, mf := range families {
		if mf.GetName() != "http_request_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "path" {
					paths[lp.GetValue()] = true
				}
			}
		}
	}
	assert.Equal(t, map[string]bool{"-": true}, paths, "未命中路由的 path 标签必须是 -")
}
