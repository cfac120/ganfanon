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

// maxRetriesLimit 是 RetryInterceptor 的防御性硬顶，非项目口径。
//
// 项目口径为「最多 2 次重试」（生产调用方 user-svc → ca-svc 亦传 2）。此处取 10 仅为防止
// 调用方传入超大值使 computeBackoff 的 `1 << (attempt-1)` 位移溢出；attempt > 10 时
// 退避必然被 clamp 到 5s 上限，加大重试次数无任何收益。构造期超过即 panic。
const maxRetriesLimit = 10

// contextStatusError 表示「首次调用前 ctx 已终止」的错误：
// Unwrap 保留 errors.Is(err, context.Canceled/DeadlineExceeded) 判定；
// GRPCStatus 保留对应状态码——若仅用 fmt.Errorf 包裹，status.Code 退化为
// Unknown，服务层按码分支（错误码映射）会失真。
type contextStatusError struct {
	cause  error
	status *status.Status
}

func (e *contextStatusError) Error() string {
	return "grpcx: context cancelled before first attempt: " + e.cause.Error()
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
	if maxRetries > maxRetriesLimit {
		panic("grpcx: RetryInterceptor maxRetries must not exceed 10")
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
				return err
			}

			// 指数退避 + 随机抖动，上限 5s（见 computeBackoff：先加抖动再
			// clamp，与 outbox.computeNextDelay 口径一致，避免下游
			// 过载时固定间隔重试持续施压）。
			backoff := computeBackoff(attempt)
			select {
			case <-ctx.Done():
				logRetryAbort(ctx, service, method, attempt, ctx.Err())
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

		logger.LFromContext(ctx).Warn("retry exhausted",
			zap.String("peer_service", service),
			zap.String("method", method),
			zap.Int("maxRetries", maxRetries),
		)
		return err
	}
}
