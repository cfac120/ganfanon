package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const originA = "https://app.example.com"

// corsChain 按 GW15 / GW3 ⑤ 的顺序挂载：CORSHeaders 在 IP 限流外层，
// CORS 预检在 IP 限流之后、鉴权之前。
func corsChain(p *Proxy, ipLimit, roleLimit gin.HandlerFunc, auth gin.HandlerFunc, terminal gin.HandlerFunc) []gin.HandlerFunc {
	chain := []gin.HandlerFunc{p.CORSHeaders(), p.SecurityHeaders()}
	if ipLimit != nil {
		chain = append(chain, ipLimit)
	}
	chain = append(chain, p.CORS())
	// GW3 ⑤：鉴权在角色限流之前，否则角色维度读不到身份而静默跳过。
	if auth != nil {
		chain = append(chain, auth)
	}
	if roleLimit != nil {
		chain = append(chain, roleLimit)
	}
	return append(chain, terminal)
}

func runCORS(t *testing.T, p *Proxy, req *http.Request, chain ...gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Any("/*path", chain...)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func apiRequest(method, path, origin string) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "203.0.113.9:1"
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	return req
}

func okTerminal(c *gin.Context) { c.Status(http.StatusOK) }

func TestCORS_EmptyConfigSendsNothing(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{})
	w := runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/products", originA), corsChain(p, nil, nil, nil, okTerminal)...)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
}

func TestCORS_ExplicitOrigin(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{CORSOrigins: []string{originA, "https://other.example.com"}})

	t.Run("命中回写且不下发凭据头", func(t *testing.T) {
		w := runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/products", originA), corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Equal(t, originA, w.Header().Get("Access-Control-Allow-Origin"))
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"), "GW15 不启用凭据模式")
		assert.Contains(t, w.Header().Get("Vary"), "Origin")
	})
	t.Run("未命中不下发", func(t *testing.T) {
		w := runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/products", "https://evil.example.com"), corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
	})
	t.Run("无 Origin 头不下发", func(t *testing.T) {
		w := runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/products", ""), corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	})
}

func TestCORS_WildcardNoCredentials(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{CORSOrigins: []string{"*"}})
	w := runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/products", originA), corsChain(p, nil, nil, nil, okTerminal)...)
	assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"), "* 不得开凭据")
}

func TestNewProxy_RejectsMalformedCORSOrigins(t *testing.T) {
	for _, origin := range []string{
		"https://app.example.com/path",
		"https://app.example.com/?q=1",
		"https://u:p@app.example.com",
		"ftp://app.example.com",
		"app.example.com",
		"",
	} {
		_, err := NewProxy(ProxyConfig{
			Targets: restTargets("localhost:8081"), UpstreamTimeout: defaultTestTimeout,
			CORSOrigins: []string{origin},
		})
		assert.Error(t, err, "非法 origin %q 必须装配期拒绝", origin)
	}
}

func TestCORS_HTMLRepresentationGetsNoCORS(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{CORSOrigins: []string{"*"}})

	t.Run("页面表完整导航", func(t *testing.T) {
		req := apiRequest(http.MethodGet, "/api/v1/products", originA)
		req.Header.Set("Accept", "text/html")
		w := runCORS(t, p, req, corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	})
	t.Run("页面表 HTMX", func(t *testing.T) {
		req := apiRequest(http.MethodGet, "/api/v1/products", originA)
		req.Header.Set("HX-Request", "true")
		w := runCORS(t, p, req, corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	})
	t.Run("非 GET 即便 Accept HTML 仍下发", func(t *testing.T) {
		req := apiRequest(http.MethodPost, "/api/v1/orders", originA)
		req.Header.Set("Accept", "text/html")
		req.Header.Set("HX-Request", "true")
		w := runCORS(t, p, req, corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	})
	t.Run("非页面表 GET 仍下发", func(t *testing.T) {
		req := apiRequest(http.MethodGet, "/api/v1/categories", originA)
		req.Header.Set("Accept", "text/html")
		w := runCORS(t, p, req, corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	})
	t.Run("自有外壳页不下发", func(t *testing.T) {
		req := apiRequest(http.MethodGet, "/login", originA)
		w := runCORS(t, p, req, corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	})
}

func TestCORS_PreflightTerminatedLocally(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{CORSOrigins: []string{originA}})
	var authCalled bool
	auth := func(c *gin.Context) { authCalled = true; c.Next() }
	req := apiRequest(http.MethodOptions, "/api/v1/orders", originA)
	req.Header.Set("Access-Control-Request-Method", http.MethodPost)
	req.Header.Set("Access-Control-Request-Headers", "Authorization, Content-Type, Idempotency-Key, HX-Request")

	w := runCORS(t, p, req, corsChain(p, nil, nil, auth, okTerminal)...)
	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, w.Body.String(), "预检必须 204 空体")
	assert.False(t, authCalled, "预检在鉴权之前本地终结")
	assert.Equal(t, originA, w.Header().Get("Access-Control-Allow-Origin"))
	methods := w.Header().Get("Access-Control-Allow-Methods")
	for _, m := range []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"} {
		assert.Contains(t, methods, m)
	}
	headers := w.Header().Get("Access-Control-Allow-Headers")
	for _, h := range []string{"Authorization", "Content-Type", "Idempotency-Key", "HX-Request", "HX-Target"} {
		assert.Contains(t, headers, h)
	}
}

func TestCORS_PreflightWithoutOriginNotTerminated(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{CORSOrigins: []string{originA}})
	req := apiRequest(http.MethodOptions, "/api/v1/orders", "")
	w := runCORS(t, p, req, corsChain(p, nil, nil, nil, okTerminal)...)
	assert.NotEqual(t, http.StatusNoContent, w.Code, "无 Origin 的 OPTIONS 不是预检，不得本地终结")
}

