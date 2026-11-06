package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// CreateInput 是 CreatePayment 经 grpc 层转换后的业务入参（枚举已转换为领域字面值，
// 金额为 GC26 十进制字符串）。
type CreateInput struct {
	BizNo          string
	OrderID        string
	Amount         string
	CurrencyCode   string
	PaymentType    string
	PaymentMethod  string
	TimeoutMinutes uint32
	Seq            uint32
}

// RefundInput 是 Refund 的业务入参（PAY7）：Amount 为 optional 显式 presence，
// 仅作与原单金额的一致性比对，不作退款金额来源。
type RefundInput struct {
	RefundNo       string
	BizNo          string
	IdempotencyKey string
	Reason         string
	Amount         *commonv1.Money
}

// TxFunc 是事务编排的窄接口（生产绑 pkg/db.WithTx，测试直接执行）。
type TxFunc func(context.Context, func(*sql.Tx) error) error

// DecisionFunc 是模拟扣款成败决策器（PAY6）：缺省实现按 90% 成功 / 10% 失败随机；
// 测试经依赖注入替换为强制成功 / 失败实现。
type DecisionFunc func() (bool, error)

// Deps 是 Service 的依赖集（GC25：编排只在 service 层；cmd 装配）。
type Deps struct {
	Store     store.Store
	Idem      Idempotency
	Publisher EventPublisher
	Metrics   Metrics
	HMACKey   []byte
	Decide    DecisionFunc
	Now       func() time.Time
	Tx        TxFunc
}

// EventPublisher 是 Kafka 直发窄接口（PAY13；publisher.go 提供 Sarama 适配器）。
type EventPublisher interface {
	Publish(ctx context.Context, eventType, key string, payload any) error
}

// Service 是业务编排层（GC25）；gRPC 入站薄壳在 internal/grpc（PaymentServer
// 嵌入 UnimplementedPaymentServiceServer 并委托本层）。依赖一律经 NewService 注入。
type Service struct {
	store     store.Store
	idem      Idempotency
	publisher EventPublisher
	metrics   Metrics
	hmacKey   []byte
	decide    DecisionFunc
	now       func() time.Time
	tx        TxFunc
}

// MinHMACKeyBytes 是 PAYMENT_HMAC_KEY 与 Deps.HMACKey 的最小字节数（PAY2：len ≥ 32）。
const MinHMACKeyBytes = 32

// NewService 校验必需依赖、复制 HMACKey 并安装默认 UTC clock 与 crypto/rand 90/10 决策器。
func NewService(deps Deps) (*Service, error) {
	switch {
	case deps.Store == nil:
		return nil, errors.New("payment: Deps.Store is required")
	case deps.Idem == nil:
		return nil, errors.New("payment: Deps.Idem is required")
	case deps.Publisher == nil:
		return nil, errors.New("payment: Deps.Publisher is required")
	case deps.Metrics == nil:
		return nil, errors.New("payment: Deps.Metrics is required")
	case len(deps.HMACKey) < MinHMACKeyBytes:
		return nil, fmt.Errorf("payment: Deps.HMACKey must be at least %d bytes", MinHMACKeyBytes)
	case deps.Tx == nil:
		return nil, errors.New("payment: Deps.Tx is required")
	}
	decide := deps.Decide
	if decide == nil {
		decide = defaultDecide
	}
	now := deps.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		store:     deps.Store,
		idem:      deps.Idem,
		publisher: deps.Publisher,
		metrics:   deps.Metrics,
		hmacKey:   bytes.Clone(deps.HMACKey),
		decide:    decide,
		now:       now,
		tx:        deps.Tx,
	}, nil
}

// defaultDecide 模拟 90% 成功 / 10% 失败（PAY6 唯一源）：线上概率分布恒定，
// 不设 env 运行期开关；测试经 Deps.Decide 注入确定性实现。
// 取 16 位无符号值并拒绝 ≥ 65500 的尾段（65500 = 100×655）后取模：直接 `b[0]%10`
// 会因 256%10=6 把失败率抬到 26/256≈10.156%，与登记的 10% 不符。
func defaultDecide() (bool, error) {
	var b [2]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return false, fmt.Errorf("payment: decide: %w", err)
		}
		n := uint16(b[0])<<8 | uint16(b[1])
		if n >= 65500 {
			continue // 拒绝采样：保证 [0,100) 均匀
		}
		return n%100 >= 10, nil
	}
}

// redisUnavailable 统一 Redis 故障处置：指标 + WARN + Unavailable（PAY5 末段 fail-closed）。
func (s *Service) redisUnavailable(ctx context.Context, op string, cause error) error {
	s.metrics.IncRedisWriteFailed(op)
	logger.LFromContext(ctx).Warn("payment: redis unavailable", zap.String("op", op), zap.Error(cause))
	return status.Error(codes.Unavailable, "payment: redis unavailable")
}

// acquirePlaceholder 取幂等占位并返回释放回调（未持有时为空操作）：Release 失败记指标 +
// WARN 并返回 Unavailable，调用方须在未写终态缓存时执行回调并覆盖命名返回值（PAY5 末段）。
func (s *Service) acquirePlaceholder(ctx context.Context, bizNo, op string) (release func() error, held bool, err error) {
	holderID := uuid.NewString()
	ar, aerr := s.idem.Acquire(ctx, bizNo, op, holderID)
	if aerr != nil {
		return nil, false, s.redisUnavailable(ctx, op, aerr)
	}
	if ar.State == AcquireInFlight {
		return nil, false, status.Error(codes.Aborted, "payment: "+strings.ToLower(op)+" in flight")
	}
	if ar.State != AcquireHeld {
		return func() error { return nil }, false, nil
	}
	return func() error {
		if rerr := s.idem.Release(ctx, bizNo, op, holderID); rerr != nil {
			s.metrics.IncRedisWriteFailed(op)
			logger.LFromContext(ctx).Warn("payment: release "+strings.ToLower(op)+" placeholder failed", zap.Error(rerr))
			return status.Error(codes.Unavailable, "payment: redis unavailable")
		}
		return nil
	}, true, nil
}

// errToStatus 把内部错误映射为对外 gRPC 错误：status 错误原样透传（含各类业务拒判），
// 其余一律 Unavailable（本服务作被调方，REST 映射由 gateway / order-svc 承担，E12 不适用）。
// 详细原因只落服务端日志（GC46 / 错误口径），对外文案保持通用。
func errToStatus(ctx context.Context, err error) error {
	if status.Code(err) != codes.Unknown {
		return err
	}
	logger.LFromContext(ctx).Warn("payment: internal error", zap.Error(err))
	return status.Error(codes.Unavailable, "payment: internal error")
}

// audit 写审计（user_id 固定 "-"，L26 的无终端身份服务间动作）。
func (s *Service) audit(ctx context.Context, action, resource, result string) {
	logger.Audit(logger.LFromContext(ctx), "-", action, resource, result)
}

// transactionStatusEnum 把领域状态字面值映射为 proto 枚举（响应装配）。
func transactionStatusEnum(statusName string) paymentv1.TransactionStatus {
	switch statusName {
	case model.StatusInit:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT
	case model.StatusSuccess:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS
	case model.StatusFailed:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED
	case model.StatusClosed:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED
	case model.StatusRefunded:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED
	case statusInProgress:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS
	default:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_UNSPECIFIED
	}
}
