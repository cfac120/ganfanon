// Package store 是 order-svc 的纯持久化层（GC25：store 只持久化）。
// 查询未命中返回 (nil, nil)；CAS 方法以 affected rows 返回 bool（不得把
// RowsAffected 错误当冲突）；Tx 写方法只使用调用方事务、不自行提交；
// 事务由 service 经 TxFunc（pkg/db.WithTx 适配）开启。
// 状态合法出边 map 只在 internal/order 一份（OR1）；本包的 atColumn→目标态
// 白名单是纯值映射，不是第二份状态机。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/go-sql-driver/mysql"
)

// 唯一冲突 sentinel——与 000001 的业务唯一键一一对应（O1 / OR16 / OR18 / PAY17 / OR13 / FF7）：
//   - ErrDuplicateIdempotencyKey：orders.uk_idempotency_key（OR16 并发双写以先提交者为准，后者转读）；
//   - ErrDuplicateOrderNo：orders.uk_order_no（OR18 撞号同连接续取重插）；
//   - ErrDuplicatePaymentPK：order_payments PRIMARY(order_id,payment_type,seq)（OR16 续跑复用台账行）；
//   - ErrDuplicatePaymentBizNo：order_payments.uk_biz_no（同一 biz_no 绝不派生第二张单）；
//   - ErrDuplicateSaga：saga_compensations.uk_order_action_biz（OR13 并发兜底，复用既有行）；
//   - ErrDuplicateShipping：shipping PRIMARY(order_id)（FF7 并发订舱，重读比对内容）。
//
// service 层以 errors.Is 分类命中；原始 *mysql.MySQLError 经双重 %w 保留可追溯。
var (
	ErrDuplicateIdempotencyKey = errors.New("order: duplicate orders.idempotency_key")
	ErrDuplicateOrderNo        = errors.New("order: duplicate orders.order_no")
	ErrDuplicatePaymentPK      = errors.New("order: duplicate order_payments(order_id,payment_type,seq)")
	ErrDuplicatePaymentBizNo   = errors.New("order: duplicate order_payments.biz_no")
	ErrDuplicateSaga           = errors.New("order: duplicate saga_compensations(order_id,action,payment_biz_no)")
	ErrDuplicateShipping       = errors.New("order: duplicate shipping.order_id")
)

// classifyMySQLDuplicate 把 MySQL 1062 按键名映射为业务 sentinel；
// 非 1062（含未知键名）原样返回——其他 DB 错误保留原始原因，不得伪装成业务未命中。
// MySQL 8.4 的 1062 消息键名带表前缀（如 'order_payments.uk_biz_no'）；
// PRIMARY 须按表限定匹配，避免 order_payments / shipping 两表 PK 混淆。
func classifyMySQLDuplicate(err error) error {
	var me *mysql.MySQLError
	if !errors.As(err, &me) || me.Number != 1062 {
		return err
	}
	switch {
	case strings.Contains(me.Message, "uk_idempotency_key"):
		return fmt.Errorf("%w: %w", ErrDuplicateIdempotencyKey, err)
	case strings.Contains(me.Message, "uk_order_no"):
		return fmt.Errorf("%w: %w", ErrDuplicateOrderNo, err)
	case strings.Contains(me.Message, "order_payments.PRIMARY"):
		return fmt.Errorf("%w: %w", ErrDuplicatePaymentPK, err)
	case strings.Contains(me.Message, "uk_biz_no"):
		return fmt.Errorf("%w: %w", ErrDuplicatePaymentBizNo, err)
	case strings.Contains(me.Message, "uk_order_action_biz"):
		return fmt.Errorf("%w: %w", ErrDuplicateSaga, err)
	case strings.Contains(me.Message, "shipping.PRIMARY"):
		return fmt.Errorf("%w: %w", ErrDuplicateShipping, err)
	default:
		return err
	}
}

// TxFunc 事务执行入口（pkg/db.WithTx 的适配签名；service 内一切跨行写操作经它编排，
// CR3 / OR6 / OR7 / FF9 的「业务写 + 事件同事务」边界由调用方保证）。
type TxFunc func(ctx context.Context, fn func(tx *sql.Tx) error) error

// NewTxFunc 构造委托 db.WithTx 的事务入口（计划组件②：TxFunc 委托 db.WithTx）。
func NewTxFunc(d *sql.DB) TxFunc {
	return func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, d, fn)
	}
}

// mysqlStore 聚合实现（ST10：单一大接口，不拆存储微接口；
// service 测试以嵌入接口 + 覆写方法构造 mock）。
type mysqlStore struct {
	db *sql.DB
}

// NewMySQLStore 构造 order_db 的 MySQL store 实现。
func NewMySQLStore(d *sql.DB) Store {
	return &mysqlStore{db: d}
}

