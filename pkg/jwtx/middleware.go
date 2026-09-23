package jwtx

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const bearerPrefix = "Bearer "

// CtxKeyUserID / CtxKeyRole 为认证身份写入 Gin context 的 key（J7），**导出**作为
// pkg/middleware（RequireRole / CtxUserID / CtxUserRole，M5 / M6）的读取契约——
// 单一事实源，杜绝两份同值常量靠注释同步的静默漂移。region_id 暂无外部消费方，
// 保持包内常量（J5 RegionIDFromToken 经本包取用）。
const (
	CtxKeyUserID   = "user_id"
	CtxKeyRole     = "role"
	ctxKeyRegionID = "region_id"
)

// storeCallTimeout 为认证链上 TokenStore / RevocationChecker 调用的超时预算（与
// `pkg/health` H4「每 Checker 2s」同值）。GC37 的降级只在 store 返回 error 时生效，
// Redis 半死（连接已建但不响应）时若不加预算，会把一整个登录态请求拖到
// go-redis 默认 ReadTimeout × 重试次数（约 9s）。
const storeCallTimeout = 2 * time.Second

// devModeHintOnce 承载 M4 末句「开发模式首请求 WARN」的一次性标志。
// J0 已登记本例外：该标志与其所读的显示模式开关（LOG_MODE）不属密钥/凭据状态，
// 不构成本条「不持有全局状态 / 不读环境变量」的违反（密钥本身仍只能由参数注入）。
var devModeHintOnce sync.Once

// logSafe 取 logger（含 ctx 的 trace 字段）后执行日志闭包；logger.L() 未初始化时会
// panic——本包作为通用组件不假设调用方 bootstrap 顺序（与 pkg/health H4 同款兜底），
// 日志失败不得把「应放行的请求」或「应返回哨兵错误的调用」变成 panic。
func logSafe(ctx context.Context, fn func(l *zap.Logger)) {
	defer func() { _ = recover() }()
	fn(logger.LFromContext(ctx))
}

// RevocationChecker 提供用户的"吊销全部"时刻（零值 = 从未吊销）。
// 实现见各服务 token store（Redis key `user:revoked_at:{user_id}`，U24 / J10）。
// 实现方必须尊重 ctx 的 deadline（本包按 storeCallTimeout 下传）。
type RevocationChecker interface {
	RevokedAt(ctx context.Context, userID string) (time.Time, error)
}

// abortUnauthorized 按统一错误格式（code/message/trace_id）返回 401。
func abortUnauthorized(ctx *gin.Context, msg string) {
	appErr := apperr.ErrUnauthorized.WithMessage(msg)
	ctx.AbortWithStatusJSON(http.StatusUnauthorized,
		apperr.NewErrorResponse(*appErr, apperr.TraceIDFromCtx(ctx.Request.Context())))
}

// JWTAuthMiddleware 从 Authorization: Bearer <token> 提取并验证 access token（M4）。
// 验证成功将 user_id / role / region_id 注入 Gin context；失败返回 401 JSON 错误响应。
//
// 不含吊销检查；需要 M4 / GC37 校验侧的完整口径时用 JWTAuthMiddlewareWithRevocation。
//
// prevSecret 为轮换期前驱密钥（J12 双密钥轮换，可省略）：验签先当前后 prev。
func JWTAuthMiddleware(secret string, prevSecret ...string) gin.HandlerFunc {
	return jwtAuth(secret, prevSecret, nil)
}

// JWTAuthMiddlewareWithRevocation 为 M4 / GC37 校验侧的完整口径：验签后顺带查询
// store.RevokedAt——token.iat 不晚于该时刻（含同一秒，fail-closed 从严，与 J10
// 同款比较）→ 401；store 不可用时降级为仅校验 `exp` + WARN +
// auth_revocation_check_unavailable_total 递增（不阻断请求）。
// store 为 nil 直接 panic（装配错误 fail-fast）：nil store 会把完整口径静默降级为
// 无吊销检查的精简入口，GC37 校验侧被绕过且无任何告警。
func JWTAuthMiddlewareWithRevocation(secret string, store RevocationChecker, prevSecret ...string) gin.HandlerFunc {
	if store == nil {
		panic("jwtx: JWTAuthMiddlewareWithRevocation requires a non-nil RevocationChecker (nil silently disables GC37 revocation checks)")
	}
	return jwtAuth(secret, prevSecret, store)
}

