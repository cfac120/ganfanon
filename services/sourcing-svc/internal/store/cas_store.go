package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// 状态推进 CAS（affected rows 决胜）——谓词形状为 S7 / S12 / S14 / S17 的权威口径：
//   - 选定只允许 UNDER_REVIEW 来源态（S12 / S14）；
//   - 取消允许三个非终态、SET 不含 supplier_id（保留中标方身份，S14 / S17）；
//   - #8 提醒为完整条件 CAS（id + status='OPEN' + notified IS NULL + deadline 窗口，S7）；
//   - 截止事务在行锁内复核 OPEN 且已到期（S7）。
// 均不自行提交事务；时间戳由 SQL NOW(3) 写入后回读（S2 口径，GC56 ④）。

// SaveSelectionTx 选定供应商（S11 / S12：写 supplier_id / selection_source / selected_at
// 并转 SUPPLIER_SELECTED；仅 UNDER_REVIEW 命中）。
func (s *mysqlStore) SaveSelectionTx(ctx context.Context, tx *sql.Tx, id, supplierID, source string) (bool, error) {
	const q = `UPDATE sourcing_requests SET supplier_id = ?, selection_source = ?, selected_at = NOW(3), status = 'SUPPLIER_SELECTED', updated_at = NOW(3) WHERE id = ? AND status = 'UNDER_REVIEW'`
	return execAffected(ctx, tx, q, supplierID, source, id)
}

// SaveCancellationTx 中止竞价（S17：写 cancelled_at / status=CANCELLED；
// 三个非终态为来源态；保留 supplier_id——释放以状态表达）。
func (s *mysqlStore) SaveCancellationTx(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	const q = `UPDATE sourcing_requests SET status = 'CANCELLED', cancelled_at = NOW(3), updated_at = NOW(3) WHERE id = ? AND status IN ('OPEN','UNDER_REVIEW','SUPPLIER_SELECTED')`
	return execAffected(ctx, tx, q, id)
}

// MarkQuoteDeadlineNotifiedTx #8 提醒幂等标记（S7 完整条件 CAS：
// 仅 affected=1 的调用方写 #8 Outbox；新旧 leader 重叠与多轮扫描以本 CAS 串行）。
func (s *mysqlStore) MarkQuoteDeadlineNotifiedTx(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	const q = `UPDATE sourcing_requests SET quote_deadline_notified_at = NOW(3), updated_at = NOW(3) ` +
		`WHERE id = ? AND status = 'OPEN' AND quote_deadline_notified_at IS NULL AND deadline BETWEEN NOW(3) AND DATE_ADD(NOW(3), INTERVAL 2 HOUR)`
	return execAffected(ctx, tx, q, id)
}

// SaveReviewResultTx 截止事务落结果（S7 / S9：quote_count / top3 / status='UNDER_REVIEW'
// 与 review Outbox 同事务原子写入；谓词复核 OPEN 且已到期，失败整体回滚保持 OPEN）。
func (s *mysqlStore) SaveReviewResultTx(ctx context.Context, tx *sql.Tx, id string, count int, top3 []model.RankedBid) (bool, error) {
	top3JSON, err := marshalJSON(top3)
	if err != nil {
		return false, err
	}
	const q = `UPDATE sourcing_requests SET quote_count = ?, top3 = ?, status = 'UNDER_REVIEW', updated_at = NOW(3) WHERE id = ? AND status = 'OPEN' AND deadline <= NOW(3)`
	return execAffected(ctx, tx, q, count, top3JSON, id)
}

// execAffected 执行 CAS UPDATE 并以 affected rows 判胜负。
func execAffected(ctx context.Context, tx *sql.Tx, q string, args ...any) (bool, error) {
	res, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return false, fmt.Errorf("store: cas exec: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: cas rows affected: %w", err)
	}
	return affected == 1, nil
}

// IsBidWindowOpenTx 锁行并复核报价窗口（S6）：status='OPEN' 且 deadline > NOW(3)——
// 谓词时间一律 DB 时钟（计划§2：报价/截止/选定/取消的谓词与 CAS 时间使用 DB NOW(3)，
// 避免应用与数据库时钟混用）。行缺失返回错误（邀约存在即寻源单必存在的不变量被破坏）。
func (s *mysqlStore) IsBidWindowOpenTx(ctx context.Context, tx *sql.Tx, sourcingID string) (bool, error) {
	var open bool
	if err := tx.QueryRowContext(ctx, `SELECT status = 'OPEN' AND deadline > NOW(3) FROM sourcing_requests WHERE id = ? FOR UPDATE`, sourcingID).Scan(&open); err != nil {
		if err == sql.ErrNoRows {
			return false, fmt.Errorf("store: bid window %s: sourcing row missing", sourcingID)
		}
		return false, fmt.Errorf("store: bid window %s: %w", sourcingID, err)
	}
	return open, nil
}
