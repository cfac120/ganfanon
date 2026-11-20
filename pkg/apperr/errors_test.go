package apperr_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

// ptr 返回 e 的副本指针——测试里需要 *AppError 形态时用它，**不要写 &apperr.ErrX**：
// 那会拿到指向包级可变哨兵的指针，就地改写即污染全进程。
// 副本指针还顺带让「两个不同指针同码」的 cases 真正走到 AppError.Is，而不是被
// errors.Is 的 == 快路径提前判掉。
func ptr(e apperr.AppError) *apperr.AppError { return &e }

func TestAppError_Error(t *testing.T) {
	assert.Equal(t, "[40001] invalid param", apperr.ErrInvalidParam.Error())
}

// TestOrderContractMessages 锁 E10 两条订单下单项的对外契约文案。
func TestOrderContractMessages(t *testing.T) {
	assert.Equal(t, "minimum order quantity not met", apperr.ErrMoqNotMet.Message)
	assert.Equal(t, "coupon is not available for this order", apperr.ErrCouponInvalid.Message)
}

func TestAppError_WithMessage(t *testing.T) {
	e1 := apperr.ErrInvalidParam
	e2 := e1.WithMessage("email bad")
	assert.Equal(t, "email bad", e2.Message)
	assert.Equal(t, 40001, e2.Code)
	assert.Equal(t, "invalid param", e1.Message)
	assert.NotEqual(t, e1, *e2)
}

// TestAppError_ImplementsError 守护值语义：AppError 值本身即 error，
// 调用方无需（也不应）对包级哨兵取地址 &apperr.ErrX——那会拿到指向全局可变变量的指针。
func TestAppError_ImplementsError(t *testing.T) {
	var err error = apperr.ErrNotFound
	assert.Equal(t, "[40400] not found", err.Error())

	// 指针形态样本用 ptr()（副本）而非 &apperr.ErrNotFound，避免本用例示范被禁写法。
	var ptrErr error = ptr(apperr.ErrNotFound)
	assert.Equal(t, "[40400] not found", ptrErr.Error())

	// WithMessage 返回副本：改文案不得污染哨兵，也不得改变 error 的方法集可用性。
	assert.Equal(t, "not found", apperr.ErrNotFound.Message)
	assert.Equal(t, "[40400] not found", error(apperr.ErrNotFound).Error())
}

// TestAppError_Is 守护 errors.Is 按业务码判定：FromGRPCError* 返回哨兵副本（指针不等），
// 无 Is 方法时 errors.Is 恒为 false，会使按错误类型分支的逻辑静默走错。
func TestAppError_Is(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{name: "value vs value", err: apperr.ErrNotFound, target: apperr.ErrNotFound, want: true},
		{name: "value vs pointer", err: apperr.ErrNotFound, target: ptr(apperr.ErrNotFound), want: true},
		{name: "pointer vs pointer (distinct addrs)", err: ptr(apperr.ErrNotFound), target: ptr(apperr.ErrNotFound), want: true},
		{name: "copy keeps code", err: apperr.ErrNotFound.WithMessage("证书不存在"), target: apperr.ErrNotFound, want: true},
		{name: "wrapped keeps code", err: fmt.Errorf("svc: %w", apperr.ErrNotFound.WithMessage("证书不存在")), target: apperr.ErrNotFound, want: true},
		// 反向断言：不同码不得判同。
		{name: "different code is not Is", err: apperr.ErrNotFound, target: apperr.ErrForbidden, want: false},
		{name: "same HTTP status different code", err: apperr.ErrFailedPrecondition, target: apperr.ErrPriceMismatch, want: false},
		{name: "non-AppError target", err: apperr.ErrNotFound, target: errors.New("not found"), want: false},
		{name: "nil pointer target", err: apperr.ErrNotFound, target: (*apperr.AppError)(nil), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, errors.Is(tt.err, tt.target))
		})
	}
}

// TestAppError_WithMessage_Empty 守护空串语义：不改文案，仅产出（等价的）副本。
func TestAppError_WithMessage_Empty(t *testing.T) {
	e := apperr.ErrNotFound.WithMessage("")
	assert.Equal(t, "not found", e.Message)
	assert.Equal(t, 40400, e.Code)
	assert.Equal(t, 404, e.HTTPStatus)
}

