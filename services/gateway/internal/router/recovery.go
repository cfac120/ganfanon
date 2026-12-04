package router

import (
	"errors"
	"net/http"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Recovery 替代默认 gin.Recovery()：
//   - 遇到 http.ErrAbortHandler 直接继续 panic 交 net/http.Server 强制断连（响应头已写出后
//     上游断开不得被吞掉而补写 chunked 终结块）；
//   - 其余 panic 经 pkg/logger 记录结构化错误与栈，绝不 dump 请求头（避免 GC46 泄露
//     Cookie: ssr_session 或 Authorization），未写响应时返回标准 500 JSON envelope。
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(rec)
			}
			logger.LFromContext(c.Request.Context()).Error("gateway: panic recovered",
				zap.Any("panic", rec),
				zap.String("method", c.Request.Method),
				zap.String("path", c.FullPath()),
				zap.Stack("stack"),
			)
			if !c.Writer.Written() {
				proxy.AbortWithEnvelope(c, apperr.ErrInternal)
				return
			}
			c.Abort()
		}()
		c.Next()
	}
}
