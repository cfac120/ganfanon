// rbac.go 是 gateway 后所有服务共用的 REST 身份中间件——它编码的是 gateway
// 的注入契约（GW1：gateway 验签 JWT 后剥离 Authorization、注入 X-User-ID/
// X-User-Role），不属于任何单一服务的领域知识；各服务路由统一以
// AuthFromHeaders + RequireRole 组合声明门禁（AD2/AD63）。
package middleware

import (
	"os"
	"sync"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	// headerUserID / headerUserRole 由 gateway 验签后注入（GW1）。
	// 服务信任 gateway 注入的 header，不二次验 JWT（REST 认证模型）。
	headerUserID   = "X-User-ID"
	headerUserRole = "X-User-Role"

	// ctxKeyUserID / ctxKeyRole 与 pkg/jwtx 注入的 key 命名一致。
	ctxKeyUserID = "user_id"
	ctxKeyRole   = "role"
)

// abortWithAppErr 按统一错误格式（code/message/trace_id）终止请求。
func abortWithAppErr(ctx *gin.Context, appErr *apperr.AppError) {
	ctx.AbortWithStatusJSON(appErr.HTTPStatus,
		apperr.NewErrorResponse(appErr, apperr.TraceIDFromCtx(ctx.Request.Context())))
}

// AuthFromHeaders 读 gateway 注入的 X-User-ID/X-User-Role 写入 gin.Context，
// 供 CtxUserID/CtxUserRole/RequireRole 消费；任一缺失 → 401。
//
// 信任模型（已知限制 1）：本地绕过 gateway 直连服务端口可伪造 header，
// 生产防伪边界由 gateway 剥离前端同名 header + K8s NetworkPolicy 保证（DP1）。
// 开发模式（LOG_MODE=development）下首次请求记录 WARN 提示身份可伪造。
func AuthFromHeaders() gin.HandlerFunc {
	devMode := os.Getenv("LOG_MODE") == "development"
	var spoofWarnOnce sync.Once
	return func(ctx *gin.Context) {
		userID := ctx.GetHeader(headerUserID)
		role := ctx.GetHeader(headerUserRole)
		if userID == "" || role == "" {
			abortWithAppErr(ctx, apperr.ErrUnauthorized.WithMessage("missing identity headers"))
			return
		}

		ctx.Set(ctxKeyUserID, userID)
		ctx.Set(ctxKeyRole, role)

		if devMode {
			spoofWarnOnce.Do(func() {
				logger.L().Warn("identity trusted from gateway-injected headers; direct port access allows spoofing (dev mode)",
					zap.String("user_id", userID))
			})
		}

		ctx.Next()
	}
}

// RequireRole 角色门禁：ctx 中角色不在允许列表 → 403。
// 允许列表由各服务 router 路由注册处按端点声明（AD2/AD63）；入参建议用
// jwtx.RoleXxx 常量而非裸字符串。
func RequireRole(roles ...string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(roles))
	for _, r := range roles {
		allowed[r] = struct{}{}
	}
	return func(ctx *gin.Context) {
		role := ctx.GetString(ctxKeyRole)
		if _, ok := allowed[role]; !ok {
			abortWithAppErr(ctx, apperr.ErrForbidden.WithMessage("role not allowed"))
			return
		}
		ctx.Next()
	}
}

// CtxUserID 返回 AuthFromHeaders 注入的 user_id，缺失返回空串。
func CtxUserID(c *gin.Context) string { return c.GetString(ctxKeyUserID) }

// CtxUserRole 返回 AuthFromHeaders 注入的 role，缺失返回空串。
func CtxUserRole(c *gin.Context) string { return c.GetString(ctxKeyRole) }
