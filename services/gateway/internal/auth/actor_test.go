package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestActorContext(t *testing.T) {
	assert.Equal(t, "-", ActorFromCtx(context.Background()), "缺失取固定占位，不留空")
	ctx := WithActor(context.Background(), "77777777-7777-4777-8777-777777777777")
	assert.Equal(t, "77777777-7777-4777-8777-777777777777", ActorFromCtx(ctx))
	assert.Equal(t, "-", ActorFromCtx(WithActor(context.Background(), "")))
	// typed key 不与字符串键碰撞。
	assert.Equal(t, "-", ActorFromCtx(context.WithValue(context.Background(), "user_id", "intruder"))) //nolint:staticcheck // 故意用内置类型键验证不碰撞
}
