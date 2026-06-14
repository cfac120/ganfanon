package apperr_test

import (
	"errors"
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
