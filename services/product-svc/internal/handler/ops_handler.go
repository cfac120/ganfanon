package handler

import (
	"net/http"

	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
)

// listDeadLetters GET /api/v1/admin/ops/{service}/dead-letters（SA；OR20 ④ 响应字段）。
func listDeadLetters(c *gin.Context, svc CouponService) {
	var q middleware.PagingQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.ListDeadLetters(c.Request.Context(), q.Page, q.PageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// replayDeadLetter POST /api/v1/admin/ops/{service}/dead-letters/{id}/replay（SA；
// 复用原 event_id 幂等重放，响应 {replayed, id, source}）。
func replayDeadLetter(c *gin.Context, svc CouponService) {
	if err := svc.ReplayDeadLetter(c.Request.Context(), middleware.CtxUserID(c), c.Param("id")); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{
		"replayed": true,
		"id":       c.Param("id"),
		"source":   "consume",
	})
}
