package handler

import (
	"net/http"
	"net/url"
	"sync/atomic"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/trace"

	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
)

// Deps 装配依赖集中注入（组件⑨）。本服务 REST + WS + /metrics 同端口 8089，
// 无 gRPC server、无独立 METRICS_PORT。
type Deps struct {
	Svc            service.Service
	Hub            *service.Hub
	Authenticator  *middleware.TokenAuthenticator
	JWTSecret      string
	JWTSecretPrev  string
	Revocation     middleware.RevocationChecker
	ServiceName    string
	TracerProvider trace.TracerProvider
	Upgrader       websocket.Upgrader
	MongoChecker   health.NamedChecker
	ShuttingDown   *atomic.Bool
}

// NewRouter 构造 Gin 引擎：HTTPMetrics → wsTokenScrub → Recovery → otelgin。
//
// /health 恒 200 不做依赖检查；/ready 只装 Mongo ping checker（Redis / Kafka / SMTP /
// user-svc 一律不进 readiness），外包关停门闸；/metrics 走业务端口。
// /ws/chat 不挂 JWT 中间件（token 在查询参数，握手自行经 M4 token 级入口认证）。
// /api/v1 组挂 JWTAuthWithRevocation——**一律不信任 gateway 注入的 X-User-***（M4 自行验签）。
// §9.5 恰 11 行（1 行 WS 握手 + 10 行 REST）。
func NewRouter(d Deps) *gin.Engine {
	r := gin.New()
	r.Use(
		middleware.HTTPMetrics(),
		wsTokenScrub(), // 必须先于 Recovery：panic dump 不得带出握手 token（N2 ①）
		gin.Recovery(),
		otelgin.Middleware(d.ServiceName, otelgin.WithTracerProvider(d.TracerProvider)),
	)

	h := newHandlers(d)
	r.GET("/health", health.HealthHandler())
	r.GET("/ready", ReadyGateHandler(d.ShuttingDown, health.ReadyHandler(d.MongoChecker)))
	r.GET("/metrics", gin.WrapH(promhttp.Handler()))
	r.GET(wsHandshakePath, h.wsHandshake)

	guard := middleware.JWTAuthWithRevocation(d.JWTSecret, d.Revocation, d.JWTSecretPrev)
	api := r.Group("/api/v1", guard)

	api.GET("/notifications", h.ListInbox)
	api.GET("/notifications/unread-count", h.UnreadInbox)
	api.POST("/notifications/:id/read", h.MarkInboxRead)
	api.POST("/notifications/read-all", h.MarkAllInboxRead)

	api.GET("/conversations", h.ListConversations)
	api.GET("/conversations/unread-count", h.ConversationUnread)
	// GC8：会话历史与位点上报另挂角色门禁（仅客户与销售有会话）。
	api.GET("/conversations/:id/messages", middleware.RequireRole(jwtx.RoleCustomer, jwtx.RoleSales), h.ConversationHistory)
	api.POST("/conversations/:id/read", middleware.RequireRole(jwtx.RoleCustomer, jwtx.RoleSales), h.MarkConversationRead)

	// GC54：SA-only 端点只传 senior_admin（admin 不隐含放行 senior_admin 的反向）。
	ops := api.Group("/admin/ops/:service", middleware.RequireRole(jwtx.RoleSeniorAdmin))
	ops.GET("/dead-letters", h.ListDeadLetters)
	ops.POST("/dead-letters/:id/replay", h.ReplayDeadLetter)

	return r
}

// ReadyGateHandler 在关停门闸置位后使 /ready 立即 503（GC53 ①：先摘流量再排空），
// 其余情况透传给真正的 readiness handler。导出供 cmd 复用同一实现（不另写一份）。
func ReadyGateHandler(shuttingDown *atomic.Bool, next gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if shuttingDown != nil && shuttingDown.Load() {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"status": "shutting down"})
			return
		}
		next(c)
	}
}

// wsHandshakePath 是 WS 握手路径：access token 在其查询参数里（N2：浏览器 WebSocket 不能自定义请求头）。
const wsHandshakePath = "/ws/chat"

// ctxKeyWSToken 是握手 token 在 gin.Context 中的键：查询串被抹掉后，握手只能经此键取用。
const ctxKeyWSToken = "notify.ws.token"

// wsToken 取握手 token（由 wsTokenScrub 放入上下文）。不回退到 c.Query：中间件漏挂时握手一律 401，
// 而不是让 token 重新留在请求对象上。
func wsToken(c *gin.Context) string {
	v, _ := c.Get(ctxKeyWSToken)
	token, _ := v.(string)
	return token
}

// wsTokenScrub 把 /ws/chat 查询串里的 token 摘到上下文，并从请求对象上抹掉。
// N2 ①：「记录升级请求时剥离 token 查询参数」。gin.Recovery 在 debug 模式与 broken-pipe 分支会 dump
// 整个请求行（含查询串，它只遮蔽 Authorization 头），其余会 dump 请求的中间件同理——
// 在请求对象层面抹掉，任何下游日志都拿不到 token。其余查询参数原样保留。
func wsTokenScrub() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request != nil && c.Request.URL.Path == wsHandshakePath {
			c.Set(ctxKeyWSToken, c.Query("token"))
			c.Request.URL.RawQuery = stripTokenParam(c.Request.URL.RawQuery)
			if c.Request.RequestURI != "" {
				c.Request.RequestURI = c.Request.URL.RequestURI()
			}
		}
		c.Next()
	}
}

// stripTokenParam 从查询串里去掉 token 参数；查询串解析不了时整串丢弃（宁可少记，不漏凭据）。
func stripTokenParam(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	values.Del("token")
	return values.Encode()
}
