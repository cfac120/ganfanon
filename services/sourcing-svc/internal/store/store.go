// Package store 是 sourcing-svc 的纯持久化层（GC25：store 只持久化）。
// 查询未命中返回 (nil, nil)；CAS 方法以 affected rows 返回 bool；
// 写方法只接收调用方事务、不自行提交；事务由 service 经 pkg/db.WithTx 开启。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/go-sql-driver/mysql"
)

// 唯一冲突 sentinel——与 000001 的两个业务唯一索引一一对应（S1）：
//   - ErrDuplicateOrderID：sourcing_requests.uk_order_id（S2 一订单一寻源单的业务幂等兜底）；
//   - ErrDuplicateBid：bids.uk_sourcing_supplier（S6 同供应商重复报价 upsert 的业务幂等兜底）。
//
// service 层以 errors.Is 分类命中（S2 语义比较 / S6 upsert 判定）。
var (
	ErrDuplicateOrderID = errors.New("sourcing: duplicate sourcing_requests.order_id")
	ErrDuplicateBid     = errors.New("sourcing: duplicate bids(sourcing_id, supplier_id)")
)

// classifyMySQLDuplicate 把 MySQL 1062 按索引名映射为业务 sentinel；
// 非 1062（含未知索引名）原样返回——其他 DB 错误保留原始原因，不得伪装成业务未命中。
func classifyMySQLDuplicate(err error) error {
	var me *mysql.MySQLError
	if !errors.As(err, &me) || me.Number != 1062 {
		return err
	}
	switch {
	case strings.Contains(me.Message, "uk_order_id"):
		return fmt.Errorf("%w: %w", ErrDuplicateOrderID, err)
	case strings.Contains(me.Message, "uk_sourcing_supplier"):
		return fmt.Errorf("%w: %w", ErrDuplicateBid, err)
	default:
		return err
	}
}

// mysqlStore 聚合实现（ST10：单一大接口，service 测试以嵌入接口 + 覆写方法构造 mock）。
type mysqlStore struct {
	db *sql.DB
}

// NewMySQLStore 构造 MySQL store 实现。
func NewMySQLStore(db *sql.DB) Store {
	return &mysqlStore{db: db}
}

// Store 是 sourcing_db 的单一聚合持久化接口（ST10 / 计划组件②签名）。
type Store interface {
	// 寻源单行与取消墓碑
	GetSourcingByIDTx(ctx context.Context, tx *sql.Tx, id string, forUpdate bool) (*model.SourcingRequest, error)
	GetSourcingByOrderIDTx(ctx context.Context, tx *sql.Tx, orderID string, forUpdate bool) (*model.SourcingRequest, error)
	InsertSourcingTx(ctx context.Context, tx *sql.Tx, row *model.SourcingRequest, quoteWindow time.Duration) error
	HasCancelledOrderTx(ctx context.Context, tx *sql.Tx, orderID string) (bool, error)
	InsertCancelledOrderTx(ctx context.Context, tx *sql.Tx, orderID string, at time.Time) error

	// 报价（S6 upsert）
	UpsertBidTx(ctx context.Context, tx *sql.Tx, bid *model.Bid) (inserted bool, err error)

	// 状态推进 CAS（截止 / 选定 / 取消，affected rows 决胜）
	MarkQuoteDeadlineNotifiedTx(ctx context.Context, tx *sql.Tx, id string) (bool, error)
	SaveReviewResultTx(ctx context.Context, tx *sql.Tx, id string, count int, top3 []model.RankedBid) (bool, error)
	SaveSelectionTx(ctx context.Context, tx *sql.Tx, id, supplierID, source string) (bool, error)
	SaveCancellationTx(ctx context.Context, tx *sql.Tx, id string) (bool, error)

	// 匹配、邀约与副本
	ListActiveSupplierCapabilitiesTx(ctx context.Context, tx *sql.Tx) ([]model.SupplierCapability, error)
	InsertInvitationsTx(ctx context.Context, tx *sql.Tx, sourcingID string, supplierIDs []string, at time.Time) error
	ListInvitationSupplierIDs(ctx context.Context, sourcingID string) ([]string, error)
	IsInvited(ctx context.Context, sourcingID, supplierID string) (bool, error)
	IsInvitedOrSelected(ctx context.Context, sourcingID, supplierID string) (bool, error)
	UpsertSupplierTx(ctx context.Context, tx *sql.Tx, supplier model.Supplier) error
	UpsertSupplierTagTx(ctx context.Context, tx *sql.Tx, tag model.SupplierTag) error
	UpsertSupplierTagsTx(ctx context.Context, tx *sql.Tx, tags []model.SupplierTag) error
	DeleteSupplierTagTx(ctx context.Context, tx *sql.Tx, supplierID, category string) error
	DeleteAllSupplierTagsTx(ctx context.Context, tx *sql.Tx, supplierID string) error
	ListActiveSuppliers(ctx context.Context, page, pageSize int) ([]model.Supplier, int64, error)
	GetActiveSupplierByIDTx(ctx context.Context, tx *sql.Tx, supplierID string) (*model.Supplier, error)

	// 报价查询与截止扫描
	GetBidTx(ctx context.Context, tx *sql.Tx, sourcingID, supplierID string, forUpdate bool) (*model.Bid, error)
	ListBidsBySourcingTx(ctx context.Context, tx *sql.Tx, sourcingID string) ([]model.Bid, error)
	ListBidsBySupplier(ctx context.Context, supplierID string, win *bool, page, pageSize int) ([]model.SupplierBid, int64, error)
	ListDeadlineReminderCandidates(ctx context.Context, afterDeadline time.Time, afterID string, limit int) ([]model.SourcingRequest, error)
	ListDueSourcing(ctx context.Context, afterDeadline time.Time, afterID string, limit int) ([]model.SourcingRequest, error)

	// 查询、统计与死信
	IsBidWindowOpenTx(ctx context.Context, tx *sql.Tx, sourcingID string) (bool, error)
	CountOrphanBids(ctx context.Context, from, to *time.Time) (int64, error)
	ListSourcing(ctx context.Context, filter model.SourcingListFilter) ([]model.SourcingListItem, int64, error)
	AggregateDashboardStats(ctx context.Context, filter model.StatsFilter) (model.DashboardStats, error)
	ListSupplierDistribution(ctx context.Context) ([]model.CategoryCount, error)
	ListSupplierBidStats(ctx context.Context, filter model.SupplierStatsFilter) ([]model.SupplierBidStats, error)
	ListDeadLetters(ctx context.Context, page, pageSize int) ([]model.DeadLetterItem, int64, error)
	GetPublishDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error)
	GetConsumeDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error)
}

// IsMySQLDuplicate 判定错误为 MySQL 1062 唯一键冲突（供 service 侧死信重放等
// 非本包分类场景使用；业务唯一键分类仍走 classifyMySQLDuplicate 的 sentinel）。
func IsMySQLDuplicate(err error) bool {
	var me *mysql.MySQLError
	if !errors.As(err, &me) {
		return false
	}
	return me.Number == 1062
}
