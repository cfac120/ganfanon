// Package store 是 payment-svc 的纯持久化层（GC25：store 只持久化）。
// 查询未命中返回 (nil, nil)；CAS 方法返回 affected rows；事务由 service 经
// pkg/db.WithTx 开启，store 不自行提交事务。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/go-sql-driver/mysql"
)

// 唯一冲突 sentinel——与 000001 的三个交易唯一索引 + 一个退款唯一索引一一对应（PAY5 ③）。
// service 层以 errors.Is 分类命中（PAY5 ②）与组合冲突 Aborted（PAY17）。
var (
	ErrDuplicateBizNo     = errors.New("payment: duplicate transactions.biz_no")
	ErrDuplicatePaymentNo = errors.New("payment: duplicate transactions.payment_no")
	ErrDuplicateSeq       = errors.New("payment: duplicate transactions(order_id, payment_type, seq)")
	ErrDuplicateRefundNo  = errors.New("payment: duplicate refunds.refund_no")
)

// IsConcurrentTxConflict 判定事务因并发锁竞争被 InnoDB 回滚（1213 死锁 / 1205 锁等待超时）。
// PAY17：并发组合 (order_id, payment_type, seq) 冲突的落败方须返回 Aborted，供 order-svc
// 重读台账与最新支付单后由业务层重新决策；不得笼统映射 Unavailable——CreatePayment
// 按弹性表永不标记 WithRetryable，Unavailable 会让创建直接失败且不触发业务层重读。
func IsConcurrentTxConflict(err error) bool {
	var me *mysql.MySQLError
	if !errors.As(err, &me) {
		return false
	}
	return me.Number == 1213 || me.Number == 1205
}

// classifyMySQLDuplicate 把 MySQL 1062 按索引名映射为业务 sentinel；
// 非 1062（含未知索引名）原样返回——其他 DB 错误保留原始原因，不得伪装成业务未命中。
func classifyMySQLDuplicate(err error) error {
	var me *mysql.MySQLError
	if !errors.As(err, &me) || me.Number != 1062 {
		return err
	}
	switch {
	case strings.Contains(me.Message, "uk_transactions_biz_no"):
		return fmt.Errorf("%w: %w", ErrDuplicateBizNo, err)
	case strings.Contains(me.Message, "uk_transactions_payment_no"):
		return fmt.Errorf("%w: %w", ErrDuplicatePaymentNo, err)
	case strings.Contains(me.Message, "uk_transactions_order_type_seq"):
		return fmt.Errorf("%w: %w", ErrDuplicateSeq, err)
	case strings.Contains(me.Message, "uk_refunds_refund_no"):
		return fmt.Errorf("%w: %w", ErrDuplicateRefundNo, err)
	default:
		return err
	}
}

const transactionColumns = `id, biz_no, seq, payment_no, trade_no, order_id, amount, currency_code, payment_type, payment_method, status, expire_at, created_at`

const refundColumns = `id, refund_no, biz_no, amount, reason, idempotency_key, created_at`

// Store 是 payment_db 的单一聚合持久化接口（ST10）。
type Store interface {
	FindByBizNo(ctx context.Context, bizNo string) (*model.Transaction, error)
	FindByPaymentNo(ctx context.Context, paymentNo string) (*model.Transaction, error)
	FindLatestByOrderType(ctx context.Context, orderID, paymentType string) (*model.Transaction, error)
	FindByBizNoForUpdate(ctx context.Context, tx *sql.Tx, bizNo string) (*model.Transaction, error)
	FindByPaymentNoForUpdate(ctx context.Context, tx *sql.Tx, paymentNo string) (*model.Transaction, error)
	FindLatestForUpdate(ctx context.Context, tx *sql.Tx, orderID, paymentType string) (*model.Transaction, error)
	CountByOrderTypeTx(ctx context.Context, tx *sql.Tx, orderID, paymentType string) (int, error)
	InsertTransaction(ctx context.Context, tx *sql.Tx, record *model.Transaction) error
	MarkPaymentSuccessTx(ctx context.Context, tx *sql.Tx, paymentNo, tradeNo string) (bool, error)
	MarkPaymentFailedTx(ctx context.Context, tx *sql.Tx, paymentNo string) (bool, error)
	ClosePayment(ctx context.Context, paymentNo string) (bool, error)

	FindRefundByNo(ctx context.Context, refundNo string) (*model.Refund, error)
	FindRefundByNoTx(ctx context.Context, tx *sql.Tx, refundNo string) (*model.Refund, error)
	FindRefundByBizNo(ctx context.Context, bizNo string) (*model.Refund, error)
	FindRefundByBizNoTx(ctx context.Context, tx *sql.Tx, bizNo string) (*model.Refund, error)
	InsertRefund(ctx context.Context, tx *sql.Tx, record *model.Refund) error
	MarkRefundedTx(ctx context.Context, tx *sql.Tx, transactionID uint64) (bool, error)
	AggregateStats(ctx context.Context, filter model.StatsFilter) (model.PaymentStats, error)
}

