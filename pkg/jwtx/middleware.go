package jwtx

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const bearerPrefix = "Bearer "

// JWTAuthMiddleware 从 Authorization: Bearer <token> 提取并验证 access token。
// 验证成功将 user_id 和 role 注入 Gin context；失败返回 401 JSON 错误响应。
func JWTAuthMiddleware(secret string) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		authHeader := ctx.GetHeader("Authorization")
		if authHeader == "" {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"code":    40101,
				"message": "authorization token required",
			})
			return
		}

		if !strings.HasPrefix(authHeader, bearerPrefix) {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"code":    40101,
				"message": "invalid authorization header format",
			})
			return
		}

		tokenString := strings.TrimPrefix(authHeader, bearerPrefix)
		if tokenString == "" {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"code":    40101,
				"message": "authorization token required",
			})
			return
		}

		claims, err := ValidateAccessToken(tokenString, secret)
		if err != nil {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"code":    40102,
				"message": "invalid or expired token",
			})
			return
		}

		ctx.Set("user_id", claims.UserID)
		ctx.Set("role", claims.Role)

		ctx.Next()
	}
}

// UserIDFromToken 从 Gin context 读取 JWTAuthMiddleware 注入的 user_id。
func UserIDFromToken(c *gin.Context) string {
	return c.GetString("user_id")
}

// RoleFromToken 从 Gin context 读取 JWTAuthMiddleware 注入的 role。
func RoleFromToken(c *gin.Context) string {
	return c.GetString("role")
}
