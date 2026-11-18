package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// sourcingRequestColumns 完整 17 列（S1 权威清单；详情 / 锁读 / 候选扫描共用）。
const sourcingRequestColumns = `id, order_id, status, deadline, quote_deadline_notified_at, sales_id, categories, items, quality_standard, ` +
	`supplier_id, selection_source, quote_count, top3, selected_at, cancelled_at, created_at, updated_at`

// InsertSourcingTx 插入寻源单行（17 列全量显式赋值；top3 生成阶段恒 NULL）。
// created_at / updated_at / deadline 共用同一条语句的 DB NOW(3)，避免应用与 DB 时钟偏移改变报价窗口。
// 撞 UNIQUE(order_id) 由 classifyMySQLDuplicate 映射为 ErrDuplicateOrderID（S2 业务幂等兜底）。
func (s *mysqlStore) InsertSourcingTx(ctx context.Context, tx *sql.Tx, row *model.SourcingRequest, quoteWindow time.Duration) error {
	categories, err := marshalJSON(row.Categories)
	if err != nil {
		return err
	}
	items, err := marshalJSON(row.Items)
	if err != nil {
		return err
	}
	if quoteWindow <= 0 {
		return fmt.Errorf("store: insert sourcing %s: quote window must be positive", row.ID)
	}
	const q = `INSERT INTO sourcing_requests (` + sourcingRequestColumns + `) VALUES (?, ?, ?, DATE_ADD(NOW(3), INTERVAL ? MICROSECOND), ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, NOW(3), NOW(3))`
	if _, err := tx.ExecContext(ctx, q,
		row.ID, row.OrderID, row.Status, quoteWindow.Microseconds(),
		row.QuoteDeadlineNotifiedAt, row.SalesID,
		categories, items, row.QualityStandard,
		row.SupplierID, row.SelectionSource, row.QuoteCount,
		row.SelectedAt, row.CancelledAt,
	); err != nil {
		return classifyMySQLDuplicate(fmt.Errorf("store: insert sourcing %s: %w", row.ID, err))
	}
	return nil
}

// GetSourcingByIDTx 按主键读寻源单（未命中 (nil, nil)；forUpdate 供选定 / 截止 / 取消串行行锁）。
func (s *mysqlStore) GetSourcingByIDTx(ctx context.Context, tx *sql.Tx, id string, forUpdate bool) (*model.SourcingRequest, error) {
	q := `SELECT ` + sourcingRequestColumns + ` FROM sourcing_requests WHERE id = ?`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	row := &SourcingRequestRow{}
	if err := tx.QueryRowContext(ctx, q, id).Scan(
		&row.ID, &row.OrderID, &row.Status, &row.Deadline, &row.QuoteDeadlineNotifiedAt,
		&row.SalesID, &row.Categories, &row.Items, &row.QualityStandard,
		&row.SupplierID, &row.SelectionSource, &row.QuoteCount, &row.Top3,
		&row.SelectedAt, &row.CancelledAt, &row.CreatedAt, &row.UpdatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get sourcing %s: %w", id, err)
	}
	return row.toSourcingRequest()
}

// GetSourcingByOrderIDTx 按订单定位寻源单（S17 order.cancelled 映射唯一来源；未命中 (nil, nil)）。
func (s *mysqlStore) GetSourcingByOrderIDTx(ctx context.Context, tx *sql.Tx, orderID string, forUpdate bool) (*model.SourcingRequest, error) {
	q := `SELECT ` + sourcingRequestColumns + ` FROM sourcing_requests WHERE order_id = ?`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	row := &SourcingRequestRow{}
	if err := tx.QueryRowContext(ctx, q, orderID).Scan(
		&row.ID, &row.OrderID, &row.Status, &row.Deadline, &row.QuoteDeadlineNotifiedAt,
		&row.SalesID, &row.Categories, &row.Items, &row.QualityStandard,
		&row.SupplierID, &row.SelectionSource, &row.QuoteCount, &row.Top3,
		&row.SelectedAt, &row.CancelledAt, &row.CreatedAt, &row.UpdatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get sourcing by order %s: %w", orderID, err)
	}
	return row.toSourcingRequest()
}

// HasCancelledOrderTx 以主键锁定读检查取消墓碑；命中即不建单。
// 行不存在时的间隙锁与 S17 的墓碑插入形成同一 order_id 串行点，防重放交错复活寻源单。
func (s *mysqlStore) HasCancelledOrderTx(ctx context.Context, tx *sql.Tx, orderID string) (bool, error) {
	var existingID string
	if err := tx.QueryRowContext(ctx, `SELECT order_id FROM cancelled_orders WHERE order_id = ? FOR UPDATE`, orderID).Scan(&existingID); err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, fmt.Errorf("store: has cancelled order %s: %w", orderID, err)
	}
	return true, nil
}

// InsertCancelledOrderTx 写入永久墓碑。以 ON DUPLICATE KEY UPDATE 空操作实现幂等
// （S17：已存在不更新时间、不报错；无 TTL、永不清理）。
func (s *mysqlStore) InsertCancelledOrderTx(ctx context.Context, tx *sql.Tx, orderID string, at time.Time) error {
	const q = `INSERT INTO cancelled_orders (order_id, cancelled_at) VALUES (?, ?) ON DUPLICATE KEY UPDATE cancelled_at = cancelled_at`
	if _, err := tx.ExecContext(ctx, q, orderID, at); err != nil {
		return fmt.Errorf("store: insert cancelled order %s: %w", orderID, err)
	}
	return nil
}

// UpsertBidTx 报价 upsert（S6：同供应商重复提交更新本行、不追加新行）。
// created_at 首次落库由 SQL NOW(3) 写入、修改时保持首次值；updated_at 仅值变化时更新
// （同值重提交不刷新，S6 口径）。ODKU 赋值按书写顺序求值：updated_at 必须先于
// quote_amount / quote_lead_days 赋值，否则比较式读到的是已覆盖的新值、恒不刷新。
// inserted 以 RowsAffected 判定（MySQL ON DUPLICATE KEY UPDATE 口径：1 = 插入、2 = 有变化更新、
// 0 = 无变化更新，后两者一律按非插入处理）。
func (s *mysqlStore) UpsertBidTx(ctx context.Context, tx *sql.Tx, bid *model.Bid) (bool, error) {
	const q = `INSERT INTO bids (id, sourcing_id, supplier_id, quote_amount, quote_lead_days, updated_at, created_at) ` +
		`VALUES (?, ?, ?, ?, ?, NULL, NOW(3)) ` +
		`ON DUPLICATE KEY UPDATE updated_at = IF(quote_amount <> VALUES(quote_amount) OR quote_lead_days <> VALUES(quote_lead_days), NOW(3), updated_at), ` +
		`quote_amount = VALUES(quote_amount), quote_lead_days = VALUES(quote_lead_days)`
	res, err := tx.ExecContext(ctx, q, bid.ID, bid.SourcingID, bid.SupplierID, bid.QuoteAmount, bid.QuoteLeadDays)
	if err != nil {
		return false, classifyMySQLDuplicate(fmt.Errorf("store: upsert bid %s/%s: %w", bid.SourcingID, bid.SupplierID, err))
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: upsert bid rows affected: %w", err)
	}
	return affected == 1, nil
}
