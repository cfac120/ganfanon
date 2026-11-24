package handler

import (
	"database/sql"
	"net/http"
	"net/netip"
	"strings"

	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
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
	// TrustedProxyCIDRs 只影响登录限流 IP 解析，不改变其他 REST / 限流口径。
	TrustedProxyCIDRs []netip.Prefix

	// JWTSecret 为 M4 身份中间件的验签密钥（J0：来自配置，禁止字面量）。
	JWTSecret string
	// JWTSecretPrev 为 J12 双密钥轮换的前驱密钥（JWT_SECRET_PREV）：签发只用当前、
	// 验签先当前后 prev；空 = 无轮换进行中。
	JWTSecretPrev string
	// Revocation 为 access token 吊销检查的可选来源（M4 / GC37 校验侧）；nil = 仅校验 exp。
	Revocation middleware.RevocationChecker
	// Store 为 must_change_password 拦截中间件读取权威用户行的入口（U6 服务端强制）。
	Store store.Store

	AuthSvc        authSvc
	RegisterSvc    registerSvc
	ChallengeSvc   challengeSvc
	CertAdminSvc   certAdminSvc
	CertReissueSvc certReissueSvc
	CustomerSvc    customerSvc
	StaffSvc       staffSvc
	SupplierSvc    supplierSvc
	DeadLetterSvc  deadLetterSvc
}

// mustChangeWhitelist U6 服务端强制的放行端点：must_change_password=1 的用户仅可
// 调 change-password / logout / GET users/me，其余 REST 端点一律 409——
// 仅靠前端跳转可被直接构造 API 调用绕过。
var mustChangeWhitelist = map[string]struct{}{
	"/api/v1/auth/change-password": {},
	"/api/v1/auth/logout":          {},
	"/api/v1/users/me":             {},
}

// mustChangePasswordGuard U6 服务端强制中间件：读权威用户行（无缓存——must_change
// 置 0 后须立即恢复全量访问，DB 直读保证一致）。DB 读失败按放行处理 + WARN
// （fail-open：避免 DB 抖动把全量端点锁死成 409；该用户后续写操作仍会被 store 打到）。
// userStore 为 nil（装配降级 / 测试零依赖）时整体放行——不得把端点锁死。
func mustChangePasswordGuard(userStore store.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		if userStore == nil {
			c.Next()
			return
		}
		if _, allowed := mustChangeWhitelist[c.Request.URL.Path]; allowed {
			c.Next()
			return
		}
		userID := middleware.CtxUserID(c)
		if userID == "" {
			c.Next() // 未认证：由组内 M4 中间件兜底
			return
		}
		u, err := userStore.GetUserByID(c.Request.Context(), userID)
		if err != nil {
			// 降级口径（U6 登记）：DB 读失败按放行处理 + WARN（fail-open，可用性优先——
			// DB 抖动不得把全量端点锁死成 409），必须留痕不得静默。
			logger.LFromContext(c.Request.Context()).Warn("must_change_password guard: read authoritative user row failed, allowing request (U6 fail-open)",
				zap.String("user_id", userID), zap.Error(err))
			c.Next()
			return
		}
		if u.MustChangePassword {
			// E10 ⑨：409 "please change your initial password first"
			respondError(c, errMustChangePassword)
			c.Abort()
			return
		}
		c.Next()
	}
}