// jwtAuth 两个入口共用实现：store 为 nil 时跳过吊销检查。
// keyfunc 在构造期经 newKeyfunc 预建一次（GR100：每请求复用，免去闭包与
// 密钥字节切片逐请求重建）。
//
// 空 secret 在装配期直接 panic（与 nil store 同款 fail-fast）：[]byte("") 是合法的
// HMAC 密钥，静默装配会让任何人以空密钥自签 token 通过全部验签——公开 API
// validateToken 侧的空密钥拒绝不覆盖本入口。
func jwtAuth(secret string, prevSecret []string, store RevocationChecker) gin.HandlerFunc {
	if secret == "" {
		panic("jwtx: JWTAuthMiddleware requires a non-empty JWT secret (an empty HMAC key lets anyone forge an access token)")
	}
	prev := ""
	if len(prevSecret) > 0 {
		prev = prevSecret[0]
	}
	keyfunc := newKeyfunc(secret, prev)
	return func(ctx *gin.Context) {
		warnSharedSecretModel(ctx)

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

		claims, err := parseAccessToken(tokenString, keyfunc)
		if err != nil {
			abortUnauthorized(ctx, "invalid or expired token")
			return
		}

		// M4 / GC37 校验侧：access token 吊销检查——token 签发于"吊销全部"时刻
		// 之前（含同一秒）即失效；store 不可用（含超时）时降级（仅 exp）并计数告警。
		if store != nil {
			callCtx, cancel := context.WithTimeout(ctx.Request.Context(), storeCallTimeout)
			revokedAt, err := store.RevokedAt(callCtx, claims.Subject)
			cancel()
			if err != nil {
				AuthRevocationCheckUnavailableTotal.Inc()
				logSafe(ctx.Request.Context(), func(l *zap.Logger) {
					l.Warn("revocation check unavailable, falling back to exp-only",
						zap.String("user_id", claims.Subject), zap.Error(err))
				})
			} else if !revokedAt.IsZero() && (claims.IssuedAt == nil || !claims.IssuedAt.After(revokedAt)) {
				// IssuedAt 缺失同样拒绝（fail-closed）：validateToken 已保证 iat 非 nil，
				// 此处判空为纵深防御，避免任何放宽让吊销检查静默 fail-open。
				abortUnauthorized(ctx, "token has been revoked")
				return
			}
		}

		ctx.Set(CtxKeyUserID, claims.Subject)
		ctx.Set(CtxKeyRole, claims.Role)
		ctx.Set(ctxKeyRegionID, claims.RegionID)

		ctx.Next()
	}
}

// warnSharedSecretModelOnce 在开发模式下首个请求提示一次共享对称密钥模型（M4）——
// 全部服务持同一把 JWT_SECRET，任一服务都能签出合法 token。once / mode 参数化以便
// 测试注入（once 不可复位，进程级实例只经生产入口使用；测试传新建 Once + 固定 mode）。
func warnSharedSecretModelOnce(ctx *gin.Context, once *sync.Once, mode string) {
	once.Do(func() {
		if mode != "development" {
			return
		}
		logSafe(ctx.Request.Context(), func(l *zap.Logger) {
			l.Warn(
				"all services verify access tokens with one shared symmetric JWT_SECRET: any service holding it can mint tokens",
				zap.String("hint", "shared-symmetric-secret-model"))
		})
	})
}

// logMode 为显示模式开关（J0 已登记例外允许读 LOG_MODE），进程启动时读取一次：
// 环境变量在进程生命周期内固定，而逐请求 os.Getenv 会让每个请求都做一次 environ
// 线性扫描（once 消费后 fn 不再执行，但实参求值依旧发生）。
var logMode = os.Getenv("LOG_MODE")

// warnSharedSecretModel 为生产入口：配包级一次性标志。
func warnSharedSecretModel(ctx *gin.Context) {
	warnSharedSecretModelOnce(ctx, &devModeHintOnce, logMode)
}

// UserIDFromToken 从 Gin context 读取认证中间件注入的 user_id。
func UserIDFromToken(c *gin.Context) string {
	return c.GetString(CtxKeyUserID)
}

// RoleFromToken 从 Gin context 读取认证中间件注入的 role。
func RoleFromToken(c *gin.Context) string {
	return c.GetString(CtxKeyRole)
}

// RegionIDFromToken 从 Gin context 读取认证中间件注入的 region_id（J12 的
// `region_id` claim 在服务端的取用面——PR4 / PR9 浏览态计价的区域来源）。
// 未认证返回 0（0 不是合法区域 ID，区域为 1–9，见 pkg/locale）。
func RegionIDFromToken(c *gin.Context) int8 {
	if v, ok := c.Get(ctxKeyRegionID); ok {
		if id, ok := v.(int8); ok {
			return id
		}
	}
	return 0
}
