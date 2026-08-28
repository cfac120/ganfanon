package apperr_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGRPCCodeToHTTP(t *testing.T) {
	tests := []struct {
		code codes.Code
		want int
	}{
		{codes.Canceled, 499},
		{codes.InvalidArgument, http.StatusBadRequest},
		{codes.DeadlineExceeded, http.StatusGatewayTimeout},
		{codes.NotFound, http.StatusNotFound},
		{codes.AlreadyExists, http.StatusConflict},
		{codes.PermissionDenied, http.StatusForbidden},
		{codes.ResourceExhausted, http.StatusTooManyRequests},
		{codes.FailedPrecondition, http.StatusPreconditionFailed},
		{codes.Aborted, http.StatusConflict},
		{codes.Unavailable, http.StatusServiceUnavailable},
		{codes.Unauthenticated, http.StatusUnauthorized},
		{codes.Internal, http.StatusInternalServerError},
		// Unmapped codes fall back to 500.
		{codes.OK, http.StatusInternalServerError},
		{codes.Unknown, http.StatusInternalServerError},
		{codes.OutOfRange, http.StatusInternalServerError},
		{codes.Unimplemented, http.StatusInternalServerError},
		{codes.DataLoss, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, apperr.GRPCCodeToHTTP(tt.code))
	}
}

// TestFromGRPCError 验证 gRPC status error → AppError 哨兵映射。
// assert.Same 断言返回的是哨兵本身而非副本，保证 REST 响应的业务错误码稳定。
func TestFromGRPCError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want *apperr.AppError
	}{
		{name: "InvalidArgument", err: status.Error(codes.InvalidArgument, "bad param"), want: apperr.ErrInvalidParam},
		{name: "NotFound", err: status.Error(codes.NotFound, "cert gone"), want: apperr.ErrNotFound},
		{name: "AlreadyExists", err: status.Error(codes.AlreadyExists, "dup"), want: apperr.ErrConflict},
		{name: "PermissionDenied", err: status.Error(codes.PermissionDenied, "nope"), want: apperr.ErrForbidden},
		{name: "Unauthenticated", err: status.Error(codes.Unauthenticated, "who"), want: apperr.ErrUnauthorized},
		{name: "ResourceExhausted", err: status.Error(codes.ResourceExhausted, "slow down"), want: apperr.ErrRateLimitExceeded},
		{name: "Unavailable", err: status.Error(codes.Unavailable, "down"), want: apperr.ErrServiceUnavailable},
		{name: "DeadlineExceeded", err: status.Error(codes.DeadlineExceeded, "timeout"), want: apperr.ErrStatusGatewayTimeout},
		{name: "Internal", err: status.Error(codes.Internal, "boom"), want: apperr.ErrInternal},
		{name: "Unknown", err: status.Error(codes.Unknown, "?"), want: apperr.ErrInternal},
		{name: "Canceled", err: status.Error(codes.Canceled, "client left"), want: apperr.ErrInternal},
		{name: "FailedPrecondition", err: status.Error(codes.FailedPrecondition, "not ready"), want: apperr.ErrInternal},
		// %w 包装不破坏状态码：status.Code 沿 Unwrap 链取 GRPCStatus()，出站 client 常用此包装。
		{name: "wrapped with %w", err: fmt.Errorf("ca client: %w", status.Error(codes.NotFound, "cert gone")), want: apperr.ErrNotFound},
		{name: "plain non-gRPC error", err: errors.New("boom"), want: apperr.ErrInternal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Same(t, tt.want, apperr.FromGRPCError(tt.err))
		})
	}
}

func TestFromGRPCError_Nil(t *testing.T) {
	assert.Nil(t, apperr.FromGRPCError(nil))
}

// TestFromGRPCError_MatchesGRPCCodeToHTTP 守护两个映射的口径一致性：
// FromGRPCError 返回的哨兵 HTTPStatus 必须等于 GRPCCodeToHTTP(code)，
// 防止未来单独修改任一映射造成 REST 状态码漂移。
func TestFromGRPCError_MatchesGRPCCodeToHTTP(t *testing.T) {
	codes := []codes.Code{
		codes.InvalidArgument, codes.NotFound, codes.AlreadyExists,
		codes.PermissionDenied, codes.Unauthenticated, codes.ResourceExhausted,
		codes.Unavailable, codes.DeadlineExceeded,
	}
	for _, code := range codes {
		got := apperr.FromGRPCError(status.Error(code, "x"))
		assert.Equal(t, apperr.GRPCCodeToHTTP(code), got.HTTPStatus,
			"code=%s: AppError.HTTPStatus 必须与 GRPCCodeToHTTP 一致", code)
	}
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.transient, apperr.IsTransient(tt.err))
		})
	}
}
