package handler

import (
	"database/sql"
	"net/http"
	"net/netip"
	"strings"

	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/trace"
)

// Deps 装配依赖集中注入（组件⑨）。
type Deps struct {
	TracerProvider trace.TracerProvider
	ServiceName    string
	DB             *sql.DB
	JWTSecret      string
	JWTSecretPrev  string
	Revocation     middleware.RevocationChecker
	// TrustedProxyCIDRs 只影响签章 client_ip 解析，不改变其他 REST / 限流口径。
	TrustedProxyCIDRs []netip.Prefix

	Orders      OrderPort
	Payments    PaymentPort
	Fulfillment FulfillmentPort
	Media       MediaPort
	Ops         OpsPort
}

// NewRouter 构造 Gin 引擎：HTTPMetrics → Recovery → otelgin；公开 /health /ready
// /metrics 同 8083（无独立 METRICS_PORT）；/ready 只装 health.NewMySQLChecker
// （Redis fail-open GC37、Kafka 不纳入 GC1 ①）；业务组 JWTAuthWithRevocation，
// 逐路由 RequireRole（GC54）。§9.3 恰 27 端点。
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

	h := NewHandlers(deps)
	guard := []gin.HandlerFunc{
		middleware.JWTAuthWithRevocation(deps.JWTSecret, deps.Revocation, deps.JWTSecretPrev),
	}
	allRoles := []string{jwtx.RoleCustomer, jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleSupplier, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin}

	orders := r.Group("/api/v1/orders", guard...)
	orders.POST("", middleware.RequireRole(jwtx.RoleCustomer), h.Create)
	orders.GET("", middleware.RequireRole(allRoles...), h.List)
	orders.GET("/:id", middleware.RequireRole(allRoles...), h.Get)
	orders.POST("/:id/cancel", middleware.RequireRole(jwtx.RoleCustomer, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin), h.Cancel)
	orders.GET("/:id/contract", middleware.RequireRole(jwtx.RoleCustomer), h.GetContract)
	orders.POST("/:id/contract/signatures", middleware.RequireRole(jwtx.RoleCustomer), h.SubmitSignature)
	orders.POST("/:id/payments", middleware.RequireRole(jwtx.RoleCustomer), h.ReopenPayments)
	orders.GET("/:id/payments/latest", middleware.RequireRole(allRoles...), h.LatestPayment)
	orders.POST("/:id/acceptance", middleware.RequireRole(jwtx.RoleCustomer), h.Accept)
	orders.PUT("/:id/assignment", middleware.RequireRole(jwtx.RoleAdmin, jwtx.RoleSeniorAdmin), h.Assign)
	orders.POST("/:id/production", middleware.RequireRole(jwtx.RoleInspector), h.Production)
	orders.POST("/:id/progress", middleware.RequireRole(jwtx.RoleInspector), h.Progress)
	orders.POST("/:id/qc", middleware.RequireRole(jwtx.RoleInspector), h.QC)
	orders.POST("/:id/shipment", middleware.RequireRole(jwtx.RoleSales, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin), h.Shipment)
	orders.POST("/:id/shipment/bl", middleware.RequireRole(jwtx.RoleSales, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin), h.ShipmentBL)
	orders.POST("/:id/media/presign", middleware.RequireRole(jwtx.RoleInspector, jwtx.RoleSales, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin), h.Presign)
	orders.GET("/:id/media/download", middleware.RequireRole(allRoles...), h.Download)

	payments := r.Group("/api/v1", guard...)
	payments.GET("/payments/:payment_no", middleware.RequireRole(jwtx.RoleCustomer), h.GetPayment)
	payments.POST("/cashier/:payment_no/confirm", middleware.RequireRole(jwtx.RoleCustomer), h.CashierConfirm)
	payments.POST("/cashier/:payment_no/cancel", middleware.RequireRole(jwtx.RoleCustomer), h.CashierCancel)

	ops := r.Group("/api/v1/admin/ops", guard...)
	ops.GET("/saga-compensations", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.SagaList)
	ops.POST("/saga-compensations/:id/replay", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.SagaReplay)
	ops.GET("/payment-reopen-exhausted", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.ReopenExhaustedList)
	ops.GET("/stuck-orders", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.StuckList)
	ops.POST("/stuck-orders/:id/finish", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.StuckFinish)
	ops.GET("/:service/dead-letters", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.DeadLetterList)
	ops.POST("/:service/dead-letters/:id/replay", middleware.RequireRole(jwtx.RoleSeniorAdmin), h.DeadLetterReplay)

	return r
}

// grpcDispatcher 同端口 h2c 分流（:8083 REST + gRPC）：HTTP/2 + application/grpc
// → gRPC server，其余 → Gin。
type grpcDispatcher struct {
	engine     *gin.Engine
	grpcServer http.Handler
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

// NewServer 构造混合端口 http.Handler（组件⑨以 Protocols HTTP1+h2c 承载）。
func NewServer(engine *gin.Engine, grpcServer http.Handler) http.Handler {
	return &grpcDispatcher{engine: engine, grpcServer: grpcServer}
}