// NewRouter 构造 Gin 引擎：中间件链 HTTP 指标（GC52）→ recovery → otelgin（入站 HTTP span）。
// M4 身份中间件不挂全局——/health /ready 探针无 token，随 self/admin 组创建时挂组级；
// 身份一律来自 JWT 自行验签（GW1：gateway 注入头不参与鉴权）。
func NewRouter(deps Deps) *gin.Engine {
	r := gin.New()
	r.Use(
		// GC52 通用指标 `http_request_duration_seconds`（method/path/status）挂**最外层**：
		// 置于 Recovery 内层时 panic 请求不会回到观测点，5xx 率与 P99 会静默漏计。
		middleware.HTTPMetrics(),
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

	authH := NewAuthHandler(deps.AuthSvc, deps.RegisterSvc, deps.ChallengeSvc, deps.TrustedProxyCIDRs)
	public := r.Group("/api/v1/auth") // 公开路由，无门禁（U2/U4/U5/U6）
	public.GET("/challenge", authH.Challenge)
	public.POST("/otp/send", authH.OTPSend)
	public.POST("/register", authH.Register)
	public.POST("/login", authH.Login)
	public.POST("/refresh", authH.Refresh)
	public.POST("/password-reset/otp/send", authH.PasswordResetOTPSend)
	public.POST("/password-reset", authH.PasswordReset)

	guard := []gin.HandlerFunc{
		middleware.JWTAuthWithRevocation(deps.JWTSecret, deps.Revocation, deps.JWTSecretPrev),
		mustChangePasswordGuard(deps.Store),
	}
	self := r.Group("/api/v1", guard...) // 登录态（全角色），无角色门禁
	self.POST("/auth/change-password", authH.ChangePassword)
	self.POST("/auth/logout", authH.Logout)

	userH := NewUserHandler(deps.CustomerSvc, deps.CertReissueSvc)
	self.GET("/users/me", userH.Me)
	self.PUT("/users/me/name", userH.UpdateMyName) // 仅本人：路径无 id，user_id 取自认证上下文
	self.POST("/users/me/certificate/reissue", userH.CertReissue)

	certH := NewCertHandler(deps.CertAdminSvc)
	admin := r.Group("/api/v1/admin", guard...) // 管理端点：登录态 + 逐端点角色门禁
	admin.GET("/certificates", middleware.RequireRole(jwtx.RoleAdmin), certH.List)
	admin.POST("/certificates/:certID/revoke", middleware.RequireRole(jwtx.RoleAdmin), certH.Revoke)
	admin.POST("/certificates/verify", middleware.RequireRole(jwtx.RoleAdmin), certH.Verify)

	customerH := NewCustomerHandler(deps.CustomerSvc)
	admin.GET("/customers", middleware.RequireRole(jwtx.RoleSales, jwtx.RoleAdmin), customerH.List)
	admin.GET("/customers/:id", middleware.RequireRole(jwtx.RoleSales, jwtx.RoleAdmin), customerH.Detail)
	admin.PUT("/customers/:id/sales", middleware.RequireRole(jwtx.RoleAdmin), customerH.BindSales)

	staffH := NewStaffHandler(deps.StaffSvc)
	admin.GET("/employees", middleware.RequireRole(jwtx.RoleSeniorAdmin), staffH.List)
	admin.POST("/employees", middleware.RequireRole(jwtx.RoleSeniorAdmin), staffH.Create)
	// options 为 A / SA 只读端点（§9.1 L985：非管理端点，不适用 SA 门禁——员工全量
	// 列表为 SA 独占，无本端点则 admin 视角的指派表单无数据可填）
	admin.GET("/employees/options", middleware.RequireRole(jwtx.RoleAdmin), staffH.Options)
	admin.GET("/employees/:id", middleware.RequireRole(jwtx.RoleSeniorAdmin), staffH.Get)
	admin.PUT("/employees/:id", middleware.RequireRole(jwtx.RoleSeniorAdmin), staffH.Update)
	admin.POST("/employees/:id/status", middleware.RequireRole(jwtx.RoleSeniorAdmin), staffH.SetStatus)
	admin.POST("/employees/:id/reset-password", middleware.RequireRole(jwtx.RoleSeniorAdmin), staffH.ResetPassword)

	supplierH := NewSupplierHandler(deps.SupplierSvc)
	admin.GET("/suppliers", middleware.RequireRole(jwtx.RoleAdmin), supplierH.List)
	admin.GET("/suppliers/:id", middleware.RequireRole(jwtx.RoleAdmin), supplierH.Detail)
	admin.PUT("/suppliers/:id", middleware.RequireRole(jwtx.RoleAdmin), supplierH.Edit)
	admin.POST("/suppliers/:id/status", middleware.RequireRole(jwtx.RoleAdmin), supplierH.SetStatus)
	admin.POST("/suppliers/:id/approve", middleware.RequireRole(jwtx.RoleAdmin), supplierH.Approve)
	admin.POST("/suppliers/:id/reject", middleware.RequireRole(jwtx.RoleAdmin), supplierH.Reject)
	admin.PUT("/suppliers/:id/tags", middleware.RequireRole(jwtx.RoleAdmin), supplierH.TagUpsert)
	admin.DELETE("/suppliers/:id/tags/:category", middleware.RequireRole(jwtx.RoleAdmin), supplierH.TagDelete)

	opsH := NewOpsHandler(deps.DeadLetterSvc)
	// OR20 ④：{service} 白名单消歧——user-svc 侧仅受理 user-svc（§九 通用约定 ⑥）
	admin.GET("/ops/:service/dead-letters", middleware.RequireRole(jwtx.RoleSeniorAdmin), opsH.DeadLetterList)
	admin.POST("/ops/:service/dead-letters/:id/replay", middleware.RequireRole(jwtx.RoleSeniorAdmin), opsH.DeadLetterReplay)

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
