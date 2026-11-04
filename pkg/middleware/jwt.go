// jwt.go 是 REST 服务的身份中间件（`JWTAuth` / `JWTAuthWithRevocation` + 身份取用）。
//
// 身份来源：从 `Authorization: Bearer <access token>` 取 token，用 pkg/jwtx 的验签面
// （[jwtx.NewTokenValidator]，构造期预建 keyfunc）**自行验签**后写入 gin.Context；
// gateway 注入的 `X-User-ID` / `X-User-Role` **不参与鉴权**，仅供日志与链路标注；
// 本包**不提供 header 信任型身份中间件**（直连端口伪造 header 不成立）。
//
// 注：本段是**文件级注释**，与 package 子句之间刻意留空行——若紧贴 package，
// Go 会把它当作第二处 package doc，godoc 会把「jwt.go 是…」当包摘要首行拼进去
// （本包的 package doc 唯一处在 ratelimit.go）。

package middleware

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const bearerPrefix = "Bearer "

// 认证身份 ctx key 的单一事实源 = 本包：
// 同值常量不再分散在消费方，杜绝"两份同值常量靠注释同步"的静默漂移。
const (
	// CtxKeyUserID / CtxKeyRole 为身份中间件写入 gin.Context 的身份 key。
	CtxKeyUserID = "user_id"
	CtxKeyRole   = "role"
	// ctxKeyRegionID 承载 `region_id` claim（浏览态计价区域来源）；
	// 经 [CtxRegionID] 取用。
	ctxKeyRegionID = "region_id"
)

// storeCallTimeout 为认证链上 RevocationChecker 调用的超时预算（与 `pkg/health`
// 「每 Checker 2s」同值）。降级只在 store 返回 error 时生效，Redis 半死
// （连接已建但不响应）时若不加预算，会把一整个登录态请求拖到 go-redis 默认
// ReadTimeout × 重试次数（约 9s）。
const storeCallTimeout = 2 * time.Second

// devModeHintOnce 承载「开发模式首请求 WARN」的一次性标志。
// 该标志与其所读的显示模式开关（LOG_MODE）不属密钥/凭据状态，不违反
// 「不持有全局状态 / 不读环境变量」的约束（密钥本身仍只能由参数注入）。
var devModeHintOnce sync.Once

// RevocationChecker 提供用户的“吊销全部”时刻（零值 = 从未吊销）。
// 实现见各服务 token store（Redis key `user:revoked_at:{user_id}`）。
// 实现方必须尊重 ctx 的 deadline（本包按 storeCallTimeout 下传）。
type RevocationChecker interface {
	RevokedAt(ctx context.Context, userID string) (time.Time, error)
}

// abortUnauthorized 按唯一出口构造 401（code=40100 / 覆写 message / trace_id）。
func abortUnauthorized(ctx *gin.Context, msg string) {
	abortWithAppErr(ctx, apperr.ErrUnauthorized.WithMessage(msg))
}

// JWTAuth 从 Authorization: Bearer <token> 提取并验证 access token（精简入口）。
// 验证成功将 user_id / role / region_id 注入 Gin context；失败返回 401
// JSON 错误响应（ErrUnauthorized=40100）。
//
// 不含吊销检查；需要吊销校验侧的完整口径时用 JWTAuthWithRevocation。
//
// prevSecret 为轮换期前驱密钥（双密钥轮换，可省略）：验签先当前后 prev。
// 空 secret 装配期 panic（fail-fast）——密钥由调用方从配置注入，禁止字面量。
func JWTAuth(secret string, prevSecret ...string) gin.HandlerFunc {
	return jwtAuth(secret, prevSecret, nil)
}

// JWTAuthWithRevocation 为吊销校验侧的完整口径：验签后顺带查询
// store.RevokedAt——token.iat 不晚于该时刻（含同一秒，fail-closed 从严）→ 401；
// store 不可用时降级为仅校验 `exp` + WARN +
// auth_revocation_check_unavailable_total 递增（不阻断请求）。
// store 为 nil 直接 panic（装配错误 fail-fast）：nil store 会把完整口径静默降级为
// 无吊销检查的精简入口，吊销校验被绕过且无任何告警。
func JWTAuthWithRevocation(secret string, store RevocationChecker, prevSecret ...string) gin.HandlerFunc {
	if store == nil {
		panic("middleware: JWTAuthWithRevocation requires a non-nil RevocationChecker (nil silently disables GC37 revocation checks)")
	}
	return jwtAuth(secret, prevSecret, store)
}

// jwtAuth 两个入口共用实现：store 为 nil 时跳过吊销检查。
// 验签函数在构造期经 [jwtx.NewTokenValidator] 预建一次（每请求复用，免去
// 闭包与密钥字节切片逐请求重建）。
//
// 空 secret 在装配期直接 panic（与 nil store 同款 fail-fast）：[]byte("") 是合法的
// HMAC 密钥，静默装配会让任何人以空密钥自签 token 通过全部验签。
func jwtAuth(secret string, prevSecret []string, store RevocationChecker) gin.HandlerFunc {
	validate, err := jwtx.NewTokenValidator(secret, prevSecret...)
	if err != nil {
		panic("middleware: JWTAuth requires a non-empty JWT secret (an empty HMAC key lets anyone forge an access token)")
	}
	return func(ctx *gin.Context) {
		warnSharedSecretModel(ctx)
		if authenticate(ctx, validate, store) {
			ctx.Next()
		}
	}
}

