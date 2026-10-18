package apperr_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGRPCCodeToHTTP(t *testing.T) {
	tests := []struct {
		code codes.Code
		want int
	}{
		{codes.InvalidArgument, http.StatusBadRequest},
		{codes.DeadlineExceeded, http.StatusGatewayTimeout},
		{codes.NotFound, http.StatusNotFound},
		{codes.PermissionDenied, http.StatusForbidden},
		{codes.ResourceExhausted, http.StatusTooManyRequests},
		{codes.FailedPrecondition, http.StatusConflict},
		{codes.Aborted, http.StatusConflict},
		{codes.Unavailable, http.StatusServiceUnavailable},
		{codes.Unauthenticated, http.StatusUnauthorized},
		// Internal→ErrInternal（50000 / 500），属已登记 code。
		{codes.Internal, http.StatusInternalServerError},
		// Unimplemented→501（无 4xxxx 码，网关层直返 501）。
		{codes.Unimplemented, http.StatusNotImplemented},
		// 未列出的 code 一律兜底 500。
		{codes.Canceled, http.StatusInternalServerError},
		{codes.AlreadyExists, http.StatusInternalServerError},
		// OK 不纳入映射：错误路径不使用，落到兜底 500。
		{codes.OK, http.StatusInternalServerError},
		{codes.Unknown, http.StatusInternalServerError},
		{codes.OutOfRange, http.StatusInternalServerError},
		{codes.DataLoss, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.code.String(), func(t *testing.T) {
			assert.Equal(t, tt.want, apperr.GRPCCodeToHTTP(tt.code))
		})
	}
}

// TestFromGRPCError 验证 gRPC status error → AppError 映射。
// 返回值为哨兵副本而非共享哨兵，断言按值比较。
func TestFromGRPCError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want *apperr.AppError
	}{
		{name: "InvalidArgument", err: status.Error(codes.InvalidArgument, "bad param"), want: ptr(apperr.ErrInvalidParam)},
		{name: "NotFound", err: status.Error(codes.NotFound, "cert gone"), want: ptr(apperr.ErrNotFound)},
		{name: "PermissionDenied", err: status.Error(codes.PermissionDenied, "nope"), want: ptr(apperr.ErrForbidden)},
		{name: "Unauthenticated", err: status.Error(codes.Unauthenticated, "who"), want: ptr(apperr.ErrUnauthorized)},
		{name: "ResourceExhausted", err: status.Error(codes.ResourceExhausted, "slow down"), want: ptr(apperr.ErrRateLimitExceeded)},
		{name: "FailedPrecondition", err: status.Error(codes.FailedPrecondition, "not ready"), want: ptr(apperr.ErrFailedPrecondition)},
		{name: "Aborted", err: status.Error(codes.Aborted, "in flight"), want: ptr(apperr.ErrFailedPrecondition)},
		{name: "Unavailable", err: status.Error(codes.Unavailable, "down"), want: ptr(apperr.ErrServiceUnavailable)},
		{name: "DeadlineExceeded", err: status.Error(codes.DeadlineExceeded, "timeout"), want: ptr(apperr.ErrStatusGatewayTimeout)},
		// Internal 属已登记 code → ErrInternal 且 fellBack=false（不为漏配）。
		{name: "Internal", err: status.Error(codes.Internal, "boom"), want: ptr(apperr.ErrInternal)},
		{name: "Unknown", err: status.Error(codes.Unknown, "?"), want: ptr(apperr.ErrInternal)},
		{name: "Canceled", err: status.Error(codes.Canceled, "client left"), want: ptr(apperr.ErrInternal)},
		{name: "AlreadyExists", err: status.Error(codes.AlreadyExists, "dup"), want: ptr(apperr.ErrInternal)},
		{name: "Unimplemented", err: status.Error(codes.Unimplemented, "no rpc"), want: ptr(apperr.ErrInternal)},
		// %w 包装不破坏状态码：status.Code 沿 Unwrap 链取 GRPCStatus()，出站 client 常用此包装。
		{name: "wrapped with %w", err: fmt.Errorf("ca client: %w", status.Error(codes.NotFound, "cert gone")), want: ptr(apperr.ErrNotFound)},
		{name: "plain non-gRPC error", err: errors.New("boom"), want: ptr(apperr.ErrInternal)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, apperr.FromGRPCErrorNoFallback(tt.err))
		})
	}
}

func TestFromGRPCError_Nil(t *testing.T) {
	assert.Nil(t, apperr.FromGRPCErrorNoFallback(nil))
}

