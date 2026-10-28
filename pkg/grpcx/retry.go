package grpcx

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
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

// maxRetriesLimit 是 RetryInterceptor 构造期上限，与项目口径同值（G8：最多 2 次重试）。
// 超过即 panic：公共拦截器不得放行超出项目口径的调用方配置。
const maxRetriesLimit = 2

// contextStatusError 表示「ctx 已终止（首次调用前 / 重试间隔内）」的错误：
// Unwrap 保留 errors.Is(err, context.Canceled/DeadlineExceeded) 判定；
// GRPCStatus 保留对应状态码——若仅用 fmt.Errorf 包裹或返回旧下游错误，
// status.Code 会退化为 Unknown 或残留旧码（如 Unavailable）；G10 要求
// ctx 终止后的 status.Code 必须为 Canceled / DeadlineExceeded。
type contextStatusError struct {
	cause  error
	status *status.Status
}

func (e *contextStatusError) Error() string {
	return "grpcx: context terminated: " + e.cause.Error()
}

func (e *contextStatusError) Unwrap() error { return e.cause }

func (e *contextStatusError) GRPCStatus() *status.Status { return e.status }

// computeBackoff 计算第 attempt 次重试（attempt ≥ 1）的退避时长：
// 100ms×2^(attempt-1) + 0~20% 随机抖动，先加抖动再 clamp 到 5s，
// 与 outbox.computeNextDelay 口径一致。构造期上限 maxRetriesLimit
// 保证 attempt ≤ 10，位移与乘法无溢出。
func computeBackoff(attempt int) time.Duration {
	base := 100 * time.Millisecond
	pow := time.Duration(1) << (attempt - 1) // 2^(attempt-1)
	delay := base * pow
	jitter := time.Duration(float64(delay) * 0.2 * rand.Float64())
	return min(delay+jitter, 5*time.Second)
}

// logRetryAbort 输出「ctx 终止中止重试」的 WARN。backoff 前置检查与 backoff 中
// select 两个入口共用，避免日志字段口径漂移；经 LFromContext 携带 trace_id，
// 与调用方 service 层日志口径一致。
func logRetryAbort(ctx context.Context, service, method string, attempt int, cause error) {
	logger.LFromContext(ctx).Warn("retry aborted by context",
		zap.String("peer_service", service),
		zap.String("method", method),
		zap.Int("attempt", attempt-1),
		zap.Error(cause),
	)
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
// is cancelled before a call or during backoff, retry stops immediately and
// a context-status error (Canceled / DeadlineExceeded, G10) is returned —
// the stale downstream error must not leak its old gRPC code.
func RetryInterceptor(service string, maxRetries int) grpc.UnaryClientInterceptor {
	if maxRetries <= 0 {
		panic("grpcx: RetryInterceptor maxRetries must be positive")
	}
	if maxRetries > maxRetriesLimit {
		panic("grpcx: RetryInterceptor maxRetries must not exceed 2 (G8)")
	}
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if ctx.Err() != nil {
			return &contextStatusError{cause: ctx.Err(), status: status.FromContextError(ctx.Err())}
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
				logRetryAbort(ctx, service, method, attempt, ctx.Err())
				// G10：ctx 终止后的返回值必须保留 Canceled / DeadlineExceeded 状态码，
				// 不得把旧下游错误（如 Unavailable）的 GRPCStatus 泄漏给调用方。
				return &contextStatusError{cause: ctx.Err(), status: status.FromContextError(ctx.Err())}
			}

			// 指数退避 + 随机抖动，上限 5s（见 computeBackoff：先加抖动再
			// clamp，与 outbox.computeNextDelay 口径一致，避免下游
			// 过载时固定间隔重试持续施压）。
			backoff := computeBackoff(attempt)
			select {
			case <-ctx.Done():
				logRetryAbort(ctx, service, method, attempt, ctx.Err())
				return &contextStatusError{cause: ctx.Err(), status: status.FromContextError(ctx.Err())}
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

		logger.LFromContext(ctx).Warn("retry exhausted",
			zap.String("peer_service", service),
			zap.String("method", method),
			zap.Int("maxRetries", maxRetries),
		)
		return err
	}
}
