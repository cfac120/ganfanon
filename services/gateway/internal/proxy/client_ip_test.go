package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
)

func trustedCIDRs(t *testing.T) []netip.Prefix {
	t.Helper()
	return []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}
}

// runNormalize 构造一条只含 NormalizeClientIP 的链，返回归一后的 XFF 与响应。
func runNormalize(t *testing.T, cidrs []netip.Prefix, remoteAddr, xff, path string, extra func(*http.Request)) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	p, err := NewProxy(ProxyConfig{
		Targets:         restTargets("localhost:8081"),
		UpstreamTimeout: defaultTestTimeout,
		TrustedCIDRs:    cidrs,
	})
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	var got *gin.Context
	r.GET(path, p.NormalizeClientIP(), func(c *gin.Context) {
		got = c
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	if extra != nil {
		extra(req)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return got, w
}

func TestNormalizeClientIP(t *testing.T) {
	tests := []struct {
		name       string
		cidrs      bool
		remoteAddr string
		xff        string
		wantXFF    string
		wantWarn   bool
	}{
		{name: "非受信对端忽略伪造 XFF", cidrs: true, remoteAddr: "203.0.113.9:4444", xff: "1.2.3.4", wantXFF: "203.0.113.9"},
		{name: "空 CIDR 列表不信任任何代理", cidrs: false, remoteAddr: "10.0.0.1:4444", xff: "1.2.3.4", wantXFF: "10.0.0.1"},
		{name: "受信对端单段合法 XFF 采信", cidrs: true, remoteAddr: "10.0.0.1:4444", xff: "198.51.100.7", wantXFF: "198.51.100.7"},
		{name: "受信对端多段 XFF 丢弃并 WARN", cidrs: true, remoteAddr: "10.0.0.1:4444", xff: "198.51.100.7, 10.0.0.2", wantXFF: "10.0.0.1", wantWarn: true},
		{name: "受信对端缺 XFF 回退并 WARN", cidrs: true, remoteAddr: "10.0.0.1:4444", xff: "", wantXFF: "10.0.0.1", wantWarn: true},
		{name: "受信对端非法 XFF 回退并 WARN", cidrs: true, remoteAddr: "10.0.0.1:4444", xff: "not-an-ip", wantXFF: "10.0.0.1", wantWarn: true},
		{name: "受信对端空白 XFF 回退并 WARN", cidrs: true, remoteAddr: "10.0.0.1:4444", xff: "   ", wantXFF: "10.0.0.1", wantWarn: true},
		{name: "受信对端单段带空白可采信", cidrs: true, remoteAddr: "10.0.0.1:4444", xff: "  198.51.100.7  ", wantXFF: "198.51.100.7"},
		{name: "IPv6 受信对端采信 IPv6 XFF", cidrs: true, remoteAddr: "[fd00::1]:4444", xff: "2001:db8::1", wantXFF: "2001:db8::1"},
		{name: "IPv6 非受信对端忽略 XFF", cidrs: true, remoteAddr: "[2001:db8::9]:4444", xff: "1.2.3.4", wantXFF: "2001:db8::9"},
		{name: "IPv4-mapped 归一为 IPv4", cidrs: true, remoteAddr: "10.0.0.1:4444", xff: "::ffff:198.51.100.7", wantXFF: "198.51.100.7"},
		{name: "裸 IPv6 RemoteAddr", cidrs: true, remoteAddr: "fd00::1", xff: "198.51.100.7", wantXFF: "198.51.100.7"},
		{name: "带 zone 的链路本地地址去 zone", cidrs: true, remoteAddr: "10.0.0.1:4444", xff: "fe80::1%eth0", wantXFF: "fe80::1"},
		{name: "RemoteAddr 缺失时不 panic", cidrs: true, remoteAddr: "", xff: "", wantXFF: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			var cidrs []netip.Prefix
			if tt.cidrs {
				cidrs = trustedCIDRs(t)
			}
			c, w := runNormalize(t, cidrs, tt.remoteAddr, tt.xff, "/api/v1/products", nil)
			require.Equal(t, http.StatusOK, w.Code)
			require.NotNil(t, c)
			if tt.wantXFF == "" {
				assert.Empty(t, c.Request.Header.Values("X-Forwarded-For"), "无法确定客户端 IP 时不得转发任何 XFF")
			} else {
				assert.Equal(t, []string{tt.wantXFF}, c.Request.Header.Values("X-Forwarded-For"), "必须覆盖为单值，不得追加")
			}
			warns := obs.FilterLevelExact(zapcore.WarnLevel).All()
			if tt.wantWarn {
				assert.NotEmpty(t, warns, "受信对端的 XFF 缺失/多段/非法必须 WARN")
			} else {
				assert.Empty(t, warns)
			}
		})
	}
}

func TestNormalizeClientIP_ForgedXRealIPDoesNotChangeBucketKey(t *testing.T) {
	testutil.ObserverLogger(t)
	c, w := runNormalize(t, trustedCIDRs(t), "10.0.0.1:4444", "198.51.100.7", "/api/v1/products", func(req *http.Request) {
		req.Header.Set("X-Real-IP", "203.0.113.66")
	})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "198.51.100.7", c.Request.Header.Get("X-Forwarded-For"))
	assert.NotEqual(t, "203.0.113.66", c.Request.Header.Get("X-Forwarded-For"))
}

