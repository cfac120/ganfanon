package handler

import (
	"errors"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/gin-gonic/gin"
)

// errMustChangePassword U6 服务端强制拦截的 409 错误（E10 ⑨ 契约文案）：
// must_change_password=1 的用户调用白名单外端点一律返回本错误。
var errMustChangePassword = apperr.ErrFailedPrecondition.WithMessage("please change your initial password first")

// respondError 统一 FW10 错误响应（§13.2）：{"code","message","trace_id"}。
// errors.As 提取 *AppError（service 层哨兵或 WithMessage 副本），非 AppError 回退 500。
// 各 handler 方法错误路径一律走此辅助，禁止手写三连。
func respondError(c *gin.Context, err error) {
	appErr := apperr.ErrInternal
	var ae *apperr.AppError
	if errors.As(err, &ae) && ae != nil {
		appErr = *ae
	}
	// E5：构造器收指针并对 nil 兜底；此处仍先按 ErrInternal 归一，是双保险（构造器兜底
	// 覆盖 ae 为 nil 的情况，本地兜底覆盖「err 非 AppError」的情况——两者语义不同）。
	c.JSON(appErr.HTTPStatus, apperr.NewErrorResponse(&appErr, apperr.TraceIDFromCtx(c.Request.Context())))
}
