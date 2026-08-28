package apperr

import (
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// grpcCodeToAppError 是 gRPC code → AppError 哨兵映射的单一事实来源。
// GRPCCodeToHTTP 与 FromGRPCError 共用此表，HTTP 状态口径结构上一致、不可能漂移。
// 未列出的 code 无哨兵：FromGRPCError 回退 ErrInternal，
// GRPCCodeToHTTP 对其中个别 code 另有独立映射（Canceled→499 等）。
var grpcCodeToAppError = map[codes.Code]*AppError{
	codes.InvalidArgument:   ErrInvalidParam,
	codes.NotFound:          ErrNotFound,
	codes.AlreadyExists:     ErrConflict,
	codes.PermissionDenied:  ErrForbidden,
	codes.Unauthenticated:   ErrUnauthorized,
	codes.ResourceExhausted: ErrRateLimitExceeded,
	codes.Unavailable:       ErrServiceUnavailable,
	codes.DeadlineExceeded:  ErrStatusGatewayTimeout,
}

// GRPCCodeToHTTP 将 gRPC status code 映射为对应的 HTTP 状态码。
// 有哨兵的 code 直接取哨兵的 HTTPStatus（与 FromGRPCError 同源），
// 其余按独立映射，未匹配的 code 默认返回 500。
func GRPCCodeToHTTP(code codes.Code) int {
	if e, ok := grpcCodeToAppError[code]; ok {
		return e.HTTPStatus
	}
	switch code {
	case codes.Canceled:
		return 499
	case codes.FailedPrecondition:
		return http.StatusPreconditionFailed
	case codes.Aborted:
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

// FromGRPCError 将 gRPC status error 映射为对应的 AppError 哨兵，供提供 REST 的
// 服务在响应边界（handler 层）统一翻译出站 gRPC 调用错误。
//
//   - 返回值为哨兵本身（非副本）：业务错误码/HTTP 状态稳定，测试以 assert.Same 守护
//   - 原始 gRPC 消息不进响应体（防内部细节泄露），详情留给日志
//   - err 为 nil 时返回 nil；非 gRPC 错误与未映射 code 一律回退 ErrInternal
//   - 与 GRPCCodeToHTTP 共用 grpcCodeToAppError 表，HTTP 状态口径结构上一致
func FromGRPCError(err error) *AppError {
	if err == nil {
		return nil
	}
	if e, ok := grpcCodeToAppError[status.Code(err)]; ok {
		return e
	}
	return ErrInternal
}

// IsTransient reports whether err represents a transient gRPC error that
// can be retried or should count toward circuit-breaker state.
func IsTransient(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted:
		return true
	default:
		return false
	}
}
