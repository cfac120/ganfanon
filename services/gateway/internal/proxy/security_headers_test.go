package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testS3Origin = "https://s3.example.com"

// cspDirectives 把 CSP 头拆成 指令 → 取值列表，便于逐指令断言。
func cspDirectives(t *testing.T, header string) map[string]string {
	t.Helper()
	require.NotEmpty(t, header, "HTML 表示必须下发 CSP")
	out := make(map[string]string)
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, value, _ := strings.Cut(part, " ")
		out[name] = strings.TrimSpace(value)
	}
	return out
}

func runSecurityHeaders(t *testing.T, p *Proxy, host string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/*path", p.SecurityHeaders(), func(c *gin.Context) {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.String(http.StatusOK, "<html></html>")
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
	req.Host = host
	req.RemoteAddr = "203.0.113.9:1"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestSecurityHeaders_FullCSP(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{
		S3Origin:     testS3Origin,
		TrustedCIDRs: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
	})
	w := runSecurityHeaders(t, p, "app.example.com")
	d := cspDirectives(t, w.Header().Get("Content-Security-Policy"))

	assert.Equal(t, "'self'", d["default-src"])
	assert.Equal(t, "'self' 'unsafe-inline'", d["script-src"])
	assert.Equal(t, "'self' 'unsafe-inline'", d["style-src"])
	assert.Equal(t, "'self' "+testS3Origin+" data:", d["img-src"])
	assert.Equal(t, testS3Origin, d["media-src"])
	assert.Equal(t, "'self' wss://app.example.com "+testS3Origin, d["connect-src"])
	assert.Equal(t, "'none'", d["frame-ancestors"])
	assert.Equal(t, "'self'", d["base-uri"])

	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", w.Header().Get("Referrer-Policy"))
	assert.Empty(t, w.Header().Get("Strict-Transport-Security"), "HSTS 由 Ingress 负责")
}

func TestSecurityHeaders_LocalTopologyAddsWSException(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{S3Origin: testS3Origin})
	w := runSecurityHeaders(t, p, "localhost:8080")
	d := cspDirectives(t, w.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "'self' wss://localhost:8080 "+testS3Origin+" ws://localhost:8089", d["connect-src"],
		"空 TRUSTED_PROXY_CIDRS 的本地无 Ingress 拓扑才加 ws://localhost:8089")
}

func TestSecurityHeaders_K8sTopologyNoLocalWS(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{
		S3Origin:     testS3Origin,
		TrustedCIDRs: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
	})
	w := runSecurityHeaders(t, p, "app.example.com")
	assert.NotContains(t, w.Header().Get("Content-Security-Policy"), "ws://localhost:8089")
}

func TestSecurityHeaders_EmptyS3Origin(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{})
	w := runSecurityHeaders(t, p, "app.example.com")
	d := cspDirectives(t, w.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "'self' data:", d["img-src"])
	assert.Equal(t, "'self'", d["media-src"])
	assert.Equal(t, "'self' wss://app.example.com "+localWSException, d["connect-src"])
}

func TestSecurityHeaders_HostWithPort(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{S3Origin: "http://localhost:9000"})
	w := runSecurityHeaders(t, p, "localhost:8080")
	d := cspDirectives(t, w.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "'self' wss://localhost:8080 http://localhost:9000 "+localWSException, d["connect-src"])
	assert.Equal(t, "'self' http://localhost:9000 data:", d["img-src"])
}

func TestSecurityHeaders_IllegalHostDropsWSSTerm(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{S3Origin: testS3Origin})
	for _, host := range []string{
		"app.example.com/evil",
		"app.example.com\r\nX-Injected: 1",
		"app.example.com\x00",
		"app.example.com\n",
		"",
	} {
		w := runSecurityHeaders(t, p, host)
		csp := w.Header().Get("Content-Security-Policy")
		require.NotEmpty(t, csp)
		assert.NotContains(t, csp, "wss://", "非法 Host %q 不得拼进 CSP", host)
		assert.NotContains(t, csp, "\r")
		assert.NotContains(t, csp, "\n")
		assert.NotContains(t, csp, "\x00")
		d := cspDirectives(t, csp)
		// 本用例未配置受信网段 = 本地拓扑，故仍带 ws://localhost:8089；
		// 断言重点是非法 Host 不得产生 wss:// 项。
		assert.Equal(t, "'self' "+testS3Origin+" "+localWSException, d["connect-src"])
	}
}

func TestSecurityHeaders_NoUnsafeEvalNoCDN(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{S3Origin: testS3Origin})
	w := runSecurityHeaders(t, p, "app.example.com")
	csp := w.Header().Get("Content-Security-Policy")
	assert.NotContains(t, csp, "'unsafe-eval'")
	assert.NotContains(t, csp, "cdn.")
	assert.NotContains(t, csp, "unpkg.com")
	assert.NotContains(t, csp, "jsdelivr")
	assert.NotContains(t, csp, "googleapis.com")
}

func TestNewProxy_RejectsMalformedS3Origin(t *testing.T) {
	for _, origin := range []string{
		"https://s3.example.com/bucket",
		"https://s3.example.com/?x=1",
		"https://u:p@s3.example.com",
		"ftp://s3.example.com",
		"s3.example.com",
	} {
		_, err := NewProxy(ProxyConfig{
			Targets: restTargets("localhost:8081"), UpstreamTimeout: defaultTestTimeout,
			S3Origin: origin,
		})
		assert.Error(t, err, "非法 S3 origin %q 必须装配期拒绝", origin)
	}
}

// TestSecurityHeaders_CoversAllHTMLRepresentations 守住「实际挂载并覆盖全部 HTML 表示」：
// 完整页、partial、登录占位、403/取数错误页、合同独立原文与 /api/docs 都经同一中间件。
func TestSecurityHeaders_CoversAllHTMLRepresentations(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{S3Origin: testS3Origin})
	representations := []struct {
		name   string
		status int
		body   string
	}{
		{"完整页", http.StatusOK, "<html><body>page</body></html>"},
		{"partial", http.StatusOK, "<div>partial</div>"},
		{"登录占位", http.StatusOK, "<div>login required</div>"},
		{"403 错误页", http.StatusForbidden, "<html>403</html>"},
		{"取数错误页", http.StatusOK, "<html>upstream error</html>"},
		{"合同独立原文", http.StatusOK, "<!DOCTYPE html><html>contract</html>"},
		{"api docs", http.StatusOK, "<html>swagger</html>"},
	}
	for _, rep := range representations {
		t.Run(rep.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.GET("/*path", p.SecurityHeaders(), func(c *gin.Context) {
				c.Header("Content-Type", "text/html; charset=utf-8")
				c.String(rep.status, rep.body)
			})
			req := httptest.NewRequest(http.MethodGet, "/api/v1/orders/x/contract", nil)
			req.Host = "app.example.com"
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, rep.body, w.Body.String(), "安全头中间件不得改写 body")
			assert.NotEmpty(t, w.Header().Get("Content-Security-Policy"))
			assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
			assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
			assert.Equal(t, "strict-origin-when-cross-origin", w.Header().Get("Referrer-Policy"))
		})
	}
}
