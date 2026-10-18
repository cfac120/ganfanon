package apperr

import (
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// grpcCodeToAppError 是 gRPC code → AppError 哨兵映射的单一事实来源。
// GRPCCodeToHTTP 与 FromGRPCErrorWithFallback 共用此表，HTTP 状态口径同源、不会漂移。
var grpcCodeToAppError = map[codes.Code]AppError{
	codes.InvalidArgument:    ErrInvalidParam,
	codes.NotFound:           ErrNotFound,
	codes.PermissionDenied:   ErrForbidden,
	codes.Unauthenticated:    ErrUnauthorized,
	codes.ResourceExhausted:  ErrRateLimitExceeded,
	codes.FailedPrecondition: ErrFailedPrecondition,
	codes.Aborted:            ErrFailedPrecondition,
	codes.Internal:           ErrInternal,
	codes.Unavailable:        ErrServiceUnavailable,
	codes.DeadlineExceeded:   ErrStatusGatewayTimeout,
}

// grpcCodeToHTTPDirect 承载「已登记但无 AppError 哨兵」的 code → HTTP 直接映射。
// 这些 code 不产出业务错误码（HTTP 状态由 GRPCCodeToHTTP 直返），也**不计入兜底**——
// 它们已登记，不是漏配，不应触发 WARN 审计。
// codes.OK 不纳入任何映射：本组接口只在错误路径调用。
var grpcCodeToHTTPDirect = map[codes.Code]int{
	codes.Unimplemented: http.StatusNotImplemented,
}

// GRPCCodeToHTTP 将 gRPC status code 映射为对应的 HTTP 状态码。
// 有哨兵的 code 直接取哨兵的 HTTPStatus（与 FromGRPCErrorWithFallback 同源），
// 其次取 grpcCodeToHTTPDirect 的直返状态（Unimplemented→501），未匹配的 code 默认返回 500。
func GRPCCodeToHTTP(code codes.Code) int {
	if e, ok := grpcCodeToAppError[code]; ok {
		return e.HTTPStatus
	}
	if httpStatus, ok := grpcCodeToHTTPDirect[code]; ok {
		return httpStatus
	}
	return http.StatusInternalServerError
}

// FromGRPCErrorWithFallback 将 gRPC status error 映射为对应的 AppError，并报告是否发生
// 兜底：未映射的 code（Unknown / AlreadyExists / Canceled 等）与非 gRPC 错误一律落
// ErrInternal 且 fellBack=true。
//
//   - 返回值为哨兵副本：调用方修改返回值的 Message 不影响全局哨兵
//   - 原始 gRPC 消息不进响应体（防内部细节泄露），详情留给日志
//   - err 为 nil 时返回 (nil, false)；fellBack=true 时调用方须在响应边界输出 WARN 审计
//   - 已登记但无哨兵的 code（见 grpcCodeToHTTPDirect，如 Unimplemented）返回 fellBack=false：
//     其 HTTP 状态走 GRPCCodeToHTTP 直返 501，不经本函数的 AppError 承载
func FromGRPCErrorWithFallback(err error) (appErr *AppError, fellBack bool) {
	if err == nil {
		return nil, false
	}
	code := status.Code(err)
	if e, ok := grpcCodeToAppError[code]; ok {
		// 取 map 值局部副本的地址是有意取舍：直接返回表内指针会让调用方拿到指向包级映射
		// 元素的指针（改写即污染全进程，等同于禁止的 &apperr.ErrX）。代价是每次映射一次
		// 逃逸分配——本函数只在 gRPC 出站的错误路径调用，收益不足以换取 API 变更。
		return &e, false
	}
	if _, ok := grpcCodeToHTTPDirect[code]; ok {
		e := ErrInternal
		return &e, false
	}
	e := ErrInternal
	return &e, true
}

// FromGRPCErrorNoFallback 是 FromGRPCErrorWithFallback 的便捷包装，忽略 fellBack。
// 需要在兜底时输出 WARN 审计的调用方必须改用 FromGRPCErrorWithFallback。
func FromGRPCErrorNoFallback(err error) *AppError {
	appErr, _ := FromGRPCErrorWithFallback(err)
	return appErr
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
