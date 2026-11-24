package order

import (
	"context"
	"database/sql"
	"time"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
)

// Deps 显式依赖注入（ST8：main 只组装、无 DI 框架；Clock/Metrics/Claimer/
// MediaClient/SequenceAllocator 均为构造参数，计划组件④）。
type Deps struct {
	Store     store.Store
	Tx        store.TxFunc
	Users     UserPort
	Catalog   CatalogPort
	Coupons   CouponPort
	Contracts ContractPort
	Payments  PaymentPort
	Media     MediaClient
	Seq       SequenceAllocator
	Claimer   Claimer
	Clock     Clock
	Metrics   Metrics
	// QuoteWindow 报价窗口（SOURCING_QUOTE_WINDOW_HOURS，与 sourcing-svc 同值注入，
	// EV8 ② 卡单阈值 = 窗口 + 24h）。
	QuoteWindow time.Duration
	// InsertEvent 事务内事件插入入口（nil = event.InsertTx 生产实现；测试注入记录器）。
	InsertEvent func(ctx context.Context, tx *sql.Tx, aggregateID, pascalType string, payload any) error
	// UploadCounter GC29a 在飞计数扣减（nil = 不扣减；MediaService 满足）。
	UploadCounter UploadCounter
	// KafkaTopicOrder 发布 topic（KAFKA_TOPIC_ORDER 注入；死信列表发布侧行 topic 回填，
	// store 不持有 topic）。
	KafkaTopicOrder string
	// ReplayConsumeHandler 消费侧死信重放入口（组件⑤ consumer 注册表注入；
	// 以原 event_id 重跑注册 handler）。nil = 消费侧重放不可用。
	ReplayConsumeHandler func(ctx context.Context, eventType, eventID string, payload []byte) error
	// ReinsertOutbox 发布侧死信重插入口（nil = outbox.InsertRecord；测试注入记录器）。
	ReinsertOutbox func(ctx context.Context, tx *sql.Tx, record *outbox.OutboxRecord) error
}

// insertEvent 事件插入单点（Deps.InsertEvent 缺省回退 event.InsertTx）。
func (d Deps) insertEvent(ctx context.Context, tx *sql.Tx, aggregateID, pascalType string, payload any) error {
	if d.InsertEvent != nil {
		return d.InsertEvent(ctx, tx, aggregateID, pascalType, payload)
	}
	return event.InsertTx(ctx, tx, aggregateID, pascalType, payload)
}

// OrderService 订单聚合根编排（创建 / 合同签章 / 列表详情 / 取消 / 统计 / 运维）。
type OrderService struct {
	deps Deps
}

// NewOrderService 构造订单服务。
func NewOrderService(d Deps) *OrderService {
	return &OrderService{deps: d}
}

// PaymentCoordinator 支付裁决与收银台编排（OR4 统一裁决：详情 / latest / 收银台
// 取数 / 查单兜底共用同一实现；定金 / 尾款推进事务边界 OR6 / FF9）。
type PaymentCoordinator struct {
	deps Deps
}

// NewPaymentCoordinator 构造支付协调器。
func NewPaymentCoordinator(d Deps) *PaymentCoordinator {
	return &PaymentCoordinator{deps: d}
}

// CancelReentry 取消编排重入窄端口（SagaService worker 按 action 重入 OR7/OR8
// 完整幂等编排，而非只重放最后一个 RPC；由 OrderService 满足，避免循环依赖）。
type CancelReentry interface {
	ReenterCancel(ctx context.Context, orderID string, action model.SagaAction) error
}

// SagaService 补偿 worker 与人工重放（OR13 五类 action 分派 / OR20 ①）。
type SagaService struct {
	deps   Deps
	cancel CancelReentry
	pay    *PaymentCoordinator
}

// NewSagaService 构造补偿服务。
func NewSagaService(d Deps, cancel CancelReentry, pay *PaymentCoordinator) *SagaService {
	return &SagaService{deps: d, cancel: cancel, pay: pay}
}
