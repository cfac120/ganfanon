// Package apperr 提供统一错误码定义及 REST/gRPC 错误映射。
package apperr

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/trace"
)

type AppError struct {
	Code       int
	Message    string
	HTTPStatus int
}

type ErrorResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id"`
}

// Client errors (40xxx).
var (
	ErrInvalidParam = &AppError{
		Code:       40001,
		Message:    "invalid param",
		HTTPStatus: 400,
	}
	ErrUnauthorized = &AppError{
		Code:       40100,
		Message:    "unauthorized",
		HTTPStatus: 401,
	}
	ErrForbidden = &AppError{
		Code:       40300,
		Message:    "forbidden",
		HTTPStatus: 403,
	}
	ErrNotFound = &AppError{
		Code:       40400,
		Message:    "not found",
		HTTPStatus: 404,
	}
	ErrConflict = &AppError{
		Code:       40900,
		Message:    "conflict",
		HTTPStatus: 409,
	}
)

// Server errors (50xxx).
var (
	ErrInternal = &AppError{
		Code:       50000,
		Message:    "internal error",
		HTTPStatus: 500,
	}
	ErrServiceUnavailable = &AppError{
		Code:       50300,
		Message:    "service unavailable",
		HTTPStatus: 503,
	}
)

func (e *AppError) Error() string {
	return fmt.Sprintf("[%d] %s", e.Code, e.Message)
}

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
	case 400, 401, 403, 404, 409, 500, 503:
		return h
	default:
		return 500
	}
}

func NewErrorResponse(appErr *AppError, traceID string) *ErrorResponse {
	if appErr == nil {
		appErr = ErrInternal
	}
	return &ErrorResponse{Code: appErr.Code, Message: appErr.Message, TraceID: traceID}
}

func TraceIDFromCtx(ctx context.Context) string {
	spanCtx := trace.SpanContextFromContext(ctx)
	if !spanCtx.HasTraceID() {
		return ""
	}
	return spanCtx.TraceID().String()
}
