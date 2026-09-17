package jwtx

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const bearerPrefix = "Bearer "

// RevocationChecker 提供用户的"吊销全部"时刻（零值 = 从未吊销）。
// 实现见各服务 token store（Redis key `user:revoked_at:{user_id}`，U24 / J10）。
type RevocationChecker interface {
	RevokedAt(ctx context.Context, userID string) (time.Time, error)
}

// abortUnauthorized 按统一错误格式（code/message/trace_id）返回 401。
func abortUnauthorized(ctx *gin.Context, msg string) {
	appErr := apperr.ErrUnauthorized.WithMessage(msg)
	ctx.AbortWithStatusJSON(http.StatusUnauthorized,
		apperr.NewErrorResponse(appErr, apperr.TraceIDFromCtx(ctx.Request.Context())))
}

// JWTAuthMiddleware 从 Authorization: Bearer <token> 提取并验证 access token（M4）。
// 验证成功将 user_id 和 role 注入 Gin context；失败返回 401 JSON 错误响应。
//
// 不含吊销检查；需要 M4 / GC37 校验侧的完整口径时用 JWTAuthMiddlewareWithRevocation。
func JWTAuthMiddleware(secret string) gin.HandlerFunc {
	return jwtAuth(secret, nil)
}

// JWTAuthMiddlewareWithRevocation 为 M4 / GC37 校验侧的完整口径：验签后顺带查询
// store.RevokedAt——token.iat 不晚于该时刻（含同一秒，fail-closed 从严，与 J10
// 同款比较）→ 401；store 不可用时降级为仅校验 `exp` + WARN +
// auth_revocation_check_unavailable_total 递增（不阻断请求）。
func JWTAuthMiddlewareWithRevocation(secret string, store RevocationChecker) gin.HandlerFunc {
	return jwtAuth(secret, store)
}

// jwtAuth 两个入口共用实现：store 为 nil 时跳过吊销检查。
func jwtAuth(secret string, store RevocationChecker) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		authHeader := ctx.GetHeader("Authorization")
		if authHeader == "" {
			abortUnauthorized(ctx, "authorization token required")
			return
		}

		if !strings.HasPrefix(authHeader, bearerPrefix) {
			abortUnauthorized(ctx, "invalid authorization header format")
			return
		}

		tokenString := strings.TrimPrefix(authHeader, bearerPrefix)
		if tokenString == "" {
			abortUnauthorized(ctx, "authorization token required")
			return
		}

		claims, err := ValidateAccessToken(tokenString, secret)
		if err != nil {
			abortUnauthorized(ctx, "invalid or expired token")
			return
		}

		// M4 / GC37 校验侧：access token 吊销检查——token 签发于"吊销全部"时刻
		// 之前（含同一秒）即失效；store 不可用时降级（仅 exp）并计数告警。
		if store != nil {
			revokedAt, err := store.RevokedAt(ctx.Request.Context(), claims.UserID)
			if err != nil {
				AuthRevocationCheckUnavailableTotal.Inc()
				logger.L().Warn("revocation check unavailable, falling back to exp-only",
					zap.String("user_id", claims.UserID), zap.Error(err))
			} else if !revokedAt.IsZero() && claims.IssuedAt != nil && !claims.IssuedAt.After(revokedAt) {
				abortUnauthorized(ctx, "token has been revoked")
				return
			}
		}

		ctx.Set("user_id", claims.UserID)
		ctx.Set("role", claims.Role)

		ctx.Next()
	}
}

// UserIDFromToken 从 Gin context 读取认证中间件注入的 user_id。
func UserIDFromToken(c *gin.Context) string {
	return c.GetString("user_id")
}

// RoleFromToken 从 Gin context 读取认证中间件注入的 role。
func RoleFromToken(c *gin.Context) string {
	return c.GetString("role")
}