func TestNormalizeClientIP_TrustedProxyMultiHeaderRejected(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	c, w := runNormalize(t, trustedCIDRs(t), "10.0.0.1:4444", "", "/api/v1/products", func(req *http.Request) {
		req.Header["X-Forwarded-For"] = []string{"198.51.100.7", "10.0.0.2"}
	})
	require.Equal(t, http.StatusOK, w.Code)
	require.NotNil(t, c)
	assert.Equal(t, []string{"10.0.0.1"}, c.Request.Header.Values("X-Forwarded-For"), "受信对端多行 XFF 等价多段，必须丢弃并回退 RemoteAddr")
	assert.NotEmpty(t, obs.FilterLevelExact(zapcore.WarnLevel).All())
}

func TestNormalizeClientIP_OverwritesMultiValueHeader(t *testing.T) {
	testutil.ObserverLogger(t)
	p, err := NewProxy(ProxyConfig{Targets: restTargets("localhost:8081"), UpstreamTimeout: defaultTestTimeout})
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	var got *gin.Context
	r.GET("/x", p.NormalizeClientIP(), func(c *gin.Context) { got = c; c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.RemoteAddr = "203.0.113.9:1"
	req.Header["X-Forwarded-For"] = []string{"1.1.1.1", "2.2.2.2"}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, []string{"203.0.113.9"}, got.Request.Header.Values("X-Forwarded-For"))
}

func TestNormalizeClientIP_MetricsRejectedFromTrustedProxy(t *testing.T) {
	testutil.ObserverLogger(t)
	c, w := runNormalize(t, trustedCIDRs(t), "10.0.0.1:4444", "198.51.100.7", "/metrics", nil)
	assert.Nil(t, c, "受信代理转入 /metrics 必须在归一阶段直接 404，不进 handler")
	require.Equal(t, http.StatusNotFound, w.Code)
	assert.JSONEq(t, `{"code":40400,"message":"not found","trace_id":""}`, w.Body.String())
}

func TestNormalizeClientIP_MetricsAllowedWhenNoTrustedCIDRs(t *testing.T) {
	testutil.ObserverLogger(t)
	c, w := runNormalize(t, nil, "10.0.0.1:4444", "", "/metrics", nil)
	require.Equal(t, http.StatusOK, w.Code, "空 CIDR 的本地拓扑不做拒绝")
	require.NotNil(t, c)
	assert.Equal(t, "10.0.0.1", c.Request.Header.Get("X-Forwarded-For"))
}

func TestNormalizeClientIP_MetricsAllowedFromUntrustedPeer(t *testing.T) {
	testutil.ObserverLogger(t)
	c, w := runNormalize(t, trustedCIDRs(t), "203.0.113.9:4444", "1.2.3.4", "/metrics", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.NotNil(t, c)
	assert.Equal(t, "203.0.113.9", c.Request.Header.Get("X-Forwarded-For"))
}
