package handler

import (
	"database/sql"
	"net/http"
	"strings"

	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/trace"
)

// Deps 装配依赖集中注入（gin 无 DI 机制，「注入」即构造函数参数）。
type Deps struct {
	TracerProvider trace.TracerProvider
	ServiceName    string
	DB             *sql.DB

	// JWT 双密钥（J0：来自配置，禁止字面量；JWTSecretPrev 为空 = 无轮换进行中）。
	JWTSecret     string
	JWTSecretPrev string
	// Revocation access token 吊销检查来源（M4 / GC37 校验侧；nil = 仅校验 exp）。
	Revocation middleware.RevocationChecker

	SourcingSvc SourcingService
	SupplierSvc SupplierService
	OpsSvc      OpsService
}

// NewRouter 构造 Gin 引擎：中间件链 HTTP 指标（GC52）→ recovery → otelgin（入站 HTTP span）。
// 公开 /health、/ready、/metrics（同 8084，无独立 metrics 端口）；
// /ready 只装配 health.NewMySQLChecker——Redis 故障按 GC37 降级放行（fail-open）、
// Kafka 不纳入（GC1 ① Outbox 服务例外），不得"补全" Redis / Kafka checker。
// 业务组统一 JWTAuthWithRevocation（M4 自行验签），角色逐路由声明（GC54：
// admin 自动包含 senior_admin；SA-only 只传 senior_admin）。
func NewRouter(deps Deps) *gin.Engine {
	r := gin.New()
	r.Use(
		middleware.HTTPMetrics(),
		gin.Recovery(),
		otelgin.Middleware(deps.ServiceName, otelgin.WithTracerProvider(deps.TracerProvider)),
	)
	r.GET("/health", health.HealthHandler())
	r.GET("/ready", health.ReadyHandler(health.NewMySQLChecker(deps.DB)))
	r.GET("/metrics", gin.WrapH(promhttp.Handler()))

	h := NewHandlers(deps.SourcingSvc, deps.SupplierSvc, deps.OpsSvc)
	guard := []gin.HandlerFunc{
		middleware.JWTAuthWithRevocation(deps.JWTSecret, deps.Revocation, deps.JWTSecretPrev),
	}

	sourcing := r.Group("/api/v1/sourcing", guard...)
	// §9.4 恰 9 行：静态路由（/bids、/suppliers、/suppliers/stats）明确注册、不与 /:id 混用。
	sourcing.GET("", middleware.RequireRole(jwtx.RoleAdmin, jwtx.RoleSales, jwtx.RoleSupplier), h.List)
	sourcing.GET("/bids", middleware.RequireRole(jwtx.RoleSupplier), h.MyBids)
	sourcing.GET("/suppliers", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.ActiveSuppliers)
	sourcing.GET("/suppliers/stats", middleware.RequireRole(jwtx.RoleAdmin), h.SupplierStats)
	sourcing.GET("/:id", middleware.RequireRole(jwtx.RoleAdmin, jwtx.RoleSales, jwtx.RoleSupplier), h.Detail)
	sourcing.POST("/:id/bids", middleware.RequireRole(jwtx.RoleSupplier), h.SubmitBid)
	sourcing.POST("/:id/select", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.SelectSupplier)

	ops := r.Group("/api/v1/admin/ops", guard...)
	ops.GET("/:service/dead-letters", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.DeadLetterList)
	ops.POST("/:service/dead-letters/:id/replay", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.DeadLetterReplay)

	return r
}

// grpcDispatcher 同端口 h2c 分流（:8084 REST + gRPC 混合）：HTTP/2 + application/grpc →
// gRPC server，其余 → Gin 引擎。
type grpcDispatcher struct {
	engine     *gin.Engine
	grpcServer http.Handler // 装配步注入真实 grpc.Server；nil 时 gRPC 请求返 503 占位
}

func (d *grpcDispatcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.ProtoMajor == 2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
		if d.grpcServer == nil {
			http.Error(w, "grpc server not wired", http.StatusServiceUnavailable)
			return
		}
		d.grpcServer.ServeHTTP(w, r)
		return
	}
	d.engine.ServeHTTP(w, r)
}

// NewServer 返回同端口分流 handler（h2c 由装配步 http.Server 开启：
// Protocols.UnencryptedHTTP2 = true，组件⑨）。
func NewServer(engine *gin.Engine, grpcServer http.Handler) http.Handler {
	return &grpcDispatcher{engine: engine, grpcServer: grpcServer}
}
