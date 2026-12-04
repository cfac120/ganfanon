package auth

import (
	"net/http"
	"strings"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// L18 gateway 组登记的五个审计 action 之一。五类 resource 恒 "-"，
// user_id 已认证取 UUID、未认证取 "-"。
const (
	// ActionAuthFailed 本层认证/角色门禁拒绝（M4/M7 的 401 与 M5 的 403 共用）。
	ActionAuthFailed = "auth_failed"
	// ResultRejected 拒绝类审计的 result 取值。
	ResultRejected = logger.ResultRejected
	// auditResourceNone 五类 gateway 审计的固定 resource 取值。
	auditResourceNone = logger.AuditResourceNone
	// auditUserAnonymous 未认证请求的 user_id 取值。
	auditUserAnonymous = logger.AuditUserAnonymous
)

// identityHeaderPrefix 是被剥离的客户端身份头前缀（大小写不敏感）。
const identityHeaderPrefix = "x-user-"

// BearerDeps 是两条 Bearer 入站口径的装配结果：
// Required = M4 JWTAuthWithRevocation（必验），Optional = M7 OptionalJWTAuth（可选身份）。
type BearerDeps struct {
	Required gin.HandlerFunc
	Optional gin.HandlerFunc
}

// NewBearerDeps 装配 M4 / M7。nil store 或空 secret 由 pkg/middleware 在构造期 panic
// （fail-fast）：nil store 会把完整口径静默降级为无吊销检查，GC37 校验侧被绕过且无告警。
// prev 为空串时 jwtx 按单密钥处理，轮换期传前驱密钥即可。
func NewBearerDeps(secret, prev string, store middleware.RevocationChecker) BearerDeps {
	return BearerDeps{
		Required: middleware.JWTAuthWithRevocation(secret, store, prev),
		Optional: middleware.OptionalJWTAuth(secret, store, prev),
	}
}

// StripAndInjectIdentity 大小写不敏感剥离全部客户端自带的 X-User-*，
// 只在 M4 claims 已验（身份已写入 ctx）后注入 X-User-ID / X-User-Role。
//
// 注入值仅供下游日志与链路标注，不参与鉴权（GC50 / GW1）；本函数绝不把这些头
// 反读进认证上下文——否则直连业务端口伪造头即可冒充任意用户。
func StripAndInjectIdentity(c *gin.Context) {
	for k := range c.Request.Header {
		// EqualFold 而非 ToLower：热路径逐头比较不产生分配。
		if len(k) >= len(identityHeaderPrefix) && strings.EqualFold(k[:len(identityHeaderPrefix)], identityHeaderPrefix) {
			delete(c.Request.Header, k)
		}
	}
	userID := middleware.CtxUserID(c)
	if userID == "" {
		return
	}
	c.Request.Header.Set("X-User-ID", userID)
	c.Request.Header.Set("X-User-Role", middleware.CtxUserRole(c))
}

// AuditBearer 包装 M4 / M7，仅对**本层**产生的 401 写一次 auth_failed/rejected 审计。
// 挂载范围覆盖全部必验路由与使用 M7 的公开路由：公开路由携带非法 Bearer 被 gateway
// 拒绝同样审计。
//
// 判据（两条同时成立才算本层拒绝）：
//  1. 请求已 abort 且状态为 401——反代透传下游 401 时只写状态、不 abort，故天然排除；
//  2. 身份 ctx 为空——M4/M7 验签成功必先写 CtxKeyUserID 再 c.Next()，身份存在即说明
//     本层已放行，其后的 401 只能来自下游或业务 handler。
//
// 依赖的不变量：gateway 内 401 的唯一 abort 来源就是本层认证（反代不 abort、
// 自有 handler 只产 400/403/404/429/502/503/504）。
func AuditBearer(local gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		local(c)
		if !c.IsAborted() || c.Writer.Status() != http.StatusUnauthorized {
			return
		}
		if middleware.CtxUserID(c) != "" {
			return
		}
		auditLocalRejection(c, http.StatusUnauthorized)
	}
}

// auditLocalRejection 写一条本层拒绝审计：resource 恒 "-"，user_id 已认证取 UUID、
// 未认证取 "-"，附 http_status。GC46：不写 token、cookie、Authorization。
func auditLocalRejection(c *gin.Context, status int) {
	userID := middleware.CtxUserID(c)
	if userID == "" {
		userID = auditUserAnonymous
	}
	logger.AuditFailureWithFields(logger.LFromContext(c.Request.Context()),
		userID, ActionAuthFailed, auditResourceNone, ResultRejected,
		zap.Int("http_status", status))
}
