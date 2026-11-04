package handler

import (
	"errors"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/gin-gonic/gin"
)

// respondError 统一错误响应（E5 / E12）：{"code","message","trace_id"}，
// errors.As 提取 *AppError，非 AppError 回退 500；禁止 gin.H / map 字面量手拼。
func respondError(c *gin.Context, err error) {
	appErr := apperr.ErrInternal
	var ae *apperr.AppError
	if errors.As(err, &ae) && ae != nil {
		appErr = *ae
	} else if e, ok := err.(apperr.AppError); ok {
		appErr = e // 值哨兵（如 apperr.ErrNotFound）：errors.As 只认指针，此处补值形态
	}
	c.JSON(appErr.HTTPStatus, apperr.NewErrorResponse(&appErr, apperr.TraceIDFromCtx(c.Request.Context())))
}

// errInvalidParam 把 binding 错误统一为 ErrInvalidParam（*AppError 指针——
// respondError 的 errors.As 只认 *AppError，值哨兵会落 500）。
// 注：本包**不得**提供 map / gin.H 形式的错误体构造器——E12 要求任何 REST 错误响应
// 均经 apperr.NewErrorResponse 构造，否则 E5 结构变更时会漏改分支、口径分叉。
func errInvalidParam(err error) error { return apperr.ErrInvalidParam.WithMessage("invalid parameter") }

// u8toU32Ptr *uint8 → *uint32（quality_standard presence 语义的入参口径转换）。
func u8toU32Ptr(p *uint8) *uint32 {
	if p == nil {
		return nil
	}
	v := uint32(*p)
	return &v
}
