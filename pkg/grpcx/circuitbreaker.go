package grpcx

import (
	"context"
	"errors"
	"sync"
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
	Closed State = iota
	Open
	HalfOpen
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
	// inProbe 是 HalfOpen 探测占用标记，全部读写都在 cb.mu 临界区内；
	// 有意用普通 bool 而非 atomic：原子语义会让读者误以为存在锁外访问。
	inProbe bool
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
	}
	CircuitBreakerState.WithLabelValues(service, "closed").Set(1)
	CircuitBreakerState.WithLabelValues(service, "open").Set(0)
	CircuitBreakerState.WithLabelValues(service, "half_open").Set(0)
	return cb
}

// CircuitBreakerInterceptor 返回熔断客户端拦截器：Allow 拒绝时返回 ErrCircuitOpen，
// 调用后按结果回写熔断状态（成功 / 瞬态 / 非瞬态口径见 invokeAndRecord）。
func CircuitBreakerInterceptor(cb *CircuitBreaker) grpc.UnaryClientInterceptor {
	if cb == nil {
		panic("grpcx: CircuitBreakerInterceptor requires non-nil CircuitBreaker")
	}
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if !cb.Allow(ctx) {
			return ErrCircuitOpen
		}
		return cb.invokeAndRecord(ctx, method, req, reply, cc, invoker, opts...)
	}
}

// invokeAndRecord 执行一次下游调用并按结果回写熔断状态：成功 → RecordSuccess；
// ErrCircuitOpen 透传不记录（属链内另一 CB 实例的熔断，非本下游健康信号）；
// 瞬态 → RecordFailure；非瞬态 → RecordNonTransientFailure。
//
// 探测路径 panic-safe：Allow 抢到探测后若 invoker panic，Record* 不会被调用，
// inProbe 将永久占用、HalfOpen 永不恢复。本包是公共模块，兜底不能依赖下游
// 调用方的 recover 行为——此处把 panic 按瞬态失败回写（回 Open 重新冷却）后
// 原样重抛，不吞 panic。
func (cb *CircuitBreaker) invokeAndRecord(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) (err error) {
	defer func() {
		if r := recover(); r != nil {
			cb.RecordFailure(ctx)
			panic(r)
		}
	}()
	err = invoker(ctx, method, req, reply, cc, opts...)
	if err == nil {
		cb.RecordSuccess(ctx)
		return nil
	}
	if errors.Is(err, ErrCircuitOpen) {
		return err
	}
	if apperr.IsTransient(err) {
		cb.RecordFailure(ctx)
		return err
	}
	cb.RecordNonTransientFailure(ctx)
	return err
}

// cbLog 收集一条待发送的状态转换日志。
//
// 为什么不在锁内直接打：状态转换临界区由**每个发往该下游的请求**经过
// （Allow 每次调用都取 cb.mu），而 zap 是同步阻塞写（development 落 lumberjack 文件、
// production 写 stdout）。持锁写日志意味着日志端一旦变慢（磁盘满、背压、Filebeat
// 卡顿），该下游的**全部**并发请求都堵在这把锁上，放大为整体超时而非单请求变慢。
// 故锁内只组装消息，解锁后由调用点 emit——状态判定与指标写入保持锁内（它们是状态
// 原子变更的组成部分），只有带外部 IO 的日志动作被移出。
type cbLog struct {
	msg string
}

// emit 在**解锁之后**调用：按 peer_service 输出 WARN。
func (l cbLog) emit(ctx context.Context, service string) {
	if l.msg == "" {
		return
	}
	logger.LFromContext(ctx).Warn(l.msg, zap.String("peer_service", service))
}