// authenticate 执行「Bearer 解析 → 验签 → 吊销检查 → 写身份 ctx」完整口径
// （JWTAuth / JWTAuthWithRevocation / OptionalJWTAuth 三者共用）：
// 返回 false 表示请求已中止（401 已写出），true 表示身份已写入 ctx。
// 缺 Authorization 头、格式错、token 为空串、验签失败、吊销命中均为中止分支。
func authenticate(ctx *gin.Context, validate jwtx.TokenValidator, store RevocationChecker) bool {
	authHeader := ctx.GetHeader("Authorization")
	if authHeader == "" {
		abortUnauthorized(ctx, "authorization token required")
		return false
	}

	if !strings.HasPrefix(authHeader, bearerPrefix) {
		abortUnauthorized(ctx, "invalid authorization header format")
		return false
	}

	tokenString := strings.TrimPrefix(authHeader, bearerPrefix)
	if tokenString == "" {
		abortUnauthorized(ctx, "authorization token required")
		return false
	}

	claims, err := validate(tokenString)
	if err != nil {
		abortUnauthorized(ctx, "invalid or expired token")
		return false
	}

	// 吊销检查：access token 签发于"吊销全部"时刻
	// 之前（含同一秒）即失效；store 不可用（含超时）时降级（仅 exp）并计数告警。
	if store != nil {
		callCtx, cancel := context.WithTimeout(ctx.Request.Context(), storeCallTimeout)
		revokedAt, err := store.RevokedAt(callCtx, claims.Subject)
		cancel()
		if err != nil {
			AuthRevocationCheckUnavailableTotal.Inc()
			logger.LFromContext(ctx.Request.Context()).Warn("revocation check unavailable, falling back to exp-only",
				zap.String("user_id", claims.Subject), zap.Error(err))
		} else if !revokedAt.IsZero() && (claims.IssuedAt == nil || !claims.IssuedAt.After(revokedAt)) {
			// IssuedAt 缺失同样拒绝（fail-closed）：验签侧已保证 iat 非 nil，
			// 此处判空为纵深防御，避免任何放宽让吊销检查静默 fail-open。
			abortUnauthorized(ctx, "token has been revoked")
			return false
		}
	}

	ctx.Set(CtxKeyUserID, claims.Subject)
	ctx.Set(CtxKeyRole, claims.Role)
	ctx.Set(ctxKeyRegionID, claims.RegionID)

	return true
}

// OptionalJWTAuth 为 M7 登记的可选身份入口：无 Authorization 头 → 匿名放行
// （不写身份 ctx，CtxUserID 返回空串、CtxRegionID 返回 0）；有 token → 与
// JWTAuthWithRevocation 完整口径同路径（验签失败 / 吊销命中 → 401）。
// 装配期 fail-fast（nil store / 空 secret panic）与 store 降级口径同
// JWTAuthWithRevocation——携带了 token 就必须验签通过，不得静默降级为匿名。
func OptionalJWTAuth(secret string, store RevocationChecker, prevSecret ...string) gin.HandlerFunc {
	if store == nil {
		panic("middleware: OptionalJWTAuth requires a non-nil RevocationChecker (nil silently disables GC37 revocation checks)")
	}
	validate, err := jwtx.NewTokenValidator(secret, prevSecret...)
	if err != nil {
		panic("middleware: OptionalJWTAuth requires a non-empty JWT secret (an empty HMAC key lets anyone forge an access token)")
	}
	return func(ctx *gin.Context) {
		if ctx.GetHeader("Authorization") == "" {
			ctx.Next() // 匿名放行（M7）：不写身份 ctx
			return
		}
		warnSharedSecretModel(ctx)
		if authenticate(ctx, validate, store) {
			ctx.Next()
		}
	}
}

// warnSharedSecretModelOnce 在开发模式下首个请求提示一次共享对称密钥模型——
// 全部服务持同一把 JWT_SECRET，任一服务都能签出合法 token。once / mode 参数化以便
// 测试注入（once 不可复位，进程级实例只经生产入口使用；测试传新建 Once + 固定 mode）。
// mode 为惰性取值函数：只在 once.Do 首次执行时求值，逐请求零 environ 扫描。
func warnSharedSecretModelOnce(ctx *gin.Context, once *sync.Once, mode func() string) {
	once.Do(func() {
		if mode() != "development" {
			return
		}
		logger.LFromContext(ctx.Request.Context()).Warn(
			"all services verify access tokens with one shared symmetric JWT_SECRET: any service holding it can mint tokens",
			zap.String("hint", "shared-symmetric-secret-model"))
	})
}

// warnSharedSecretModel 为生产入口：配包级一次性标志。LOG_MODE（允许读）经惰性取值函数在首次请求时读取一次——包级 var 会在 init 期固化 env、
// 使该分支无法经 t.Setenv 测试；once.Do 语义保证 environ 线性扫描同样只发生一次。
func warnSharedSecretModel(ctx *gin.Context) {
	warnSharedSecretModelOnce(ctx, &devModeHintOnce, func() string { return os.Getenv("LOG_MODE") })
}

// CtxRegionID 返回认证中间件注入的 region_id（服务端取用面，
// 浏览态计价区域来源）；未认证返回 0（0 不是合法区域 ID，区域为 1–9，
// 见 pkg/locale）。
func CtxRegionID(c *gin.Context) int8 {
	if v, ok := c.Get(ctxKeyRegionID); ok {
		if id, ok := v.(int8); ok {
			return id
		}
	}
	return 0
}
