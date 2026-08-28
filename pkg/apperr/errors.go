// Package apperr 提供统一错误码定义及 REST/gRPC 错误映射。
package apperr

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/trace"
)

// AppError 统一业务错误类型，包含业务错误码、错误消息及对应的 HTTP 状态码。
type AppError struct {
	Code       int
	Message    string
	HTTPStatus int
}

// ErrorResponse REST API 统一错误响应体，包含业务错误码、错误消息及分布式追踪 trace_id。
type ErrorResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id"`
}

// 客户端错误 (40xxx) —— 由客户端请求问题导致的错误。
var (
	// ErrInvalidParam 请求参数无效 (40001)。
	ErrInvalidParam = &AppError{
		Code:       40001,
		Message:    "invalid param",
		HTTPStatus: 400,
	}
	// ErrUnauthorized 用户未认证或认证已过期 (40100)。
	ErrUnauthorized = &AppError{
		Code:       40100,
		Message:    "unauthorized",
		HTTPStatus: 401,
	}
	// ErrForbidden 用户已认证但无权限访问目标资源 (40300)。
	ErrForbidden = &AppError{
		Code:       40300,
		Message:    "forbidden",
		HTTPStatus: 403,
	}
	// ErrNotFound 目标资源不存在 (40400)。
	ErrNotFound = &AppError{
		Code:       40400,
		Message:    "not found",
		HTTPStatus: 404,
	}
	// ErrConflict 资源冲突，如重复创建或乐观锁版本不匹配 (40900)。
	ErrConflict = &AppError{
		Code:       40900,
		Message:    "conflict",
		HTTPStatus: 409,
	}
	// ErrRateLimitExceeded 请求过快,超出限流速率 (42900)
	ErrRateLimitExceeded = &AppError{
		Code:       42900,
		Message:    "rate limit exceeded",
		HTTPStatus: 429,
	}
)

// 服务端错误 (50xxx) —— 由服务端内部问题导致的错误。
var (
	// ErrInternal 服务端内部未知错误 (50000)。
	ErrInternal = &AppError{
		Code:       50000,
		Message:    "internal error",
		HTTPStatus: 500,
	}
	// ErrServiceUnavailable 服务暂时不可用，通常由上游依赖故障或限流引起 (50300)。
	ErrServiceUnavailable = &AppError{
		Code:       50300,
		Message:    "service unavailable",
		HTTPStatus: 503,
	}
	ErrStatusGatewayTimeout = &AppError{
		Code:       50400,
		Message:    "service gateway timeout",
		HTTPStatus: 504,
	}
)

// Error 实现 error 接口，返回 "[错误码] 错误消息" 格式的字符串。
func (e *AppError) Error() string {
	return fmt.Sprintf("[%d] %s", e.Code, e.Message)
}

// WithMessage 返回一个新的 AppError，其 Message 字段替换为 msg。
// 若 msg 为空字符串则保留原 Message。返回值为副本，不修改原 AppError。
func (e *AppError) WithMessage(msg string) *AppError {
	newError := *e
	if msg != "" {
		newError.Message = msg
	}
	return &newError
}

// HTTPStatus maps an internal error code to its corresponding HTTP status code.
// The mapping uses integer division by 100; unknown segments default to 500.
func HTTPStatus(code int) int {
	switch h := code / 100; h {
	case 400, 401, 403, 404, 409, 429, 500, 503, 504:
		return h
	default:
		return 500
	}
}

// NewErrorResponse 根据 AppError 创建 ErrorResponse，若 appErr 为 nil 则回退到 ErrInternal。
func NewErrorResponse(appErr *AppError, traceID string) *ErrorResponse {
	if appErr == nil {
		appErr = ErrInternal
	}
	return &ErrorResponse{Code: appErr.Code, Message: appErr.Message, TraceID: traceID}
}

// TraceIDFromCtx 从 context 中提取 OpenTelemetry trace_id，若无则返回空字符串。
func TraceIDFromCtx(ctx context.Context) string {
	spanCtx := trace.SpanContextFromContext(ctx)
	if !spanCtx.HasTraceID() {
		return ""
	}
	return spanCtx.TraceID().String()
}
