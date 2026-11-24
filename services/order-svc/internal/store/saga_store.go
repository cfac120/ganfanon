package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// UpsertSagaTx 插入补偿行；唯一键冲突上抛 ErrDuplicateSaga 由 service 转读复用
// （OR13：首次失败先按 (order_id,action,payment_biz_no) 查既有行并复用，
// UNIQUE 为并发兜底——不得 ON DUPLICATE 静默覆盖既有行的 attempts/status）。
// created_at / updated_at 由 service 以注入 Clock 的 UTC 时刻显式赋值（禁隐式 ON UPDATE）。
func (s *mysqlStore) UpsertSagaTx(ctx context.Context, tx *sql.Tx, row model.SagaCompensation) error {
	const q = `INSERT INTO saga_compensations (id, order_id, action, payment_biz_no, reason, attempts, status, next_retry_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := tx.ExecContext(ctx, q,
		row.ID, row.OrderID, row.Action, row.PaymentBizNo, row.Reason,
		row.Attempts, row.Status, row.NextRetryAt, row.CreatedAt, row.UpdatedAt)
	if err != nil {
		return classifyMySQLDuplicate(fmt.Errorf("store: insert saga: %w", err))
	}
	return nil
}

// MarkSagaAttemptTx OR13 每轮失败重试登记：attempts / next_retry_at（DB 侧
// DATE_ADD(NOW(3),指数退避)）/ reason 一条 UPDATE；updated_at 以注入 Clock 的 UTC
// 时刻另一条 UPDATE——同事务、分语句，不在同一 UPDATE 混用两套时钟。
func (s *mysqlStore) MarkSagaAttemptTx(ctx context.Context, tx *sql.Tx, id string, attempts int, retryDelay time.Duration, reason string, updatedAt time.Time) error {
	const q1 = `UPDATE saga_compensations SET attempts = ?, next_retry_at = DATE_ADD(NOW(3), INTERVAL ? MICROSECOND), reason = ? WHERE id = ?`
	if _, err := tx.ExecContext(ctx, q1, attempts, retryDelay.Microseconds(), reason, id); err != nil {
		return fmt.Errorf("store: saga attempt: %w", err)
	}
	const q2 = `UPDATE saga_compensations SET updated_at = ? WHERE id = ?`
	if _, err := tx.ExecContext(ctx, q2, updatedAt, id); err != nil {
		return fmt.Errorf("store: saga attempt updated_at: %w", err)
	}
	return nil
}

// MarkSagaTerminalTx 终态置位（SUCCEEDED / FAILED）：清 next_retry_at 退出扫描集，
// updated_at 同样以注入 Clock 分语句显式更新（OR13）。
func (s *mysqlStore) MarkSagaTerminalTx(ctx context.Context, tx *sql.Tx, id string, status model.SagaStatus, reason string, updatedAt time.Time) error {
	const q1 = `UPDATE saga_compensations SET status = ?, reason = ?, next_retry_at = NULL WHERE id = ?`
	if _, err := tx.ExecContext(ctx, q1, status, reason, id); err != nil {
		return fmt.Errorf("store: saga terminal: %w", err)
	}
	const q2 = `UPDATE saga_compensations SET updated_at = ? WHERE id = ?`
	if _, err := tx.ExecContext(ctx, q2, updatedAt, id); err != nil {
		return fmt.Errorf("store: saga terminal updated_at: %w", err)
	}
	return nil
}

// ReplaySagaTx OR20 ① 人工重放：原子置 status='RETRYING' / attempts=0 /
// next_retry_at=NOW(3)（DB 时钟，立即可被 leader 扫描），updated_at 注入 Clock
// 分语句；无状态守卫——重复重放结果相同（幂等）。affected=0 = id 不存在 → false。
func (s *mysqlStore) ReplaySagaTx(ctx context.Context, tx *sql.Tx, id string, updatedAt time.Time) (bool, error) {
	const q1 = `UPDATE saga_compensations SET status = 'RETRYING', attempts = 0, next_retry_at = NOW(3) WHERE id = ?`
	ok, err := execCAS(ctx, tx, q1, id)
	if err != nil || !ok {
		return ok, err
	}
	const q2 = `UPDATE saga_compensations SET updated_at = ? WHERE id = ?`
	if _, err := tx.ExecContext(ctx, q2, updatedAt, id); err != nil {
		return false, fmt.Errorf("store: saga replay updated_at: %w", err)
	}
	return true, nil
}

const sagaColumns = `id, order_id, action, payment_biz_no, reason, attempts, status, next_retry_at, created_at, updated_at`

// GetSagaByOrderActionTx 按唯一键读既有行（OR13：首次失败先查既有行并复用；
// 重复取消声明复用原 action 与 Saga 行续跑）。未命中 (nil,nil)。
func (s *mysqlStore) GetSagaByOrderActionTx(ctx context.Context, tx *sql.Tx, orderID string, action model.SagaAction, paymentBizNo string) (*model.SagaCompensation, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+sagaColumns+` FROM saga_compensations WHERE order_id = ? AND action = ? AND payment_biz_no = ?`, orderID, action, paymentBizNo)
	if err != nil {
		return nil, fmt.Errorf("store: get saga: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*sagaRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: get saga scan: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	r := list[0].toModel()
	return &r, nil
}

// GetSagaByID 按 id 读补偿行（OR20 ① 人工重放入口：先判存在再置 RETRYING，
// 并为审计提供 order_id）。未命中 (nil,nil)。
func (s *mysqlStore) GetSagaByID(ctx context.Context, id string) (*model.SagaCompensation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+sagaColumns+` FROM saga_compensations WHERE id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("store: get saga by id: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*sagaRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: get saga by id scan: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	r := list[0].toModel()
	return &r, nil
}

// ListDueSaga OR13 leader 扫描谓词：status='RETRYING' AND (next_retry_at IS NULL
// OR next_retry_at <= NOW(3))（DB 侧时钟）；到期先后排序，NULL（立即可重试）在前。
func (s *mysqlStore) ListDueSaga(ctx context.Context) ([]model.SagaCompensation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+sagaColumns+` FROM saga_compensations WHERE status = 'RETRYING' AND (next_retry_at IS NULL OR next_retry_at <= NOW(3)) ORDER BY next_retry_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list due saga: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*sagaRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: list due saga scan: %w", err)
	}
	items := make([]model.SagaCompensation, 0, len(list))
	for _, r := range list {
		items = append(items, r.toModel())
	}
	return items, nil
}