type mysqlStore struct {
	db *sql.DB
}

// NewMySQLStore 构造 MySQL 实现。
func NewMySQLStore(database *sql.DB) Store {
	return &mysqlStore{db: database}
}

// scanOne 用 pkg/db.ScanRows 把首行扫进结构体（多列 struct 扫描的共享口径）；
// 无行返回 (nil, nil)，sql.ErrNoRows 不外漏。
func scanOne[T any](rows *sql.Rows) (*T, error) {
	defer func() { _ = rows.Close() }()
	var results []*T
	if err := db.ScanRows(rows, &results); err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// querier 是 *sql.DB 与 *sql.Tx 的公共查询面（Find* 共用）。
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// queryOne 执行单行查询并按统一口径包装错误：查询与扫描失败一律带 what 前缀。
func queryOne[T any](ctx context.Context, q querier, what, query string, args ...any) (*T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("payment: %s: %w", what, err)
	}
	t, err := scanOne[T](rows)
	if err != nil {
		return nil, fmt.Errorf("payment: %s: %w", what, err)
	}
	return t, nil
}

func (s *mysqlStore) FindByBizNo(ctx context.Context, bizNo string) (*model.Transaction, error) {
	return queryOne[model.Transaction](ctx, s.db, "find transaction by biz_no",
		"SELECT "+transactionColumns+" FROM transactions WHERE biz_no = ?", bizNo)
}

func (s *mysqlStore) FindByPaymentNo(ctx context.Context, paymentNo string) (*model.Transaction, error) {
	return queryOne[model.Transaction](ctx, s.db, "find transaction by payment_no",
		"SELECT "+transactionColumns+" FROM transactions WHERE payment_no = ?", paymentNo)
}

// FindLatestByOrderType 按 seq 倒序取一行（PAY17 准入与 PAY6 最新 seq 判定的数据源）。
func (s *mysqlStore) FindLatestByOrderType(ctx context.Context, orderID, paymentType string) (*model.Transaction, error) {
	return queryOne[model.Transaction](ctx, s.db, "find latest transaction",
		"SELECT "+transactionColumns+" FROM transactions WHERE order_id = ? AND payment_type = ? ORDER BY seq DESC LIMIT 1",
		orderID, paymentType)
}

func (s *mysqlStore) FindByBizNoForUpdate(ctx context.Context, tx *sql.Tx, bizNo string) (*model.Transaction, error) {
	return queryOne[model.Transaction](ctx, tx, "find transaction by biz_no for update",
		"SELECT "+transactionColumns+" FROM transactions WHERE biz_no = ? FOR UPDATE", bizNo)
}

func (s *mysqlStore) FindByPaymentNoForUpdate(ctx context.Context, tx *sql.Tx, paymentNo string) (*model.Transaction, error) {
	return queryOne[model.Transaction](ctx, tx, "find transaction by payment_no for update",
		"SELECT "+transactionColumns+" FROM transactions WHERE payment_no = ? FOR UPDATE", paymentNo)
}

func (s *mysqlStore) FindLatestForUpdate(ctx context.Context, tx *sql.Tx, orderID, paymentType string) (*model.Transaction, error) {
	return queryOne[model.Transaction](ctx, tx, "find latest transaction for update",
		"SELECT "+transactionColumns+" FROM transactions WHERE order_id = ? AND payment_type = ? ORDER BY seq DESC LIMIT 1 FOR UPDATE",
		orderID, paymentType)
}

// CountByOrderTypeTx 统计同 (order_id, payment_type) 的累计张数（PAY17 上限 5 判据）。
func (s *mysqlStore) CountByOrderTypeTx(ctx context.Context, tx *sql.Tx, orderID, paymentType string) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM transactions WHERE order_id = ? AND payment_type = ?",
		orderID, paymentType).Scan(&n); err != nil {
		return 0, fmt.Errorf("payment: count transactions by order type: %w", err)
	}
	return n, nil
}

