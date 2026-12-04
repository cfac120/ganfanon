// Package integration 承载 gateway 的进程内端到端必测集合（plan 组件 10）。
//
// 拓扑：真实 jwtx → 真实 pkg/middleware（M3/M4/M5）→ 真实 internal/router.BuildBusinessRouter；
// 上游用 httptest.Server，gRPC 用 bufconn + 真实 grpcx 标准 server 链，
// Redis 用 miniredis，ES 用 fake HTTP handler。无 -tags=integration，随 go test ./... 执行。
package integration

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/auditlog"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/cfac120/ganfanon/services/gateway/internal/ratelimit"
	"github.com/cfac120/ganfanon/services/gateway/internal/router"
	"github.com/cfac120/ganfanon/web"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
)

const (
	jwtSecret  = "0123456789abcdef0123456789abcdef"
	jwtPrev    = "fedcba9876543210fedcba9876543210"
	cookieKey  = "0123456789abcdef0123456789abcdef"
	upstreamTO = 2 * time.Second
)

// gateway 是一次装配好的被测实例与其边界替身。
type gateway struct {
	business http.Handler
	admin    http.Handler

	miniredis interface{ Set(string, string) error }
	obs       *observer.ObservedLogs

	upstream *upstreamMux
	es       *esFake
	shutdown atomic.Bool
}

type options struct {
	ipRPS, ipBurst int
	roleRPS        map[string]int
	roleBurst      map[string]int
	trusted        []netip.Prefix
	cors           []string
	docsEnabled    bool
	openapiPath    string
	targets        map[string]string
	statsDialer    grpc.DialOption
	statsTargets   map[dashboard.StatsService]string
}

func defaultOptions() options {
	return options{
		ipRPS: 1000, ipBurst: 2000,
		roleRPS: map[string]int{
			jwtx.RoleCustomer: 1000, jwtx.RoleSupplier: 1000, jwtx.RoleSales: 1000,
			jwtx.RoleInspector: 1000, jwtx.RoleAdmin: 1000, jwtx.RoleSeniorAdmin: 1000,
		},
	}
}

// newTestGateway 直接复用生产 internal/router.BuildBusinessRouter，
// 所有中间件与路由分派均为生产实现，只有下游（REST/gRPC/Redis/ES）是替身。
func newTestGateway(t *testing.T, opt options) *gateway {
	t.Helper()
	obs := testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	revocation := auth.NewRedisRevocation(rdb)

	session, err := auth.NewSessionManager(jwtSecret, jwtPrev, revocation, base64.StdEncoding.EncodeToString([]byte(cookieKey)))
	require.NoError(t, err)

	up := newUpstreamMux(t)
	restTargets := opt.targets
	if restTargets == nil {
		restTargets = map[string]string{
			"user-svc": up.server.URL, "product-svc": up.server.URL, "order-svc": up.server.URL,
			"sourcing-svc": up.server.URL, "notify-svc": up.server.URL,
		}
	}
	rest, err := proxy.NewRESTClient(restTargets)
	require.NoError(t, err)

	// 五条长连接恒装配（grpc.NewClient 惰性建连，不调用 Stats 的用例不会发起连接）。
	targets := opt.statsTargets
	if targets == nil {
		targets = map[dashboard.StatsService]string{
			dashboard.StatsOrder: "127.0.0.1:18083", dashboard.StatsUser: "127.0.0.1:18081",
			dashboard.StatsProduct: "127.0.0.1:18082", dashboard.StatsPayment: "127.0.0.1:18085",
			dashboard.StatsSourcing: "127.0.0.1:18084",
		}
	}
	var extra []grpc.DialOption
	if opt.statsDialer != nil {
		extra = append(extra, opt.statsDialer)
	}
	stats, err := dashboard.NewStatsClients(targets, extra...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stats.Close() })
	agg, err := dashboard.NewAggregator(stats, rest)
	require.NoError(t, err)

	es := newESFake(t)
	auditSvc := auditlog.NewService(es.client(t))

	p, err := proxy.NewProxy(proxy.ProxyConfig{
		Targets:         restTargets,
		UpstreamTimeout: upstreamTO,
		TrustedCIDRs:    opt.trusted,
		CORSOrigins:     opt.cors,
		S3Origin:        "https://s3.example.com",
		Session:         session,
	})
	require.NoError(t, err)

	ipOnly, roleOnly, err := ratelimit.NewPair(t.Context(), ratelimit.Options{
		IPRPS: opt.ipRPS, IPBurst: opt.ipBurst, RoleRPS: opt.roleRPS, RoleBurst: opt.roleBurst,
	})
	require.NoError(t, err)

	var docsHandler http.Handler
	if opt.docsEnabled {
		docsHandler, err = proxy.NewDocsHandler(opt.openapiPath)
		require.NoError(t, err)
	}

	deps := auth.NewBearerDeps(jwtSecret, jwtPrev, revocation)
	g := &gateway{
		miniredis: mr, upstream: up, es: es, obs: obs,
	}
	g.business = router.BuildBusinessRouter(router.Deps{
		Proxy: p, Session: session, Bearer: deps, IPOnly: ipOnly, RoleOnly: roleOnly,
		Aggregator: agg, Audit: auditlog.NewHandler(auditSvc, upstreamTO),
		REST: rest, Templates: web.FS, Timeout: upstreamTO,
		DocsEnabled: opt.docsEnabled, DocsHandler: docsHandler,
	}, nil)
	g.admin = proxy.ReadyGate(&g.shutdown, proxy.NewAdminRouter())
	return g
}

// do 发起一次业务请求。
func (g *gateway) do(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	if req.RemoteAddr == "" {
		req.RemoteAddr = "203.0.113.9:1234"
	}
	w := httptest.NewRecorder()
	g.business.ServeHTTP(w, req)
	return w
}

func (g *gateway) doAdmin(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "10.0.0.1:1"
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	return w
}

func request(method, target string) *http.Request {
	return httptest.NewRequest(method, target, nil)
}

func withBearer(req *http.Request, token string) *http.Request {
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func token(t *testing.T, userID, role string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, 1, jwtSecret)
	require.NoError(t, err)
	return tok
}
