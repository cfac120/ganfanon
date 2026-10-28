package handler

import (
	"context"
	"net/http"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/gin-gonic/gin"
)

// deadLetterSvc 窄接口：OpsHandler 消费 DeadLetterService 的方法子集。
type deadLetterSvc interface {
	List(ctx context.Context, page, pageSize int) (*service.DeadLetterListResponse, error)
	Replay(ctx context.Context, id, operatorID string) error
}

// OpsHandler「待人工处理」运维端点（OR20 ④ / §9.1 L997-998：本服务死信列表 +
// 人工重放；user-svc 为纯发布方，仅覆盖发布侧 outbox_dead_letter）。
type OpsHandler struct {
	deadLetterSvc deadLetterSvc
}

// NewOpsHandler 构造 OpsHandler。
func NewOpsHandler(deadLetterSvc deadLetterSvc) *OpsHandler {
	return &OpsHandler{deadLetterSvc: deadLetterSvc}
}

// deadLetterListQuery 死信列表查询参数（GC23 分页）。
type deadLetterListQuery struct {
	middleware.PagingQuery
}

// DeadLetterList GET /api/v1/admin/ops/:service/dead-letters（OR20 ④）。
// {service} 白名单消歧（§九 通用约定 ⑥）：user-svc 侧仅受理 service=user-svc。
func (h *OpsHandler) DeadLetterList(c *gin.Context) {
	if c.Param("service") != "user-svc" {
		respondError(c, apperr.ErrInvalidParam.WithMessage("unknown service"))
		return
	}
	var req deadLetterListQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid pagination parameters"))
		return
	}
	resp, err := h.deadLetterSvc.List(c.Request.Context(), req.Page, req.PageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// DeadLetterReplay POST /api/v1/admin/ops/:service/dead-letters/:id/replay
// （OR20 ④：发布侧以原 original_id 重插 outbox、由 Worker 正常投递；复用原
// event_id 保证幂等）。成功 200、响应体 {replayed: true, id, source}。
func (h *OpsHandler) DeadLetterReplay(c *gin.Context) {
	if c.Param("service") != "user-svc" {
		respondError(c, apperr.ErrInvalidParam.WithMessage("unknown service"))
		return
	}
	id := c.Param("id")
	if err := h.deadLetterSvc.Replay(c.Request.Context(), id, middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"replayed": true, "id": id, "source": "publish"})
}