func TestHTTPStatus(t *testing.T) {
	tests := []struct {
		code     int
		expected int
	}{
		{40001, 400},
		// ErrPriceMismatch=40002 是 4xxxx 段唯一 HTTP 409。
		{40002, 409},
		{40003, 400},
		{40004, 400},
		{40100, 401},
		{40300, 403},
		{40400, 404},
		{40900, 409},
		{42900, 429},
		{50000, 500},
		{50200, 502},
		{50300, 503},
		{50400, 504},
		// 兜底：未登记的 4xxxx→400、其余→500。已登记百位不再被当作段（如 40150 未登记→400）。
		{40150, 400},
		{50450, 500},
		{40500, 400},
		{51000, 500},
		{99999, 500},
	}
	for _, tt := range tests {
		t.Run("code="+strconv.Itoa(tt.code), func(t *testing.T) {
			assert.Equal(t, tt.expected, apperr.HTTPStatus(tt.code))
		})
	}
}

// TestHTTPStatus_MatchesSentinels 守护哨兵行内标注与映射函数不漂移：
// 每个哨兵的 HTTPStatus 字段必须等于 HTTPStatus(该哨兵的 Code)。
func TestHTTPStatus_MatchesSentinels(t *testing.T) {
	sentinels := []apperr.AppError{
		apperr.ErrInvalidParam, apperr.ErrPriceMismatch, apperr.ErrMoqNotMet, apperr.ErrCouponInvalid,
		apperr.ErrUnauthorized, apperr.ErrForbidden, apperr.ErrNotFound,
		apperr.ErrFailedPrecondition, apperr.ErrRateLimitExceeded,
		apperr.ErrInternal, apperr.ErrUpstreamUnavailable,
		apperr.ErrServiceUnavailable, apperr.ErrStatusGatewayTimeout,
	}
	require.Len(t, sentinels, 13, "哨兵清单须与 E2 / E3 登记数一致")
	for _, e := range sentinels {
		assert.Equal(t, e.HTTPStatus, apperr.HTTPStatus(e.Code), "code=%d", e.Code)
	}
}

func TestPredefinedErrors(t *testing.T) {
	tests := []struct {
		e    apperr.AppError
		code int
	}{
		{apperr.ErrInvalidParam, 40001},
		{apperr.ErrPriceMismatch, 40002},
		{apperr.ErrMoqNotMet, 40003},
		{apperr.ErrCouponInvalid, 40004},
		{apperr.ErrUnauthorized, 40100},
		{apperr.ErrForbidden, 40300},
		{apperr.ErrNotFound, 40400},
		{apperr.ErrFailedPrecondition, 40900},
		{apperr.ErrRateLimitExceeded, 42900},
		{apperr.ErrInternal, 50000},
		{apperr.ErrUpstreamUnavailable, 50200},
		{apperr.ErrServiceUnavailable, 50300},
		{apperr.ErrStatusGatewayTimeout, 50400},
	}
	for _, tt := range tests {
		t.Run("code="+strconv.Itoa(tt.code), func(t *testing.T) {
			assert.Equal(t, tt.code, tt.e.Code)
		})
	}
}

func TestNewErrorResponse(t *testing.T) {
	tests := []struct {
		name    string
		appErr  apperr.AppError
		traceID string
		want    apperr.ErrorResponse
	}{
		{
			name:    "happy path",
			appErr:  apperr.ErrInvalidParam,
			traceID: "trace-001",
			want:    apperr.ErrorResponse{Code: 40001, Message: "invalid param", TraceID: "trace-001"},
		},
		{
			name:    "empty traceID",
			appErr:  apperr.ErrNotFound,
			traceID: "",
			want:    apperr.ErrorResponse{Code: 40400, Message: "not found", TraceID: ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := apperr.NewErrorResponse(&tt.appErr, tt.traceID)
			assert.Equal(t, &tt.want, r)
		})
	}
}

// TestNewErrorResponse_NilAppErrFallsBackToInternal 守护 nil 兜底：
// appErr 为 nil 时按 ErrInternal 处理，**响应构造处不得 panic**。
// 该分支在指针签名下才可达——调用方（如 FromGRPCErrorWithFallback 在 err==nil 时返回
// (nil, false)）无需自行解引用或判空。
func TestNewErrorResponse_NilAppErrFallsBackToInternal(t *testing.T) {
	assert.NotPanics(t, func() {
		r := apperr.NewErrorResponse(nil, "trace-nil")
		assert.Equal(t, 50000, r.Code)
		assert.Equal(t, "internal error", r.Message)
		assert.Equal(t, "trace-nil", r.TraceID)
		assert.Equal(t, 500, apperr.HTTPStatus(r.Code))
	})

	assert.NotPanics(t, func() {
		r := apperr.NewErrorResponseWithDetails(nil, "trace-nil", map[string]string{"k": "v"})
		assert.Equal(t, 50000, r.Code)
		assert.Equal(t, "trace-nil", r.TraceID)
	})
}