func (s *mysqlStore) InsertTransaction(ctx context.Context, tx *sql.Tx, record *model.Transaction) error {
	if _, err := db.InsertRow(ctx, tx, "transactions", record); err != nil {
		return classifyMySQLDuplicate(fmt.Errorf("payment: insert transaction: %w", err))
	}
	return nil
}

// MarkPaymentSuccessTx 在调用方事务内条件更新落 SUCCESS + trade_no；只匹配 INIT/FAILED（PAY6）。
func (s *mysqlStore) MarkPaymentSuccessTx(ctx context.Context, tx *sql.Tx, paymentNo, tradeNo string) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"UPDATE transactions SET status = 'SUCCESS', trade_no = ? WHERE payment_no = ? AND status IN ('INIT','FAILED')",
		tradeNo, paymentNo)
	if err != nil {
		return false, fmt.Errorf("payment: mark payment success: %w", err)
	}
	return affectedOne(res)
}

// MarkPaymentFailedTx 在调用方事务内条件更新落 FAILED（非终态，可同单重试，PAY16）；只匹配 INIT/FAILED。
func (s *mysqlStore) MarkPaymentFailedTx(ctx context.Context, tx *sql.Tx, paymentNo string) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"UPDATE transactions SET status = 'FAILED' WHERE payment_no = ? AND status IN ('INIT','FAILED')",
		paymentNo)
	if err != nil {
		return false, fmt.Errorf("payment: mark payment failed: %w", err)
	}
	return affectedOne(res)
}

// ClosePayment 关单 CAS 只匹配 INIT——绝不覆盖 SUCCESS（PAY12 / PAY16）。
func (s *mysqlStore) ClosePayment(ctx context.Context, paymentNo string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		"UPDATE transactions SET status = 'CLOSED' WHERE payment_no = ? AND status = 'INIT'",
		paymentNo)
	if err != nil {
		return false, fmt.Errorf("payment: close payment: %w", err)
	}
	return affectedOne(res)
}

// MarkRefundedTx 退款落库后置原单 REFUNDED；只匹配 SUCCESS（PAY8 / PAY16）。
func (s *mysqlStore) MarkRefundedTx(ctx context.Context, tx *sql.Tx, transactionID uint64) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"UPDATE transactions SET status = 'REFUNDED' WHERE id = ? AND status = 'SUCCESS'",
		transactionID)
	if err != nil {
		return false, fmt.Errorf("payment: mark refunded: %w", err)
	}
	return affectedOne(res)
}

func affectedOne(res sql.Result) (bool, error) {
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("payment: rows affected: %w", err)
	}
	return n == 1, nil
}

func (s *mysqlStore) FindRefundByNo(ctx context.Context, refundNo string) (*model.Refund, error) {
	return queryOne[model.Refund](ctx, s.db, "find refund by refund_no",
		"SELECT "+refundColumns+" FROM refunds WHERE refund_no = ?", refundNo)
}

func (s *mysqlStore) FindRefundByNoTx(ctx context.Context, tx *sql.Tx, refundNo string) (*model.Refund, error) {
	return queryOne[model.Refund](ctx, tx, "find refund by refund_no in tx",
		"SELECT "+refundColumns+" FROM refunds WHERE refund_no = ?", refundNo)
}

// FindRefundByBizNo 只要求“存在任意一行”（PAY7 第二道防线），
// 不得给 refunds.biz_no 暗中加 UNIQUE。
func (s *mysqlStore) FindRefundByBizNo(ctx context.Context, bizNo string) (*model.Refund, error) {
	return queryOne[model.Refund](ctx, s.db, "find refund by biz_no",
		"SELECT "+refundColumns+" FROM refunds WHERE biz_no = ? LIMIT 1", bizNo)
}

func (s *mysqlStore) FindRefundByBizNoTx(ctx context.Context, tx *sql.Tx, bizNo string) (*model.Refund, error) {
	return queryOne[model.Refund](ctx, tx, "find refund by biz_no in tx",
		"SELECT "+refundColumns+" FROM refunds WHERE biz_no = ? LIMIT 1", bizNo)
}

func (s *mysqlStore) InsertRefund(ctx context.Context, tx *sql.Tx, record *model.Refund) error {
	if _, err := db.InsertRow(ctx, tx, "refunds", record); err != nil {
		return classifyMySQLDuplicate(fmt.Errorf("payment: insert refund: %w", err))
	}
	return nil
}
