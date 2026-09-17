// rbac.go 是 REST 服务的身份消费与角色门禁中间件（M5/M6 + GC54）。
//
// 身份来源：一律由 pkg/jwtx 的 JWTAuth 中间件**自行验签**后写入 ctx（M4 / GW1 /
// GC50）——gateway 注入的 `X-User-ID` / `X-User-Role` **不参与鉴权**，仅供日志与
// 链路标注；本包**不提供 header 信任型身份中间件**（直连端口伪造 header 不成立）。
package middleware

import (
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/gin-gonic/gin"
)

// ctxKeyUserID / ctxKeyRole 与 pkg/jwtx 注入的 key 命名一致（M4 / M6）。
const (
	ctxKeyUserID = "user_id"
	ctxKeyRole   = "role"
)

// abortWithAppErr 按统一错误格式（code/message/trace_id）终止请求。
func abortWithAppErr(ctx *gin.Context, appErr *apperr.AppError) {
	ctx.AbortWithStatusJSON(appErr.HTTPStatus,
		apperr.NewErrorResponse(appErr, apperr.TraceIDFromCtx(ctx.Request.Context())))
}

// RequireRole 角色门禁：ctx 中角色不在允许列表 → 403（M5）。
//
// 内置唯一包含关系（GC54）：**入参含 admin 时自动把 senior_admin 追加进允许集**，
// 路由注册处不必逐个补写（§9 中"角色 = A"等价于"A / SA"）；其余角色不做任何隐式扩展。
// 入参建议用 jwtx.Role* 常量而非裸字符串。
func RequireRole(roles ...string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(roles)+1)
	for _, r := range roles {
		allowed[r] = struct{}{}
	}
	if _, ok := allowed[jwtx.RoleAdmin]; ok {
		allowed[jwtx.RoleSeniorAdmin] = struct{}{}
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

// CtxUserID 返回认证中间件注入的 user_id，缺失返回空串。
func CtxUserID(c *gin.Context) string { return c.GetString(ctxKeyUserID) }

// CtxUserRole 返回认证中间件注入的 role，缺失返回空串。
func CtxUserRole(c *gin.Context) string { return c.GetString(ctxKeyRole) }