func TestErrorResponse_ToJSON(t *testing.T) {
	r := &apperr.ErrorResponse{Code: 40001, Message: "bad request", TraceID: "abc123"}
	data, err := json.Marshal(r)
	require.NoError(t, err)

	assert.JSONEq(t, `{"code":40001,"message":"bad request","trace_id":"abc123"}`, string(data))

	var got apperr.ErrorResponse
	err = json.Unmarshal(data, &got)
	require.NoError(t, err)
	assert.Equal(t, r, &got)
}

// lineDiff 复刻逐行差异行形状（真实类型由 order-svc 拥有，此处仅为契约校验）。
type lineDiff struct {
	ProductID   string `json:"product_id"`
	ServerPrice string `json:"server_price"`
	Moq         int    `json:"moq"`
}

// TestErrorResponse_ToJSON_WithDetails 守护可选 details：经 NewErrorResponseWithDetails
// 写入时随响应体输出，无明细时经 omitempty 省略，保持三字段形态。
func TestErrorResponse_ToJSON_WithDetails(t *testing.T) {
	diff := []lineDiff{{ProductID: "p-1", ServerPrice: "12.34", Moq: 10}}
	pm := apperr.ErrPriceMismatch // 局部副本：禁止把哨兵地址当 error 使用；构造器收指针故取副本地址
	data, err := json.Marshal(apperr.NewErrorResponseWithDetails(&pm, "abc123", diff))
	require.NoError(t, err)
	assert.JSONEq(t,
		`{"code":40002,"message":"price mismatch","trace_id":"abc123","details":[{"product_id":"p-1","server_price":"12.34","moq":10}]}`,
		string(data))

	data, err = json.Marshal(apperr.NewErrorResponse(&pm, "abc123"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"code":40002,"message":"price mismatch","trace_id":"abc123"}`, string(data),
		"无明细时不得输出 details 字段")
}

// TestNewErrorResponseWithDetails_Unserializable 守护明细不可序列化时降级为无明细响应，
// 绝不能连带吞掉 code / message / trace_id（三字段必达）。
func TestNewErrorResponseWithDetails_Unserializable(t *testing.T) {
	tests := []struct {
		name    string
		details any
	}{
		{name: "func", details: func() {}},
		{name: "chan", details: make(chan int)},
		{name: "nil", details: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pm := apperr.ErrPriceMismatch
			r := apperr.NewErrorResponseWithDetails(&pm, "abc123", tt.details)
			data, err := json.Marshal(r)
			require.NoError(t, err, "整包序列化不得因 details 失败")
			assert.JSONEq(t, `{"code":40002,"message":"price mismatch","trace_id":"abc123"}`, string(data))
		})
	}
}

// TestNewErrorResponseWithDetails_TypedNil 守护 typed-nil 切片/指针序列化得 "null"
// （4 字节，omitempty 只看长度不会省略），必须与无明细归一——响应保持三字段形态。
func TestNewErrorResponseWithDetails_TypedNil(t *testing.T) {
	tests := []struct {
		name    string
		details any
	}{
		{name: "typed nil slice", details: ([]lineDiff)(nil)},
		{name: "typed nil pointer", details: (*lineDiff)(nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pm := apperr.ErrPriceMismatch
			r := apperr.NewErrorResponseWithDetails(&pm, "abc123", tt.details)
			data, err := json.Marshal(r)
			require.NoError(t, err)
			assert.JSONEq(t, `{"code":40002,"message":"price mismatch","trace_id":"abc123"}`, string(data))
		})
	}
}

func TestTraceIDFromCtx_Valid(t *testing.T) {
	traceID, _ := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	spanCtx := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		TraceFlags: trace.FlagsSampled,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), spanCtx)
	id := apperr.TraceIDFromCtx(ctx)
	assert.Equal(t, traceID.String(), id)
}

func TestTraceIDFromCtx_NoSpan(t *testing.T) {
	id := apperr.TraceIDFromCtx(context.Background())
	assert.Equal(t, "", id)
}

// TestTraceIDFromCtx_NilCtx 守护降级口径：nil ctx 不得 panic。
func TestTraceIDFromCtx_NilCtx(t *testing.T) {
	// 走变量而非字面量：SA1012 禁止直接传 nil Context，但本用例要验的正是 nil 降级。
	var nilCtx context.Context
	assert.Equal(t, "", apperr.TraceIDFromCtx(nilCtx))
}
