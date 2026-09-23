// Package apperr 提供统一错误码定义及 REST/gRPC 错误映射。
package apperr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"go.opentelemetry.io/otel/trace"
)

// AppError 统一业务错误类型，包含业务错误码、错误消息及对应的 HTTP 状态码。
//
// 三个方法一律值接收者：AppError 值本身即实现 error，无需对包级哨兵取地址（&apperr.ErrX）
// 才能得到 error——取地址会让调用方拿到指向全局可变变量的指针，就地改写即污染全进程哨兵。
type AppError struct {
	Code       int
	Message    string
	HTTPStatus int
}

// ErrorResponse REST API 统一错误响应体，包含业务错误码、错误消息及分布式追踪 trace_id。
//
// Details 为可选结构化明细（如 CR2 ② 下单只读校验失败回带的逐行差异 items[]），
// 无明细时经 omitempty 省略，对外保持 {"code","message","trace_id"} 三字段形态（E5 / FE7）。
// 类型是预序列化的 JSON 原始字节而非任意 Go 值：响应体作为一个整体走 json.Marshal，
// Details 若直接承载任意值，一旦该值不可序列化，整包序列化会连带吞掉 trace_id，
// 破坏 E5 / FE7 的三字段必达。写入只能经 NewErrorResponseWithDetails（E12 唯一出口）。
type ErrorResponse struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	TraceID string          `json:"trace_id"`
	Details json.RawMessage `json:"details,omitempty"`
}

// 客户端错误 (4xxxx) —— 由客户端请求问题导致的错误。
// 哨兵为值类型：赋值 / 传参即副本，误改不影响全局哨兵（E10 message 契约）。
var (
	// ErrInvalidParam 请求参数无效 (40001)。
	ErrInvalidParam = AppError{Code: 40001, Message: "invalid param", HTTPStatus: 400}
	// ErrPriceMismatch 下单价格复核失败 (40002)——客户端快照价与服务端实时价不一致，
	// 响应须回带最新价（CR2 / FE14 / OR16「不落库、不消耗幂等键」的判据即本码）。
	// 4xxxx 段中唯一 HTTP 409（E4）。
	ErrPriceMismatch = AppError{Code: 40002, Message: "price mismatch", HTTPStatus: 409}
	// ErrMoqNotMet 下单逐行 qty ≥ moq 不满足 (40003，CR2)。
	ErrMoqNotMet = AppError{Code: 40003, Message: "moq not met", HTTPStatus: 400}
	// ErrCouponInvalid 券核验不通过 (40004，CR2)。
	ErrCouponInvalid = AppError{Code: 40004, Message: "coupon invalid", HTTPStatus: 400}
	// ErrUnauthorized 用户未认证或认证已过期 (40100)。
	ErrUnauthorized = AppError{Code: 40100, Message: "unauthorized", HTTPStatus: 401}
	// ErrForbidden 用户已认证但无权限访问目标资源 (40300)。
	ErrForbidden = AppError{Code: 40300, Message: "forbidden", HTTPStatus: 403}
	// ErrNotFound 目标资源不存在 (40400)。
	ErrNotFound = AppError{Code: 40400, Message: "not found", HTTPStatus: 404}
	// ErrFailedPrecondition 状态机非法迁移或状态前置不满足 (40900，GC2)。
	ErrFailedPrecondition = AppError{Code: 40900, Message: "failed precondition", HTTPStatus: 409}
	// ErrRateLimitExceeded 请求过快，超出限流速率 (42900)。
	ErrRateLimitExceeded = AppError{Code: 42900, Message: "rate limit exceeded", HTTPStatus: 429}
)

// 服务端错误 (5xxxx) —— 由服务端内部问题导致的错误。
var (
	// ErrInternal 服务端内部未知错误 (50000)。
	ErrInternal = AppError{Code: 50000, Message: "internal error", HTTPStatus: 500}
	// ErrUpstreamUnavailable 上游反代失败 (50200)——仅 gateway 反代层产生（GW2），
	// 不参与 gRPC 映射（E3）。
	ErrUpstreamUnavailable = AppError{Code: 50200, Message: "upstream unavailable", HTTPStatus: 502}
	// ErrServiceUnavailable 服务暂时不可用，通常由上游依赖故障或限流引起 (50300)。
	ErrServiceUnavailable = AppError{Code: 50300, Message: "service unavailable", HTTPStatus: 503}
	// ErrStatusGatewayTimeout 服务端处理超时 (50400)。
	ErrStatusGatewayTimeout = AppError{Code: 50400, Message: "service gateway timeout", HTTPStatus: 504}
)

// registeredErrors 是 E2 / E3 登记的全部哨兵清单，HTTPStatus 的唯一取值来源。
// 元素取值自哨兵变量本身，故哨兵的 HTTPStatus 字段与 HTTPStatus() 结构上不可能漂移。
var registeredErrors = []AppError{
	ErrInvalidParam,
	ErrPriceMismatch,
	ErrMoqNotMet,
	ErrCouponInvalid,
	ErrUnauthorized,
	ErrForbidden,
	ErrNotFound,
	ErrFailedPrecondition,
	ErrRateLimitExceeded,
	ErrInternal,
	ErrUpstreamUnavailable,
	ErrServiceUnavailable,
	ErrStatusGatewayTimeout,
}

