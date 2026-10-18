package middleware

// jwt_internal_test.go 为身份中间件的包内测试。

import (
	"net/http"
	"sync"
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/require"
)

// TestWarnSharedSecretModelOnce 锁「开发模式首请求 WARN」的 Once 语义：
// development 首调恰一次 WARN、同 Once 复调不重复；production 零 WARN。
// 走包内注入入口（warnSharedSecretModelOnce），规避进程级 devModeHintOnce 不可复位的
// 测试死结——生产入口为 os.Getenv 惰性转发，逻辑与此等价。
func TestWarnSharedSecretModelOnce(t *testing.T) {
	logs := testutil.ObserverLogger(t)

	c, _ := testutil.QueryContext(t, http.MethodGet, "/")

	const warnMsg = "all services verify access tokens with one shared symmetric JWT_SECRET: any service holding it can mint tokens"

	// development：首调 WARN 恰一次，复调（Once 语义）不得重复
	once := &sync.Once{}
	warnSharedSecretModelOnce(c, once, func() string { return "development" })
	warnSharedSecretModelOnce(c, once, func() string { return "development" })
	require.Equal(t, 1, logs.FilterMessage(warnMsg).Len(), "开发模式首请求应恰好一次 WARN")

	// production：独立 Once 上零 WARN
	warnSharedSecretModelOnce(c, &sync.Once{}, func() string { return "production" })
	require.Equal(t, 1, logs.FilterMessage(warnMsg).Len(), "生产模式不得新增 WARN")
}
