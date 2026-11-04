package handler

import (
	"database/sql"
	"net/http"
	"strings"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/trace"
)

// Deps 装配依赖集中注入（照 user-svc handler.Deps 模式）。
type Deps struct {
	TracerProvider trace.TracerProvider
	ServiceName    string
	DB             *sql.DB
	RDB            *redis.Client

	JWTSecret     string
	JWTSecretPrev string
	Revocation    middleware.RevocationChecker

	ProductSvc ProductService
	CouponSvc  CouponService
}

// NewRouter 装配 REST 路由（链：HTTPMetrics → Recovery → otelgin，照 user-svc）。
func NewRouter(deps Deps) *gin.Engine {
	r := gin.New()
	r.Use(middleware.HTTPMetrics(), gin.Recovery())
	if deps.TracerProvider != nil {
		r.Use(otelgin.Middleware(deps.ServiceName, otelgin.WithTracerProvider(deps.TracerProvider)))
	}

	r.GET("/health", health.HealthHandler())
	if deps.DB != nil {
		r.GET("/ready", health.ReadyHandler(health.NewMySQLChecker(deps.DB))) // §3.4 H 表：仅 MySQL
	}
	r.GET("/metrics", gin.WrapH(promhttp.Handler()))

	optAuth := middleware.OptionalJWTAuth(deps.JWTSecret, deps.Revocation, deps.JWTSecretPrev)
	auth := middleware.JWTAuthWithRevocation(deps.JWTSecret, deps.Revocation, deps.JWTSecretPrev)

	registerPublicRoutes(r, deps, optAuth)
	registerAuthRoutes(r, deps, auth)
	return r
}

// registerPublicRoutes 公开端点（§9.2 前 4 行）。
func registerPublicRoutes(r *gin.Engine, deps Deps, optAuth gin.HandlerFunc) {
	api := r.Group("/api/v1")
	api.GET("/products", optAuth, func(c *gin.Context) { listProducts(c, deps.ProductSvc) })
	api.GET("/products/:id", optAuth, func(c *gin.Context) { getProductDetail(c, deps.ProductSvc) })
	api.GET("/categories", optAuth, func(c *gin.Context) { listCategories(c, deps.ProductSvc) })
	api.GET("/promotions", func(c *gin.Context) { listPromotions(c, deps.ProductSvc) }) // 纯公开，不挂 M7
}

// registerAuthRoutes 登录组与管理 / 销售组（JWTAuthWithRevocation，GC37）。
func registerAuthRoutes(r *gin.Engine, deps Deps, auth gin.HandlerFunc) {
	api := r.Group("/api/v1", auth)
	api.GET("/coupons/available", middleware.RequireRole("customer"), func(c *gin.Context) { listAvailable(c, deps.CouponSvc) })

	admin := api.Group("/admin")
	admin.GET("/products", middleware.RequireRole("admin"), func(c *gin.Context) { listAdminProducts(c, deps.ProductSvc) })
	admin.GET("/products/:id", middleware.RequireRole("admin"), func(c *gin.Context) { getAdminProduct(c, deps.ProductSvc) })
	admin.POST("/products", middleware.RequireRole("admin"), func(c *gin.Context) { createProduct(c, deps.ProductSvc) })
	admin.PUT("/products/:id", middleware.RequireRole("admin"), func(c *gin.Context) { updateProduct(c, deps.ProductSvc) })
	admin.DELETE("/products/:id", middleware.RequireRole("admin"), func(c *gin.Context) { deleteProduct(c, deps.ProductSvc) })
	admin.POST("/products/:id/status", middleware.RequireRole("admin"), func(c *gin.Context) { setProductStatus(c, deps.ProductSvc) })
	admin.POST("/media/presign", middleware.RequireRole("admin"), func(c *gin.Context) { presignMedia(c, deps.ProductSvc) })
	admin.POST("/media", middleware.RequireRole("admin"), func(c *gin.Context) { submitMedia(c, deps.ProductSvc) })

	admin.GET("/coupon-templates", middleware.RequireRole("admin"), func(c *gin.Context) { listTemplates(c, deps.CouponSvc, false) })
	admin.POST("/coupon-templates", middleware.RequireRole("admin"), func(c *gin.Context) { createTemplate(c, deps.CouponSvc) })
	admin.PUT("/coupon-templates/:id", middleware.RequireRole("admin"), func(c *gin.Context) { updateTemplate(c, deps.CouponSvc) })
	admin.DELETE("/coupon-templates/:id", middleware.RequireRole("admin"), func(c *gin.Context) { deleteTemplate(c, deps.CouponSvc) })
	admin.POST("/coupons/issue", middleware.RequireRole("admin"), func(c *gin.Context) { issueCoupons(c, deps.CouponSvc) })
	admin.GET("/coupons/stats", middleware.RequireRole("admin"), func(c *gin.Context) { couponStats(c, deps.CouponSvc) })
	admin.GET("/coupons/usages", middleware.RequireRole("admin"), func(c *gin.Context) { listUsages(c, deps.CouponSvc) })

	// ops 死信（SA 独占；§九 ⑥ {service} 白名单仅 product-svc，非法 400）。
	admin.GET("/ops/:service/dead-letters", middleware.RequireRole("senior_admin"), func(c *gin.Context) {
		if !validOpsService(c) {
			return
		}
		listDeadLetters(c, deps.CouponSvc)
	})
	admin.POST("/ops/:service/dead-letters/:id/replay", middleware.RequireRole("senior_admin"), func(c *gin.Context) {
		if !validOpsService(c) {
			return
		}
		replayDeadLetter(c, deps.CouponSvc)
	})

	sales := api.Group("/sales")
	sales.GET("/coupon-templates", middleware.RequireRole("sales"), func(c *gin.Context) { listTemplates(c, deps.CouponSvc, true) })
	sales.POST("/coupons/issue", middleware.RequireRole("sales"), func(c *gin.Context) { issueCouponForSales(c, deps.CouponSvc) })
}

// validOpsService §九 ⑥ 消歧：{service} 白名单仅 product-svc，非法 400。
func validOpsService(c *gin.Context) bool {
	if c.Param("service") == "product-svc" {
		return true
	}
	// E12：错误响应一律经 apperr.NewErrorResponse 构造，禁 map / gin.H 字面量手拼
	// code / message / trace_id（本端点不走 respondError，故在此显式调同一出口）。
	c.JSON(http.StatusBadRequest,
		apperr.NewErrorResponse(errInvalidOpsService, apperr.TraceIDFromCtx(c.Request.Context())))
	return false
}

var errInvalidOpsService = apperr.ErrInvalidParam.WithMessage("invalid service in path")

// grpcDispatcher 同端口 h2c 分流（照 user-svc router.go 逐字模式）。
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

// NewServer 返回同端口分流 handler（h2c 由组件⑨ 装配步开启 UnencryptedHTTP2）。
func NewServer(engine *gin.Engine, grpcServer http.Handler) http.Handler {
	return &grpcDispatcher{engine: engine, grpcServer: grpcServer}
}
