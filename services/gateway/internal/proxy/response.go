package proxy

import (
	"context"
	"errors"
	"io"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// L18 gateway 组登记的反代异常审计 action（GW16③）。
const (
	ActionProxyUpstreamError = "proxy_upstream_error"
	ResultFailed             = logger.ResultFailed
	auditResourceNone        = logger.AuditResourceNone
	auditUserAnonymous       = logger.AuditUserAnonymous
)

// AbortWithEnvelope 是 gateway 本地错误响应的出口（E5 / E12），proxy 与组合根 internal/router 共用：
// 一律经 apperr.NewErrorResponse 构造 {code,message,trace_id}，禁 gin.H / map 手拼。
// 唯二例外（不走本函数）：GC53 的 413 空 body、GW2④ 响应头已写出后的截断。
func AbortWithEnvelope(c *gin.Context, e apperr.AppError) {
	// 取值参数即副本，&e 指向局部而非包级哨兵（apperr 禁取全局哨兵地址）。
	resp := apperr.NewErrorResponse(&e, apperr.TraceIDFromCtx(c.Request.Context()))
	c.AbortWithStatusJSON(apperr.HTTPStatus(resp.Code), resp)
}

// auditUpstreamError 写一条反代异常审计：resource 恒 "-"，user_id 已认证取 UUID、
// 未认证取 "-"。GC46：不写 Authorization / cookie / token / 上游 URL 凭据。
func auditUpstreamError(c *gin.Context, cause error) {
	userID := c.GetString(ctxKeyUserID)
	if userID == "" {
		userID = auditUserAnonymous
	}
	logger.LFromContext(c.Request.Context()).Warn("proxy: upstream request failed", zap.Error(cause))
	logger.AuditFailure(logger.LFromContext(c.Request.Context()),
		userID, ActionProxyUpstreamError, auditResourceNone, ResultFailed)
}

// committedResponseWriter 精确记录响应是否已提交（状态行/头已写出）。
// GW2④ 的「已写头后断开只能截断、不能再写 envelope」判据必须来自实际写入动作，
// 不能靠 gin 的 Written()（其 size 在 WriteHeaderNow 才落，反代路径下会滞后）。
type committedResponseWriter struct {
	gin.ResponseWriter
	committed bool
}

func (w *committedResponseWriter) WriteHeader(code int) {
	w.committed = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *committedResponseWriter) Write(b []byte) (int, error) {
	w.committed = true
	return w.ResponseWriter.Write(b)
}

func (w *committedResponseWriter) WriteString(s string) (int, error) {
	w.committed = true
	return w.ResponseWriter.WriteString(s)
}

func (w *committedResponseWriter) Flush() {
	w.committed = true
	w.ResponseWriter.Flush()
}

// 编译期确认包装器仍满足 gin.ResponseWriter（含 Hijack / CloseNotify 等）。
var _ gin.ResponseWriter = (*committedResponseWriter)(nil)

// upstreamBody 在流式转发面上记录上游 body 读取错误，供 GW2④ / GW16③ 审计。
// 只做错误记录，不缓冲、不改写字节；io.EOF 是正常结束，不算故障。
type upstreamBody struct {
	io.ReadCloser
	c     *gin.Context
	state *proxyState
}

func (b *upstreamBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && !b.state.audited && !b.state.canceled {
		if errors.Is(err, context.Canceled) || errors.Is(b.c.Request.Context().Err(), context.Canceled) {
			b.state.canceled = true
		} else {
			b.state.audited = true
			auditUpstreamError(b.c, err)
		}
	}
	return n, err
}

// ctxKeyUserID 是 pkg/middleware 身份键的本包别名，保持本包稳定同时
// 不复制同值常量（CLAUDE.md 服务模板硬规则）。
const ctxKeyUserID = middleware.CtxKeyUserID
