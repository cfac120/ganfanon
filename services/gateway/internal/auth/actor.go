package auth

import (
	"context"

	"github.com/cfac120/ganfanon/pkg/logger"
)

// actorKey 是终端用户 UUID 在请求 context 中的 typed key。
// 用私有结构体而非字符串：内置类型作 ctx 键会与其他包碰撞（staticcheck SA1029），
// 且 gin.Context 的 Keys 不随 c.Request.Context() 传播，出站审计需要独立通道。
type actorKey struct{}

// anonymousActor 是未认证请求的审计 user_id 取值（L26 禁留空）。
const anonymousActor = logger.AuditUserAnonymous

// WithActor 把**已验签**的终端用户 UUID 注入请求 ctx，供 dashboard / auditlog 的
// 出站审计取 actor。调用方（internal/auditlog、internal/router）只应在 M4/M7 或 SSR cookie 认证成功后注入，
// 绝不从 X-User-* 头取值。
func WithActor(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, actorKey{}, userID)
}

// ActorFromCtx 取注入的终端用户 UUID；缺失或空串返回固定占位 "-"。
func ActorFromCtx(ctx context.Context) string {
	if uid, ok := ctx.Value(actorKey{}).(string); ok && uid != "" {
		return uid
	}
	return anonymousActor
}
