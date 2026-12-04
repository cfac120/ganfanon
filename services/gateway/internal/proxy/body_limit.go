package proxy

import (
	"bytes"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// MaxBodyBytes 是 GC53 的业务端口请求体上限（1MB）。
const MaxBodyBytes = 1 << 20

// BodyLimit 在 Gin 链内执行，使外层的 HTTP 指标、CORS 与安全头覆盖 413。
// 超限一律 **413 空 body**：无业务 code、不进业务 handler 的响应写出、不写审计。
//
// 已知 Content-Length 可直接判定；chunked / 未知长度在进入业务 handler 前有界预读，
// 避免上游提前响应后才发现越限，导致已提交的响应无法再改写为 413。
// admin 探针 listener 不挂本中间件。
func BodyLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.ContentLength > MaxBodyBytes {
			c.AbortWithStatus(http.StatusRequestEntityTooLarge)
			return
		}
		if c.Request.Body == nil || c.Request.Body == http.NoBody {
			c.Next()
			return
		}
		if c.Request.ContentLength >= 0 {
			c.Next()
			return
		}

		body, err := io.ReadAll(io.LimitReader(c.Request.Body, MaxBodyBytes+1))
		_ = c.Request.Body.Close()
		if err != nil {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		if len(body) > MaxBodyBytes {
			c.AbortWithStatus(http.StatusRequestEntityTooLarge)
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		c.Next()
	}
}
