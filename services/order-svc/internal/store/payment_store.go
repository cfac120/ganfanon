package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// InsertPaymentTx 预插台账行（O1：创建支付单前先写台账，写失败即不调 CreatePayment）。
// PK 冲突 = 已写（OR16 续跑复用行，继续调 CreatePayment 由 payment-svc 幂等返回原单）；
// biz_no 冲突 = 同一 biz_no 绝不派生第二张单（PAY17）。
func (s *mysqlStore) InsertPaymentTx(ctx context.Context, tx *sql.Tx, row model.PaymentRef) error {
	const q = `INSERT INTO order_payments (order_id, payment_type, seq, biz_no, payment_no, status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`
	_, err := tx.ExecContext(ctx, q,
		row.OrderID, row.PaymentType, row.Seq, row.BizNo, row.PaymentNo, row.Status, row.CreatedAt)
	if err != nil {
		return classifyMySQLDuplicate(fmt.Errorf("store: insert payment ref: %w", err))
	}
	return nil
}

const paymentColumns = `order_id, payment_type, seq, biz_no, payment_no, status, created_at`

// ListPayments 台账遍历（OR4 / OR7：该 (order_id,payment_type) 全部行、不只最大 seq；
// 按 seq ASC 稳定输出）。
func (s *mysqlStore) ListPayments(ctx context.Context, orderID string, kind model.PaymentType) ([]model.PaymentRef, error) {
	return listPayments(ctx, s.db, orderID, kind)
}

func listPayments(ctx context.Context, q querier, orderID string, kind model.PaymentType) ([]model.PaymentRef, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+paymentColumns+` FROM order_payments WHERE order_id = ? AND payment_type = ? ORDER BY seq ASC`, orderID, kind)
	if err != nil {
		return nil, fmt.Errorf("store: list payments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*paymentRefRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: list payments scan: %w", err)
	}
	items := make([]model.PaymentRef, 0, len(list))
	for _, r := range list {
		items = append(items, r.toModel())
	}
	return items, nil
}

// ErrNoLegalTransition 台账目标态与当前态无合法出边（终态防回退守卫，O1 更新点②）；
// 调用方需按业务裁决（如 CANCELLED 后迟到 SUCCESS 仍走 OR13③ 退款）时用 errors.Is 识别。
var ErrNoLegalTransition = errors.New("store: no legal transition")

// UpdatePaymentByBizNoTx 按合法出边 CAS 回写台账。payment_no 为 NULL 时保留原值，
// 避免仅有 biz_no 的迟到事件清空已受理支付号；目标行不存在或状态出边非法均报错。
func (s *mysqlStore) UpdatePaymentByBizNoTx(ctx context.Context, tx *sql.Tx, row model.PaymentRef) error {
	var from string
	switch row.Status {
	case model.PaymentInit:
		from = `'INIT'`
	case model.PaymentSuccess:
		from = `'INIT', 'FAILED', 'SUCCESS'`
	case model.PaymentFailed:
		from = `'INIT', 'FAILED'`
	case model.PaymentClosed:
		from = `'INIT', 'FAILED', 'CLOSED'`
	case model.PaymentRefunded:
		// 权威查单可能一次性揭示此前漏收的 SUCCESS 与 REFUNDED；允许从任意本地旧态调和。
		from = `'INIT', 'FAILED', 'SUCCESS', 'CLOSED', 'REFUNDED'`
	default:
		return fmt.Errorf("store: update payment by biz_no: invalid target status %q", row.Status)
	}
	q := `UPDATE order_payments SET payment_no = COALESCE(?, payment_no), status = ? WHERE biz_no = ? AND status IN (` + from + `)`
	res, err := tx.ExecContext(ctx, q, row.PaymentNo, row.Status, row.BizNo)
	if err != nil {
		return fmt.Errorf("store: update payment by biz_no: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update payment by biz_no rows affected: %w", err)
	}
	if n == 1 {
		return nil
	}
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM order_payments WHERE biz_no = ?`, row.BizNo).Scan(&current); err != nil {
		return fmt.Errorf("store: update payment by biz_no readback: %w", err)
	}
	if current == string(row.Status) || (row.Status == model.PaymentSuccess && current == string(model.PaymentRefunded)) {
		return nil
	}
	return fmt.Errorf("store: update payment by biz_no: %w for %q from %q to %q", ErrNoLegalTransition, row.BizNo, current, row.Status)
}

// MarkPaymentRefundedReportedTx 仅首次将台账转为 REFUNDED 时返回 true。
// 支付原语幂等成功后，重复路径不得重复记自动退款指标与审计。
func (s *mysqlStore) MarkPaymentRefundedReportedTx(ctx context.Context, tx *sql.Tx, orderID, bizNo string) (bool, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE order_payments SET status = 'REFUNDED' WHERE order_id = ? AND biz_no = ? AND status IN ('INIT','FAILED','SUCCESS','CLOSED')`,
		orderID, bizNo)
	if err != nil {
		return false, fmt.Errorf("store: mark payment refunded reported: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, fmt.Errorf("store: mark payment refunded reported rows affected: %w", err)
	} else if n == 1 {
		return true, nil
	}
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM order_payments WHERE order_id = ? AND biz_no = ?`, orderID, bizNo).Scan(&current); err != nil {
		return false, fmt.Errorf("store: mark payment refunded reported readback: %w", err)
	}
	if current == string(model.PaymentRefunded) {
		return false, nil
	}
	return false, fmt.Errorf("store: mark payment refunded reported: %w", ErrNoLegalTransition)
}

// DeletePendingPaymentTx 预插未受理行清理（O1：reopen_rejected 删本次 seq+1 行 /
// 确定性准入拒绝删预插行）：仅 payment_no IS NULL 的行可删，已受理行绝不误删。
func (s *mysqlStore) DeletePendingPaymentTx(ctx context.Context, tx *sql.Tx, orderID string, kind model.PaymentType, seq int) error {
	const q = `DELETE FROM order_payments WHERE order_id = ? AND payment_type = ? AND seq = ? AND payment_no IS NULL`
	if _, err := tx.ExecContext(ctx, q, orderID, kind, seq); err != nil {
		return fmt.Errorf("store: delete pending payment: %w", err)
	}
	return nil
}
