package handler

import (
	"database/sql"
	"net/http"
	"strings"

	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/trace"
)

// Deps 装配依赖集中注入：infra 三件 + 各 service（service 字段随 handler 步逐次添加）。
// service 字段为消费方窄接口类型——装配层传具体 service 结构体，测试可注入 mock。
// gin.Engine 无 DI 机制，"注入"即构造函数参数。
type Deps struct {
	// TracerProvider 为 otelx.InitTracer 产出的 provider（API 接口；otelx 降级时为
	// noop provider，otelgin 注入仍可用）。
	TracerProvider trace.TracerProvider
	// ServiceName 为追踪 / 指标的服务名标签（GC43-A SERVICE_NAME 注入值，与
	// otelx.InitTracer 同源；otelgin 的 span service.name 取此值）。
	ServiceName string
	DB          *sql.DB
	RDB         *redis.Client

	// JWTSecret 为 M4 身份中间件的验签密钥（J0：来自配置，禁止字面量）。
	JWTSecret string
	// JWTSecretPrev 为 J12 双密钥轮换的前驱密钥（JWT_SECRET_PREV）：签发只用当前、
	// 验签先当前后 prev；空 = 无轮换进行中。
	JWTSecretPrev string
	// Revocation 为 access token 吊销检查的可选来源（M4 / GC37 校验侧）；nil = 仅校验 exp。
	Revocation middleware.RevocationChecker

	AuthSvc      authSvc
	RegisterSvc  registerSvc
	OTPSvc       otpSvc
	CertAdminSvc certAdminSvc
	// CertReissueSvc 与 CertAdminSvc 为同一 *service.CertAdminService 实例，
	// 分两个窄接口字段承载（接口在使用处定义，装配层重复传入）。
	CertReissueSvc certReissueSvc
	CustomerSvc    customerSvc
	StaffSvc       staffSvc
	SupplierSvc    supplierSvc
}

// NewRouter 构造 Gin 引擎：中间件链 recovery → otelgin（入站 HTTP span）。
// M4 身份中间件不挂全局——/health /ready 探针无 token，随 self/admin 组创建时挂组级；
// 身份一律来自 JWT 自行验签（GW1：gateway 注入头不参与鉴权）。
// public/self/admin 组随各 handler 步创建并追加路由注册。
func NewRouter(deps Deps) *gin.Engine {
	r := gin.New()
	r.Use(
		gin.Recovery(),
		otelgin.Middleware(deps.ServiceName, otelgin.WithTracerProvider(deps.TracerProvider)),
	)
	r.GET("/health", health.HealthHandler())
	// checker 必须实例化传入（ReadyHandler 签名为 ...NamedChecker，传构造函数无法编译）。
	// **仅含 MySQL（GC1 ①）**，两条排除各自有据：
	//   - Kafka 不纳入：outbox 先落 MySQL，事件由后台 worker 补投，Kafka 短时故障不应摘除 Pod；
	//   - Redis 不纳入：Redis 故障按 GC37 降级放行（fail-open），不得因 Redis 抖动摘掉全部 Pod。
	// 不要"补全" Redis / Kafka checker——那会让任一依赖抖动直接摘流量，与上述容错模型相悖。
	r.GET("/ready", health.ReadyHandler(health.NewMySQLChecker(deps.DB)))

	authH := NewAuthHandler(deps.AuthSvc, deps.RegisterSvc, deps.OTPSvc)
	public := r.Group("/api/v1/auth") // 公开路由，无门禁（U2/U4/U5/U6）
	public.POST("/otp/send", authH.OTPSend)
	public.POST("/register", authH.Register)
	public.POST("/login", authH.Login)
	public.POST("/refresh", authH.Refresh)
	self := r.Group("/api/v1", middleware.JWTAuthWithRevocation(deps.JWTSecret, deps.Revocation, deps.JWTSecretPrev)) // 登录态（全角色），无角色门禁
	self.POST("/auth/change-password", authH.ChangePassword)
	self.POST("/auth/logout", authH.Logout)

	userH := NewUserHandler(deps.CustomerSvc, deps.CertReissueSvc)
	self.PUT("/users/me/name", userH.UpdateMyName) // 仅本人：路径无 id，user_id 取自认证上下文
	self.POST("/users/me/certificate/reissue", userH.CertReissue)

	certH := NewCertHandler(deps.CertAdminSvc)
	admin := r.Group("/api/v1/admin", middleware.JWTAuthWithRevocation(deps.JWTSecret, deps.Revocation, deps.JWTSecretPrev)) // 管理端点：登录态 + 逐端点角色门禁
	admin.GET("/certificates", middleware.RequireRole(model.RoleAdmin), certH.List)
	admin.POST("/certificates/:certID/revoke", middleware.RequireRole(model.RoleAdmin), certH.Revoke)
	admin.POST("/certificates/verify", middleware.RequireRole(model.RoleAdmin), certH.Verify)

	customerH := NewCustomerHandler(deps.CustomerSvc)
	admin.GET("/customers", middleware.RequireRole(model.RoleSales, model.RoleAdmin), customerH.List)
	admin.GET("/customers/:id", middleware.RequireRole(model.RoleSales, model.RoleAdmin), customerH.Detail)
	admin.PUT("/customers/:id/sales", middleware.RequireRole(model.RoleAdmin), customerH.BindSales)

	staffH := NewStaffHandler(deps.StaffSvc)
	admin.GET("/staff", middleware.RequireRole(model.RoleSeniorAdmin), staffH.List)
	admin.POST("/staff", middleware.RequireRole(model.RoleSeniorAdmin), staffH.Create)
	admin.GET("/staff/:id", middleware.RequireRole(model.RoleSeniorAdmin), staffH.Get)
	admin.PUT("/staff/:id", middleware.RequireRole(model.RoleSeniorAdmin), staffH.Update)
	admin.POST("/staff/:id/:action", middleware.RequireRole(model.RoleSeniorAdmin), staffH.SetStatus)

	supplierH := NewSupplierHandler(deps.SupplierSvc)
	admin.GET("/suppliers", middleware.RequireRole(model.RoleAdmin), supplierH.List)
	admin.GET("/suppliers/:id", middleware.RequireRole(model.RoleAdmin), supplierH.Detail)
	admin.POST("/suppliers/:id/:action", middleware.RequireRole(model.RoleAdmin), supplierH.Review)
	admin.GET("/suppliers/:id/tags", middleware.RequireRole(model.RoleAdmin), supplierH.TagList)
	admin.PUT("/suppliers/:id/tags", middleware.RequireRole(model.RoleAdmin), supplierH.TagUpsert)
	admin.DELETE("/suppliers/:id/tags/:category", middleware.RequireRole(model.RoleAdmin), supplierH.TagDelete)

	return r
}

// grpcDispatcher 同端口 h2c 分流：HTTP/2 + application/grpc → gRPC server，其余 → Gin 引擎。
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

// NewServer 返回同端口分流 handler：REST 与 gRPC 共用同一端口（CLAUDE.md §十三 13.1）。
// grpc.Server 实现 http.Handler 接口，装配步直接传入。
// h2c 由装配步 http.Server 开启：Protocols.UnencryptedHTTP2 = true（Go 1.24+ 原生，
// 替代已废弃的 golang.org/x/net/http2/h2c 包），此处仅做请求分流。
func NewServer(engine *gin.Engine, grpcServer http.Handler) http.Handler {
	return &grpcDispatcher{engine: engine, grpcServer: grpcServer}
}
