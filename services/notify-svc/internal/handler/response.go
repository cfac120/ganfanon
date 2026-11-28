package handler

import (
	"errors"
	"net/http"
	"reflect"

	"github.com/gin-gonic/gin"

	"github.com/cfac120/ganfanon/pkg/apperr"
)

// cursorEnvelope 是四个游标端点共用的响应信封（§九 通用约定 ②）：
// 数组键统一 items，next_cursor 缺省不出现。messages[] 仅属 WS catchup_messages 帧。
type cursorEnvelope struct {
	Items      any    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// errInvalidParam 取 400 哨兵的局部副本（不得返回指向包级哨兵的指针）。
func errInvalidParam() *apperr.AppError {
	e := apperr.ErrInvalidParam
	return &e
}

func respondOK(c *gin.Context, v any) { c.JSON(http.StatusOK, v) }

func respondNoContent(c *gin.Context) {
	c.Status(http.StatusNoContent)
	c.Writer.WriteHeaderNow() // 立即落 header：204 无体，不依赖后续 flush
}

func respondCursor(c *gin.Context, items any, next string) {
	respondOK(c, cursorEnvelope{Items: nonNilSlice(items), NextCursor: next})
}

// nonNilSlice 保证 items 序列化为 [] 而非 null（前端一律按数组遍历）。
func nonNilSlice(items any) any {
	if items == nil {
		return []any{}
	}
	v := reflect.ValueOf(items)
	if v.Kind() == reflect.Slice && v.IsNil() {
		return []any{}
	}
	return items
}

// respondError 是 REST 与 WS 握手错误的唯一出口（E12）：
// 一律经 apperr.NewErrorResponse 构造，禁 gin.H / map 字面量手拼。
// 非 AppError 一律兜底 ErrInternal，且不得把内部错误细节写进 message。
func respondError(c *gin.Context, err error) {
	ae := toAppError(err)
	traceID := ""
	if c.Request != nil {
		traceID = apperr.TraceIDFromCtx(c.Request.Context())
	}
	c.AbortWithStatusJSON(ae.HTTPStatus, apperr.NewErrorResponse(ae, traceID))
}

// toAppError 取 *AppError / 值 AppError，其余兜底 500（取局部副本，不污染包级哨兵）。
func toAppError(err error) *apperr.AppError {
	var ptr *apperr.AppError
	if errors.As(err, &ptr) && ptr != nil {
		return ptr
	}
	var val apperr.AppError
	if errors.As(err, &val) {
		return &val
	}
	e := apperr.ErrInternal
	return &e
}