func TestCORS_RateLimit429CarriesCORS(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{CORSOrigins: []string{originA}})

	t.Run("IP 限流 429 由外层 CORSHeaders 写入", func(t *testing.T) {
		ip, err := middleware.RateLimitMiddleware(context.Background(), middleware.WithIPLimit(1, 2))
		require.NoError(t, err)
		chain := corsChain(p, ip, nil, nil, okTerminal)
		var last *httptest.ResponseRecorder
		for range 4 {
			last = runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/products", originA), chain...)
		}
		require.Equal(t, http.StatusTooManyRequests, last.Code)
		assert.Equal(t, originA, last.Header().Get("Access-Control-Allow-Origin"))
		assert.Equal(t, "1", last.Header().Get("Retry-After"))
	})

	t.Run("角色限流 429 同样带 CORS", func(t *testing.T) {
		role, err := middleware.RateLimitMiddleware(context.Background(),
			middleware.WithIPLimit(0, 0), middleware.WithRoleLimit(jwtx.RoleCustomer, 1, 2))
		require.NoError(t, err)
		inject := func(c *gin.Context) {
			c.Set(middleware.CtxKeyUserID, "user-cors")
			c.Set(middleware.CtxKeyRole, jwtx.RoleCustomer)
			c.Next()
		}
		chain := corsChain(p, nil, role, inject, okTerminal)
		var last *httptest.ResponseRecorder
		for range 4 {
			last = runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/products", originA), chain...)
		}
		require.Equal(t, http.StatusTooManyRequests, last.Code)
		assert.Equal(t, originA, last.Header().Get("Access-Control-Allow-Origin"))
	})
}

func TestCORS_ErrorResponsesCarryCORS(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{
		CORSOrigins:     []string{originA},
		Targets:         restTargets("http://" + closedLocalAddr(t)),
		UpstreamTimeout: defaultTestTimeout,
	})
	w := runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/orders", originA), corsChain(p, nil, nil, nil, p.Handler())...)
	require.Equal(t, http.StatusBadGateway, w.Code)
	assert.Equal(t, originA, w.Header().Get("Access-Control-Allow-Origin"))

	w = runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/unknown", originA), corsChain(p, nil, nil, nil, p.Handler())...)
	require.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, originA, w.Header().Get("Access-Control-Allow-Origin"))
}

func TestCORS_OriginMatchIsExact(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{CORSOrigins: []string{originA}})
	for _, origin := range []string{
		originA + "/",
		originA + ".evil.com",
		"http://app.example.com",
		originA + ":8443",
		"null",
	} {
		w := runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/products", origin), corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"), "origin %q 不得命中", origin)
	}
}

func TestCORS_OnlyAPIV1Paths(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{CORSOrigins: []string{"*"}})
	for _, path := range []string{"/", "/login", "/supplier", "/api/docs", "/static/vendor/htmx.min.js", "/metrics"} {
		w := runCORS(t, p, apiRequest(http.MethodGet, path, originA), corsChain(p, nil, nil, nil, okTerminal)...)
		assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"), "%s 不属 /api/v1/**", path)
	}
	w := runCORS(t, p, apiRequest(http.MethodGet, "/api/v1/products", originA), corsChain(p, nil, nil, nil, okTerminal)...)
	assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"), "/api/v1/** 非 HTML 必须下发 CORS")
}