// Store 是 order_db 的单一聚合持久化接口（ST10 / 计划组件②主端口 + 按需求增补端口）。
// 增补端口逐条挂钩：CR4⑥/OR17（MarkPrepared）、CR5/OR7（签章写入/清空）、
// OR7（FinalizeCancellation）、OR15（AssignInspector）、EV1/EV2（选定三方法）、
// OR20③（FinishStuckOrder）、OR4/OR13（事务内台账遍历与 Saga 终态）、
// FF2/FF5/FF7/FF8（进度/质检/shipping/media Tx 写入）、OR20（三类运维分页列表）。
type Store interface {
	// —— 订单行与幂等 ——
	GetOrder(ctx context.Context, id string) (*model.Order, error)
	GetOrderTx(ctx context.Context, tx *sql.Tx, id string, lock bool) (*model.Order, error)
	GetOrderByIdempotencyKey(ctx context.Context, key string) (*model.Order, error)
	InsertOrderWithItemsTx(ctx context.Context, tx *sql.Tx, order *model.Order, items []model.OrderItem) error
	ListOrders(ctx context.Context, f model.OrderListFilter) ([]model.Order, int64, error)
	GetOrderDetail(ctx context.Context, id string) (*model.OrderDetail, error)

	// —— 状态推进与关键更新 CAS（OR14：除取消声明与最终取消外均要求 cancel_requested_at IS NULL）——
	AdvanceOrderTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int, atColumn string) (bool, error)
	MarkPreparedTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error)
	WriteContractSignedAtTx(ctx context.Context, tx *sql.Tx, id string, version int, signedAt time.Time) (bool, error)
	ClearContractSignedAtTx(ctx context.Context, tx *sql.Tx, id string) error
	DeclareCancellationTx(ctx context.Context, tx *sql.Tx, id string, version int, action model.SagaAction) (bool, error)
	FinalizeCancellationTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error)
	AssignInspectorTx(ctx context.Context, tx *sql.Tx, id string, version int, inspectorID string) (bool, error)
	SaveSupplierSelectionTx(ctx context.Context, tx *sql.Tx, id string, version int, supplierID string, leadDays *int, selectedAt time.Time) (bool, error)
	PersistSelectionFactsTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int, supplierID string, leadDays *int, selectedAt time.Time) (bool, error)
	AdvanceSourcingToSelectedTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error)
	FinishStuckOrderTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error)

	// —— 支付台账（O1 order_payments；先写台账再建单，权威仍是 payment-svc）——
	ListPayments(ctx context.Context, orderID string, kind model.PaymentType) ([]model.PaymentRef, error)
	InsertPaymentTx(ctx context.Context, tx *sql.Tx, row model.PaymentRef) error
	UpdatePaymentByBizNoTx(ctx context.Context, tx *sql.Tx, row model.PaymentRef) error
	MarkPaymentRefundedReportedTx(ctx context.Context, tx *sql.Tx, orderID, bizNo string) (bool, error)
	DeletePendingPaymentTx(ctx context.Context, tx *sql.Tx, orderID string, kind model.PaymentType, seq int) error

	// —— DB 降级序号（OR18：同连接 INSERT ... LAST_INSERT_ID，首插显式回读 seq=1）——
	NextDBSequenceTx(ctx context.Context, tx *sql.Tx, day string) (uint64, error)

	// —— Saga 补偿（OR13：扫描谓词 / 退避 / 终态 / 人工重放）——
	GetSagaByOrderActionTx(ctx context.Context, tx *sql.Tx, orderID string, action model.SagaAction, paymentBizNo string) (*model.SagaCompensation, error)
	GetSagaByID(ctx context.Context, id string) (*model.SagaCompensation, error)
	ListDueSaga(ctx context.Context) ([]model.SagaCompensation, error)
	UpsertSagaTx(ctx context.Context, tx *sql.Tx, row model.SagaCompensation) error
	MarkSagaAttemptTx(ctx context.Context, tx *sql.Tx, id string, attempts int, retryDelay time.Duration, reason string, updatedAt time.Time) error
	MarkSagaTerminalTx(ctx context.Context, tx *sql.Tx, id string, status model.SagaStatus, reason string, updatedAt time.Time) error
	ReplaySagaTx(ctx context.Context, tx *sql.Tx, id string, updatedAt time.Time) (bool, error)

	// —— 履约写入（FF1–FF8；质检判重须先 GetOrderTx(lock=true) 锁订单行再读最新一条）——
	InsertProgressTx(ctx context.Context, tx *sql.Tx, row model.FulfillmentProgress) error
	InsertQCReportTx(ctx context.Context, tx *sql.Tx, row model.QCReport) error
	GetLatestQCReportTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.QCReport, error)
	InsertShippingTx(ctx context.Context, tx *sql.Tx, row model.Shipping) error
	GetShippingTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.Shipping, error)
	TouchOrderTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int) (bool, error)
	UpdateShippingBLTx(ctx context.Context, tx *sql.Tx, orderID string, blObjectKey string) error

	// —— 媒体登记（FF8 / GC29a：purpose 与归属唯一依据；首次判定 / 24h 清理 CAS 认领）——
	InsertMediaTx(ctx context.Context, tx *sql.Tx, row model.OrderMedia) error
	GetMedia(ctx context.Context, objectKey string) (*model.OrderMedia, error)
	JudgeMediaTx(ctx context.Context, tx *sql.Tx, objectKey string, usable bool, judgedAt time.Time) (bool, error)
	ListMediaCleanupCandidates(ctx context.Context, limit int) ([]model.OrderMedia, error)
	ClaimMediaCleanupTx(ctx context.Context, tx *sql.Tx, objectKey string) (bool, error)
	DeleteMediaTx(ctx context.Context, tx *sql.Tx, objectKey string) error
	ClearMediaCleanupClaimTx(ctx context.Context, tx *sql.Tx, objectKey string) error

	// —— 统计与运维（OR10 / OR20 / EV8）——
	AggregateOrderStats(ctx context.Context, f model.StatsFilter) (model.OrderStats, error)
	ListStuckOrders(ctx context.Context, quoteWindow time.Duration) ([]model.StuckOrder, error)
	ListStuckOrdersPaged(ctx context.Context, page, pageSize int) ([]model.StuckOrder, int64, error)
	ListSagaOps(ctx context.Context, page, pageSize int, status string) ([]model.SagaOpsItem, int64, error)
	ListReopenExhausted(ctx context.Context, page, pageSize int) ([]model.ReopenExhaustedItem, int64, error)
	ListDeadLetters(ctx context.Context, page, pageSize int) ([]model.DeadLetterItem, int64, error)
	GetPublishDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error)
	GetConsumeDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error)
}
