package grpcx

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// State 表示熔断器当前状态。
type State int

const (
	Closed   State = 0
	Open     State = 1
	HalfOpen State = 2
)

// String 返回状态的可读名称。
func (s State) String() string {
	switch s {
	case Closed:
		return "closed"
	case Open:
		return "open"
	case HalfOpen:
		return "half_open"
	default:
		return "unknown"
	}
}

// CircuitBreaker 实现熔断器状态机：Closed → Open → HalfOpen → Closed。
// 每个下游服务须有独立实例，互不影响。
type CircuitBreaker struct {
	mu            sync.Mutex
	service       string
	state         State
	failCount     int
	failThreshold int
	openDuration  time.Duration
	openedAt      time.Time
	inProbe       atomic.Bool
}

// sentinelError 实现 gRPC status 接口的私有哨兵错误。
// 外部不能伪造等价值的 ErrCircuitOpen。
type sentinelError struct {
	msg string
}

// ErrCircuitOpen 是断路器打开时返回的哨兵错误。
// 实现 GRPCStatus 接口，对外暴露 codes.Unavailable。
var ErrCircuitOpen = sentinelError{msg: "circuit breaker open"}

func (se sentinelError) Error() string { return se.msg }

func (se sentinelError) GRPCStatus() *status.Status {
	return status.New(codes.Unavailable, se.msg)
}

// NewCircuitBreaker 创建熔断器实例。
// failThreshold 必须 > 0，openDuration 必须 > 0，否则 panic。
func NewCircuitBreaker(service string, threshold int, duration time.Duration) *CircuitBreaker {
	if threshold <= 0 {
		panic("grpcx: failThreshold must be positive")
	}
	if duration <= 0 {
		panic("grpcx: openDuration must be positive")
	}
	cb := &CircuitBreaker{
		service:       service,
		state:         Closed,
		failCount:     0,
		failThreshold: threshold,
		openDuration:  duration,
		inProbe:       atomic.Bool{},
	}
	CircuitBreakerState.WithLabelValues(service, "closed").Set(1)
	CircuitBreakerState.WithLabelValues(service, "open").Set(0)
	CircuitBreakerState.WithLabelValues(service, "half_open").Set(0)
	return cb
}
func CircuitBreakerInterceptor(cb *CircuitBreaker) grpc.UnaryClientInterceptor {
	if cb == nil {
		panic("grpcx: CircuitBreakerInterceptor requires non-nil CircuitBreaker")
	}
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if !cb.Allow() {
			return ErrCircuitOpen
		}
		err := invoker(ctx, method, req, reply, cc, opts...)
		if err == nil {
			cb.RecordSuccess()
			return nil
		}
		if errors.Is(err, ErrCircuitOpen) {
			return err
		}
		if apperr.IsTransient(err) {
			cb.RecordFailure()
			return err
		}
		cb.RecordNonTransientFailure()
		return err
	}
}

// Allow 表示是否允许请求通过。
// Closed → true；Open → 冷却到期后单个探测进入 HalfOpen，其余 false；
// HalfOpen → false（仅 Allow 内部 CAS 胜出的探测 goroutine 返回 true）。
func (cb *CircuitBreaker) Allow() bool {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	switch cb.state {
	case Closed:
		return true
	case Open:
		if time.Since(cb.openedAt) >= cb.openDuration {
			if cb.inProbe.CompareAndSwap(false, true) {
				cb.state = HalfOpen
				CircuitBreakerState.WithLabelValues(cb.service, "open").Set(0)
				CircuitBreakerState.WithLabelValues(cb.service, "half_open").Set(1)
				CircuitBreakerState.WithLabelValues(cb.service, "closed").Set(0)
				logger.L().Warn("circuit breaker half-open (probe)", zap.String("peer_service", cb.service))
				return true
			}
			return false
		}
		return false
	case HalfOpen:
		return false
	}
	return false
}

// RecordSuccess 记录一次成功调用。
// Closed → 清零 failCount；HalfOpen → 转 Closed + 释放 inProbe。
func (cb *CircuitBreaker) RecordSuccess() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	switch cb.state {
	case Closed:
		cb.failCount = 0
	case HalfOpen:
		cb.state = Closed
		CircuitBreakerState.WithLabelValues(cb.service, "half_open").Set(0)
		CircuitBreakerState.WithLabelValues(cb.service, "closed").Set(1)
		cb.failCount = 0
		cb.inProbe.Store(false)
		logger.L().Warn("circuit breaker closed (probe succeeded)", zap.String("peer_service", cb.service))
	}
}

// RecordFailure 记录一次瞬态失败。
// Closed → failCount++，达阈值转 Open；HalfOpen → 回 Open + 释放 inProbe + 重新计时。
func (cb *CircuitBreaker) RecordFailure() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	switch cb.state {
	case Closed:
		if cb.failCount < cb.failThreshold {
			cb.failCount++
		}
		if cb.failCount >= cb.failThreshold {
			cb.transitionToOpenLocked("")
		}
	case HalfOpen:
		cb.transitionToOpenLocked("probe failed")
	}
}

// RecordNonTransientFailure 记录非瞬态失败（InvalidArgument/NotFound 等）。
// Closed/Open → noop（不增 failCount，不重置——防止攻击者持续 4xx 清零计数器）。
// HalfOpen → 视为探测失败回 Open。
func (cb *CircuitBreaker) RecordNonTransientFailure() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	switch cb.state {
	case HalfOpen:
		cb.transitionToOpenLocked("probe failed")
	}
}

// transitionToOpenLocked 将断路器转换到 Open 状态。
// 统一处理：更新状态、Prometheus 指标（三态归零后设 open=1）、
// 记录冷却起始时间、释放 inProbe（若占用）、写 WARN 日志。
// 调用方必须持有 cb.mu。
func (cb *CircuitBreaker) transitionToOpenLocked(reason string) {
	cb.state = Open
	CircuitBreakerState.WithLabelValues(cb.service, "closed").Set(0)
	CircuitBreakerState.WithLabelValues(cb.service, "half_open").Set(0)
	CircuitBreakerState.WithLabelValues(cb.service, "open").Set(1)
	cb.openedAt = time.Now()
	cb.inProbe.Store(false)
	msg := "circuit breaker opened"
	if reason != "" {
		msg += " (" + reason + ")"
	}
	logger.L().Warn(msg, zap.String("peer_service", cb.service))
}

// Reset 手动强制恢复 Closed，清零 failCount，释放 inProbe。
func (cb *CircuitBreaker) Reset() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.state = Closed
	CircuitBreakerState.WithLabelValues(cb.service, "half_open").Set(0)
	CircuitBreakerState.WithLabelValues(cb.service, "open").Set(0)
	CircuitBreakerState.WithLabelValues(cb.service, "closed").Set(1)
	cb.failCount = 0
	cb.inProbe.Store(false)
	logger.L().Info("circuit breaker reset", zap.String("peer_service", cb.service))
}