// Error 实现 error 接口，返回 "[错误码] 错误消息" 格式的字符串。
// 值接收者：AppError 值与 *AppError 都满足 error，调用方无需对哨兵取地址即可当 error 使用。
func (e AppError) Error() string {
	return fmt.Sprintf("[%d] %s", e.Code, e.Message)
}

// Is 让 errors.Is 按业务码判定同类错误：FromGRPCErrorWithFallback / NoFallback 每次返回
// 哨兵副本（指针不相等），原始 gRPC error 链亦未被包装进来，缺此方法时 errors.Is 恒为 false。
// target 为 AppError 或 *AppError 时按 Code 相等判定——业务码全局唯一，同码即同类；
// WithMessage 只替换文案，不改变归属。nil *AppError 作为 target 时返回 false。
func (e AppError) Is(target error) bool {
	switch t := target.(type) {
	case AppError:
		return e.Code == t.Code
	case *AppError:
		return t != nil && e.Code == t.Code
	default:
		return false
	}
}

// WithMessage 返回一个新的 AppError，其 Message 字段替换为 msg。
// 若 msg 为空字符串则保留原 Message。返回值为副本，不修改原 AppError。
// 值接收者：对哨兵调用不会牵出指向全局变量的指针。
func (e AppError) WithMessage(msg string) *AppError {
	if msg != "" {
		e.Message = msg
	}
	return &e
}

// codeToHTTP 由 registeredErrors 在包初始化时一次性构建，避免每个错误响应都线性扫描哨兵清单。
// Go 按依赖顺序初始化包级变量，故此处读到的一定是已填充完毕的 registeredErrors。
var codeToHTTP = buildCodeToHTTP()

func buildCodeToHTTP() map[int]int {
	m := make(map[int]int, len(registeredErrors))
	for _, e := range registeredErrors {
		m[e.Code] = e.HTTPStatus
	}
	return m
}

// HTTPStatus 将业务错误码映射为对应的 HTTP 状态码。
// 取值按 E4：先在已登记哨兵中精确命中该码并返回其 HTTPStatus 字段
// （ErrPriceMismatch=40002 因此天然为 409，无需特例分支），未登记的 4xxxx→400、其余→500。
func HTTPStatus(code int) int {
	if httpStatus, ok := codeToHTTP[code]; ok {
		return httpStatus
	}
	if code >= 40000 && code <= 49999 {
		return 400
	}
	return 500
}

// NewErrorResponse 根据 AppError 创建 ErrorResponse。
// 值参数（GR103）：传参即副本，构造器只读字段、不保留指针，调用方无从向包级哨兵
// 传递可变指针；nil 兜底（ErrInternal）由调用方在取值前自行处理（FromGRPCError*
// 返回 nil 仅当入参 err 为 nil）。
func NewErrorResponse(appErr AppError, traceID string) *ErrorResponse {
	return &ErrorResponse{Code: appErr.Code, Message: appErr.Message, TraceID: traceID}
}

// NewErrorResponseWithDetails 是携带结构化明细的响应构造出口（E5 / E12 / CR2 ②）。
//
// details 在出口内先被序列化，再以 JSON 原始字节落进 Details 字段：
//   - 响应体作为一个整体走 json.Marshal，若 Details 直接承载任意 Go 值，遇到不可序列化的值
//     （func / chan 等）会整包失败，连 code / message / trace_id 一起丢失，
//     破坏 E5 / FE7 的三字段必达；预序列化后 Details 只可能是合法 JSON，整包不会再失败。
//   - 明细的具体结构由调用方定义并拥有（CR2 ② 的逐行差异行），pkg/apperr 不引入领域类型，
//     避免共享包反向依赖业务一侧（GC25）。
//   - details 为 nil 或序列化失败时降级为「无明细」响应，三字段照常输出：明细属参考信息，
//     错误码与文案才是判据；pkg/apperr 不依赖 pkg/logger、自身不落日志（§2.3）。
func NewErrorResponseWithDetails(appErr AppError, traceID string, details any) *ErrorResponse {
	resp := NewErrorResponse(appErr, traceID)
	if details == nil {
		return resp
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return resp
	}
	// typed-nil 切片 / 指针序列化为 "null"（4 字节），omitempty 只看长度不会省略，
	// 会以 "details":null 破坏 E5 / FE7 的三字段形态——与无明细归一（GR100）。
	if bytes.Equal(raw, []byte("null")) {
		return resp
	}
	resp.Details = raw
	return resp
}

// TraceIDFromCtx 从 context 中提取 OpenTelemetry trace_id，若无则返回空字符串。
// 判据与 pkg/logger 的 L12 / pkg/otelx 的 OT5 同源：以 span context 是否携带 trace_id 为准。
func TraceIDFromCtx(ctx context.Context) string {
	spanCtx := trace.SpanContextFromContext(ctx)
	if !spanCtx.HasTraceID() {
		return ""
	}
	return spanCtx.TraceID().String()
}
