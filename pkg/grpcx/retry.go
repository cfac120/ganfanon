package grpcx

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
	"google.golang.org/grpc"
)

// retryableKey is the context key for the retryable marker.
type retryableKey struct{}

// WithRetryable returns a new context marked as eligible for retry.
// The original context is not modified.
func WithRetryable(ctx context.Context) context.Context {
	return context.WithValue(ctx, retryableKey{}, true)
}

// IsRetryable reports whether the context carries the retryable marker.
func IsRetryable(ctx context.Context) bool {
	v, ok := ctx.Value(retryableKey{}).(bool)
	return ok && v
}

// RetryInterceptor returns a gRPC unary client interceptor that retries
// transient failures up to maxRetries times. Retry is only attempted when
// the context is marked with WithRetryable.
//
// Transient errors are defined by apperr.IsTransient (Unavailable,
// DeadlineExceeded, ResourceExhausted, Aborted). ErrCircuitOpen and
// caller errors (InvalidArgument, NotFound, PermissionDenied, etc.) are
// never retried.
//
// When retries are exhausted, a WARN-level log is emitted. If the context
// is cancelled during backoff, retry stops immediately and the last error
// is returned.
//
// Retry decisions follow apperr.IsTransient — only Unavailable,
// DeadlineExceeded, ResourceExhausted, and Aborted are retried.
// ErrCircuitOpen and all caller errors abort retry immediately.
func RetryInterceptor(service string, maxRetries int) grpc.UnaryClientInterceptor {
	if maxRetries <= 0 {
		panic("grpcx: RetryInterceptor maxRetries must be positive")
	}
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if ctx.Err() != nil {
			return fmt.Errorf("grpcx: context cancelled before first attempt: %w", ctx.Err())
		}

		err := invoker(ctx, method, req, reply, cc, opts...)
		if err == nil {
			return nil
		}
		if !IsRetryable(ctx) || !apperr.IsTransient(err) || errors.Is(err, ErrCircuitOpen) {
			return err
		}

		for attempt := 1; attempt <= maxRetries; attempt++ {
			if ctx.Err() != nil {
				logger.L().Warn("retry aborted by context",
					zap.String("peer_service", service),
					zap.String("method", method),
					zap.Int("attempt", attempt-1),
					zap.Error(ctx.Err()),
				)
				return err
			}

			backoff := 50*time.Millisecond + time.Duration(rand.Int64N(100*int64(time.Millisecond)))
			select {
			case <-ctx.Done():
				logger.L().Warn("retry aborted by context",
					zap.String("peer_service", service),
					zap.String("method", method),
					zap.Int("attempt", attempt-1),
					zap.Error(ctx.Err()),
				)
				return err
			case <-time.After(backoff):
				RetryAttemptsTotal.WithLabelValues(service, method).Inc()
			}

			err = invoker(ctx, method, req, reply, cc, opts...)
			if err == nil {
				return nil
			}
			if !apperr.IsTransient(err) || errors.Is(err, ErrCircuitOpen) {
				return err
			}

		}

		logger.L().Warn("retry exhausted",
			zap.String("peer_service", service),
			zap.String("method", method),
			zap.Int("maxRetries", maxRetries),
		)
		return err
	}
}
