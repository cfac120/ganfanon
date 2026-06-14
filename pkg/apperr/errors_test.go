package apperr_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

func TestAppError_Error(t *testing.T) {
	assert.Equal(t, "[40001] invalid param", apperr.ErrInvalidParam.Error())
}

func TestAppError_WithMessage(t *testing.T) {
	e1 := apperr.ErrInvalidParam
	e2 := e1.WithMessage("email bad")
	assert.Equal(t, "email bad", e2.Message)
	assert.Equal(t, 40001, e2.Code)
	assert.Equal(t, "invalid param", e1.Message)
	assert.NotEqual(t, *e1, *e2)
}

func TestHTTPStatus(t *testing.T) {
	tests := []struct {
		code     int
		expected int
	}{
		{40001, 400},
		{40100, 401},
		{40300, 403},
		{40400, 404},
		{40900, 409},
		{50000, 500},
		{50300, 503},
		{99999, 500},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.expected, apperr.HTTPStatus(tt.code))
	}
}

func TestPredefinedErrors(t *testing.T) {
	tests := []struct {
		e    *apperr.AppError
		code int
	}{
		{apperr.ErrInvalidParam, 40001},
		{apperr.ErrUnauthorized, 40100},
		{apperr.ErrForbidden, 40300},
		{apperr.ErrNotFound, 40400},
		{apperr.ErrConflict, 40900},
		{apperr.ErrInternal, 50000},
		{apperr.ErrServiceUnavailable, 50300},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.code, tt.e.Code)
	}
}

func TestNewErrorResponse(t *testing.T) {
	tests := []struct {
		name    string
		appErr  *apperr.AppError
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
			name:    "nil AppError falls back to ErrInternal",
			appErr:  nil,
			traceID: "trace-002",
			want:    apperr.ErrorResponse{Code: 50000, Message: "internal error", TraceID: "trace-002"},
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
			r := apperr.NewErrorResponse(tt.appErr, tt.traceID)
			assert.Equal(t, &tt.want, r)
		})
	}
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
