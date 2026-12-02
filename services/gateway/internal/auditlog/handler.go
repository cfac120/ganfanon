package auditlog

import (
	"context"
	"net/http"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/gin-gonic/gin"
)

const ctxKeyPage = "gateway_audit_page"

// Handler 支持三种 PageMode 的审计查询入口。
// Gate / MarkPassed 由 NewHandler 预建，cmd 应在 Query 之前挂载它们（GW16①）；
// Query 内另有兜底门禁，即便未挂载也保证非 SA 零 ES 调用。
type Handler struct {
	service         *Service
	upstreamTimeout time.Duration
	Gate            gin.HandlerFunc
	MarkPassed      gin.HandlerFunc
}

// NewHandler 由 Service 与 UPSTREAM_TIMEOUT 构造。SA 门禁复用 auth.AuditRoles
// （M5 + 本层拒绝审计单点实现），不另写角色表、不另写第二份审计。
func NewHandler(service *Service, upstreamTimeout time.Duration) *Handler {
	gate, markPassed := auth.AuditRoles(jwtx.RoleSeniorAdmin)
	return &Handler{service: service, upstreamTimeout: upstreamTimeout, Gate: gate, MarkPassed: markPassed}
}

// CtxPage 取 Handler 为 HTML 表示准备好的查询结果，供本地渲染器消费。
func CtxPage(c *gin.Context) (Page, bool) {
	v, ok := c.Get(ctxKeyPage)
	if !ok {
		return Page{}, false
	}
	p, ok := v.(Page)
	return p, ok
}

// Query 执行查询并按 pageMode 分流：JSON 直接写信封；Full / Partial 把 Page
// 交给上下文并 c.Next()，由组件 07 的渲染器产出 HTML（本包不 import webrender）。
func (h *Handler) Query(c *gin.Context, pageMode PageMode) {
	// 兜底门禁：正常链上 Gate 已挂载并放行，此处只对「未挂载且角色不符」生效。
	// M5 拒绝路径不 c.Next()，故不会提前触发下游渲染器。
	if middleware.CtxUserRole(c) != jwtx.RoleSeniorAdmin {
		h.Gate(c)
		return
	}

	q, appErr := ParseQuery(c)
	if appErr != nil {
		abortEnvelope(c, appErr)
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), h.upstreamTimeout)
	defer cancel()
	ctx = auth.WithActor(ctx, middleware.CtxUserID(c))

	page, appErr := h.service.Query(ctx, q)
	if appErr != nil {
		abortEnvelope(c, appErr)
		return
	}

	if pageMode == PageModeJSON {
		c.JSON(http.StatusOK, page)
		return
	}
	c.Set(ctxKeyPage, page)
	c.Next()
}

// abortEnvelope 是错误响应唯一出口（E5 / E12）。
func abortEnvelope(c *gin.Context, e *apperr.AppError) {
	resp := apperr.NewErrorResponse(e, apperr.TraceIDFromCtx(c.Request.Context()))
	c.AbortWithStatusJSON(apperr.HTTPStatus(resp.Code), resp)
}
