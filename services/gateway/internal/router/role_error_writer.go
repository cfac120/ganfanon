package router

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/cfac120/ganfanon/services/gateway/internal/webrender"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// FullNavigationRoleErrors 只转换**带 auth.RoleRejected 标记的本层 M5 403**：
// 丢弃捕获的 JSON，以其既有 code/message/trace_id 填 ErrorPageData，保持 403 并渲染错误页。
// M5 放行、下游或业务 403 原样通过；HTMX/JSON 不经过此转换；审计不重复。
func FullNavigationRoleErrors(next gin.HandlerFunc, templates fs.FS) gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := proxy.ResolveRouteCtx(c)
		if !ok || !isFullNavigationHTML(c, route) {
			next(c)
			return
		}
		orig := c.Writer
		cap := &roleErrorWriter{ResponseWriter: orig}
		c.Writer = cap
		defer func() { c.Writer = orig }()
		next(c)
		c.Writer = orig

		if !cap.capturing {
			return // 正常响应已直写
		}
		if !auth.RoleRejected(c) {
			// 下游 / 业务 403：原样回放，不改写。
			orig.WriteHeader(cap.status)
			_, _ = orig.Write(cap.buf.Bytes())
			return
		}
		data := errorDataFromJSON(cap.buf.Bytes())
		pc := webrender.PageContext{
			Request: c.Request, Templates: templates,
			Role: middleware.CtxUserRole(c), UserID: middleware.CtxUserID(c),
			Pattern: route.Pattern, Error: data,
		}
		var htmlBuf bytes.Buffer
		if err := webrender.RenderPage(c.Request.Context(), &htmlBuf, pc); err != nil {
			logger.LFromContext(c.Request.Context()).Error("router: render 403 error page failed, falling back to JSON",
				zap.String("pattern", route.Pattern), zap.Error(err))
			orig.WriteHeader(cap.status)
			_, _ = orig.Write(cap.buf.Bytes())
			return
		}
		// M5 写 403 JSON 时已把共享 Header 的 Content-Type 置为 application/json；
		// 配合 X-Content-Type-Options: nosniff，必须显式覆写为 text/html 浏览器才按 HTML 渲染。
		orig.Header().Set("Content-Type", "text/html; charset=utf-8")
		orig.WriteHeader(http.StatusForbidden)
		_, _ = orig.Write(htmlBuf.Bytes())
	}
}

// roleErrorWriter 只在写出 403 时开始捕获，其余状态直写（不缓冲正常 SSR 页面）。
// Status() 必须如实报告被捕获的状态码：AuditRoles 以 c.Writer.Status()==403 判定本层拒绝。
// gin.ResponseWriter 的其余方法必须显式接管：嵌入接口的方法提升会直接落到 orig，
// 而 gin 的 Flush→WriteHeaderNow 会以默认 200 提交响应头，使 403 回放失效（GR100）。
// Header / Hijack / CloseNotify / Pusher 与响应头提交无关，沿用嵌入接口透传：
// 403 JSON 写入时 gin 设置的 Content-Type 仍需在回放前覆写为 text/html。
type roleErrorWriter struct {
	gin.ResponseWriter
	capturing bool
	status    int
	buf       bytes.Buffer
}

func (w *roleErrorWriter) WriteHeader(code int) {
	if code == http.StatusForbidden {
		w.capturing = true
		w.status = code
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *roleErrorWriter) Status() int {
	if w.capturing {
		return w.status
	}
	return w.ResponseWriter.Status()
}

func (w *roleErrorWriter) Write(b []byte) (int, error) {
	if w.capturing {
		return w.buf.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *roleErrorWriter) WriteString(s string) (int, error) {
	if w.capturing {
		return w.buf.WriteString(s)
	}
	return w.ResponseWriter.WriteString(s)
}

// Flush 在捕获期间截断：ReverseProxy 对 chunked / SSE 响应经
// http.NewResponseController(dst).Flush() 调用本方法，若透传到 orig 会在 403
// 回放前就以 200 写出响应头。非捕获状态直接透传，保持流式语义。
func (w *roleErrorWriter) Flush() {
	if w.capturing {
		return
	}
	w.ResponseWriter.Flush()
}

// WriteHeaderNow 在捕获期间同样不得触达 orig：gin 的 responseWriter 会用它
// 提交默认 200；403 回放由 FullNavigationRoleErrors 用 orig.WriteHeader 完成。
func (w *roleErrorWriter) WriteHeaderNow() {
	if w.capturing {
		return
	}
	w.ResponseWriter.WriteHeaderNow()
}

// Written / Size 在捕获期间以缓冲区状态为准，避免 gin 读到 orig 的 -1/0
// 而误判「响应尚未写出」（Recovery 依此决定是否补写 500）。
func (w *roleErrorWriter) Written() bool {
	if w.capturing {
		return w.buf.Len() > 0
	}
	return w.ResponseWriter.Written()
}

func (w *roleErrorWriter) Size() int {
	if w.capturing {
		return w.buf.Len()
	}
	return w.ResponseWriter.Size()
}

// errorDataFromJSON 把捕获的 403 JSON 信封解为错误页数据；无法解析时回落通用 403 文案。
func errorDataFromJSON(raw []byte) *webrender.ErrorPageData {
	var env apperr.ErrorResponse
	if json.Unmarshal(raw, &env) != nil || env.Code == 0 {
		return &webrender.ErrorPageData{Code: apperr.ErrForbidden.Code, Message: apperr.ErrForbidden.Message}
	}
	return &webrender.ErrorPageData{Code: env.Code, Message: env.Message, TraceID: env.TraceID}
}