// TestFromGRPCErrorWithFallback 验证兜底判定：未映射 code 与非 gRPC 错误
// 落 ErrInternal 且 fellBack=true，供调用方在响应边界输出 WARN 审计。
func TestFromGRPCErrorWithFallback(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		want     *apperr.AppError
		fellBack bool
	}{
		{name: "mapped code", err: status.Error(codes.NotFound, "gone"), want: ptr(apperr.ErrNotFound), fellBack: false},
		// 已登记的 Internal 不得计入兜底（WARN 审计只留给漏配）。
		{name: "registered Internal does not fall back", err: status.Error(codes.Internal, "boom"), want: ptr(apperr.ErrInternal), fellBack: false},
		// 已登记但无哨兵的 code：HTTP 走 GRPCCodeToHTTP 直返 501，同样不算漏配。
		{name: "registered Unimplemented does not fall back", err: status.Error(codes.Unimplemented, "no rpc"), want: ptr(apperr.ErrInternal), fellBack: false},
		{name: "unmapped code falls back", err: status.Error(codes.AlreadyExists, "dup"), want: ptr(apperr.ErrInternal), fellBack: true},
		{name: "unknown falls back", err: status.Error(codes.Unknown, "?"), want: ptr(apperr.ErrInternal), fellBack: true},
		{name: "non-gRPC error falls back", err: errors.New("boom"), want: ptr(apperr.ErrInternal), fellBack: true},
		{name: "nil", err: nil, want: nil, fellBack: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, fellBack := apperr.FromGRPCErrorWithFallback(tt.err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.fellBack, fellBack)
		})
	}
}

// TestFromGRPCError_MatchesGRPCCodeToHTTP 守护两个映射的口径一致性：
// FromGRPCErrorNoFallback 返回的 AppError HTTPStatus 必须等于 GRPCCodeToHTTP(code)，
// 防止未来单独修改任一映射造成 REST 状态码漂移。
// 例外：登记的 grpcCodeToHTTPDirect 成员（Unimplemented）无 AppError 哨兵，
// 其 HTTP 由 GRPCCodeToHTTP 直返 501，故不参与本一致性断言（见 TestGRPCCodeToHTTP）。
func TestFromGRPCError_MatchesGRPCCodeToHTTP(t *testing.T) {
	// registered 不与包名 codes 同名，避免遮蔽后无法在循环体内引用包级符号。
	registered := []codes.Code{
		codes.InvalidArgument, codes.NotFound,
		codes.PermissionDenied, codes.Unauthenticated, codes.ResourceExhausted,
		codes.FailedPrecondition, codes.Aborted,
		codes.Unavailable, codes.DeadlineExceeded, codes.Internal,
	}
	for _, code := range registered {
		got := apperr.FromGRPCErrorNoFallback(status.Error(code, "x"))
		assert.Equal(t, apperr.GRPCCodeToHTTP(code), got.HTTPStatus,
			"code=%s: AppError.HTTPStatus 必须与 GRPCCodeToHTTP 一致", code)
	}
}

// TestFromGRPCError_ReturnsCopy 守护「返回哨兵副本」契约：直接改返回值不得污染全局哨兵。
// 期望值若取哨兵地址则无法发现回归，故此处以副作用断言。
func TestFromGRPCError_ReturnsCopy(t *testing.T) {
	got := apperr.FromGRPCErrorNoFallback(status.Error(codes.InvalidArgument, "bad param"))
	require.NotNil(t, got)
	got.Message = "mutated by caller"

	assert.Equal(t, "invalid param", apperr.ErrInvalidParam.Message, "全局哨兵不得被返回值修改")
	assert.Equal(t, "invalid param", apperr.FromGRPCErrorNoFallback(status.Error(codes.InvalidArgument, "x")).Message)

	got2, _ := apperr.FromGRPCErrorWithFallback(status.Error(codes.NotFound, "gone"))
	require.NotNil(t, got2)
	got2.Message = "mutated by caller"
	assert.Equal(t, "not found", apperr.ErrNotFound.Message, "全局哨兵不得被返回值修改")
}

func TestIsTransient(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		transient bool
	}{
		{name: "Unavailable", err: status.Error(codes.Unavailable, ""), transient: true},
		{name: "DeadlineExceeded", err: status.Error(codes.DeadlineExceeded, ""), transient: true},
		{name: "ResourceExhausted", err: status.Error(codes.ResourceExhausted, ""), transient: true},
		{name: "Aborted", err: status.Error(codes.Aborted, ""), transient: true},
		{name: "InvalidArgument is not transient", err: status.Error(codes.InvalidArgument, ""), transient: false},
		{name: "NotFound is not transient", err: status.Error(codes.NotFound, ""), transient: false},
		{name: "Internal is not transient", err: status.Error(codes.Internal, ""), transient: false},
		{name: "non-gRPC error", err: errors.New("plain error"), transient: false},
		// %w 包装不破坏瞬态判定：IsTransient 依赖 status.Code 沿 Unwrap 链取 GRPCStatus()，
		// 这是 pkg/grpcx 重试 / 熔断的判据，必须有断言守护其解包行为。
		{name: "wrapped transient", err: fmt.Errorf("ca client: %w", status.Error(codes.Unavailable, "")), transient: true},
		{name: "wrapped non-transient", err: fmt.Errorf("ca client: %w", status.Error(codes.NotFound, "")), transient: false},
		{name: "wrapped plain error", err: fmt.Errorf("ca client: %w", errors.New("boom")), transient: false},
		{name: "nil", err: nil, transient: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.transient, apperr.IsTransient(tt.err))
		})
	}
}
