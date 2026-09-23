package handler

import (
	"errors"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/gin-gonic/gin"
)

// respondError 统一 FW10 错误响应（§13.2）：{"code","message","trace_id"}。
// errors.As 提取 *AppError（service 层哨兵或 WithMessage 副本），非 AppError 回退 500。
// 各 handler 方法错误路径一律走此辅助，禁止手写三连。
func respondError(c *gin.Context, err error) {
	appErr := apperr.ErrInternal
	var ae *apperr.AppError
	if errors.As(err, &ae) && ae != nil {
		appErr = *ae
	}
	c.JSON(appErr.HTTPStatus, apperr.NewErrorResponse(appErr, apperr.TraceIDFromCtx(c.Request.Context())))
}