// Allow 表示是否允许请求通过（ctx 用于状态转换日志携带 trace_id）。
// Closed → true；Open → 冷却到期后单个探测进入 HalfOpen，其余 false；
// HalfOpen → false（仅 Allow 内抢到 inProbe 标记的探测 goroutine 返回 true）。
func (cb *CircuitBreaker) Allow(ctx context.Context) bool {
	var pending cbLog
	// 解锁后再 emit：defer 内先Unlock 保证日志不在临界区内写出。
	defer func() { cb.mu.Unlock(); pending.emit(ctx, cb.service) }()
	cb.mu.Lock()
	switch cb.state {
	case Closed:
		return true
	case Open:
		if time.Since(cb.openedAt) >= cb.openDuration {
			if !cb.inProbe {
				cb.inProbe = true
				cb.state = HalfOpen
				CircuitBreakerState.WithLabelValues(cb.service, "open").Set(0)
				CircuitBreakerState.WithLabelValues(cb.service, "half_open").Set(1)
				CircuitBreakerState.WithLabelValues(cb.service, "closed").Set(0)
				pending = cbLog{msg: "circuit breaker half-open (probe)"}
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

// RecordSuccess 记录一次成功调用（ctx 用于状态转换日志携带 trace_id）。
// Closed → 清零 failCount；HalfOpen → 转 Closed + 释放 inProbe。
func (cb *CircuitBreaker) RecordSuccess(ctx context.Context) {
	var pending cbLog
	defer func() { cb.mu.Unlock(); pending.emit(ctx, cb.service) }()
	cb.mu.Lock()
	switch cb.state {
	case Closed:
		cb.failCount = 0
	case HalfOpen:
		pending = cb.transitionToClosedLocked("probe succeeded")
	}
}

// RecordFailure 记录一次瞬态失败（ctx 用于状态转换日志携带 trace_id）。
// Closed → failCount++，达阈值转 Open；HalfOpen → 回 Open + 释放 inProbe + 重新计时。
func (cb *CircuitBreaker) RecordFailure(ctx context.Context) {
	var pending cbLog
	defer func() { cb.mu.Unlock(); pending.emit(ctx, cb.service) }()
	cb.mu.Lock()
	switch cb.state {
	case Closed:
		if cb.failCount < cb.failThreshold {
			cb.failCount++
		}
		if cb.failCount >= cb.failThreshold {
			pending = cb.transitionToOpenLocked("")
		}
	case HalfOpen:
		pending = cb.transitionToOpenLocked("probe failed")
	}
}

// RecordNonTransientFailure 记录非瞬态失败（InvalidArgument/NotFound 等）。
// Closed/Open → noop（不增 failCount，不重置——防止攻击者持续 4xx 清零计数器）。
// HalfOpen → 一律判探测成功转 Closed：「非瞬态不计入熔断」的字面口径。
// 注意：该口径含本地 Canceled——调用方取消并非「下游返回」，与瞬态判定表述
// 存在张力，按「非瞬态不计入熔断」统一处理属已确认的口径取舍。
func (cb *CircuitBreaker) RecordNonTransientFailure(ctx context.Context) {
	var pending cbLog
	defer func() { cb.mu.Unlock(); pending.emit(ctx, cb.service) }()
	cb.mu.Lock()
	switch cb.state {
	case HalfOpen:
		pending = cb.transitionToClosedLocked("probe reachable")
	}
}

// transitionToOpenLocked 将断路器转换到 Open 状态。
// 统一处理：更新状态、Prometheus 指标（三态归零后设 open=1）、
// 记录冷却起始时间、释放 inProbe（若占用）；**返回待发送的日志**（不在锁内写日志，
// 见 cbLog 注释）。调用方必须持有 cb.mu。
func (cb *CircuitBreaker) transitionToOpenLocked(reason string) cbLog {
	cb.state = Open
	CircuitBreakerState.WithLabelValues(cb.service, "closed").Set(0)
	CircuitBreakerState.WithLabelValues(cb.service, "half_open").Set(0)
	CircuitBreakerState.WithLabelValues(cb.service, "open").Set(1)
	cb.openedAt = time.Now()
	cb.inProbe = false
	msg := "circuit breaker opened"
	if reason != "" {
		msg += " (" + reason + ")"
	}
	return cbLog{msg: msg}
}

// transitionToClosedLocked 从 HalfOpen 转回 Closed。
// 统一处理：更新状态、Prometheus 指标（half_open 归零后设 closed=1）、
// 清零 failCount、释放 inProbe；**返回待发送的日志**（见 cbLog 注释）。
// 调用方必须持有 cb.mu。
func (cb *CircuitBreaker) transitionToClosedLocked(reason string) cbLog {
	cb.state = Closed
	CircuitBreakerState.WithLabelValues(cb.service, "half_open").Set(0)
	CircuitBreakerState.WithLabelValues(cb.service, "closed").Set(1)
	cb.failCount = 0
	cb.inProbe = false
	return cbLog{msg: "circuit breaker closed (" + reason + ")"}
}

// reset 手动强制恢复 Closed，清零 failCount，释放 inProbe。
//
// 非导出：状态机不含人工干预入口，对外暴露「绕过熔断计数」的旁路会让运维
// 手工清零而无需求与指标背书（熔断是否频繁应由 grpc_circuit_breaker_state 观察，
// 而不是绕过它）。仅供本包同包测试构造「Open 后强制恢复」场景使用。
func (cb *CircuitBreaker) reset() {
	cb.mu.Lock()
	cb.state = Closed
	CircuitBreakerState.WithLabelValues(cb.service, "half_open").Set(0)
	CircuitBreakerState.WithLabelValues(cb.service, "open").Set(0)
	CircuitBreakerState.WithLabelValues(cb.service, "closed").Set(1)
	cb.failCount = 0
	cb.inProbe = false
	cb.mu.Unlock()
	// 日志同样在解锁后写（理由见 cbLog 注释）。此处用 logger.L 而非
	// LFromContext：reset 是包内测试专用入口，按定义没有请求上下文可取 trace_id。
	logger.L().Info("circuit breaker reset", zap.String("peer_service", cb.service))
}
