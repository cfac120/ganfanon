package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/google/uuid"
)

// orderColumns orders 全 32 列（O1 权威清单顺序，与 000001 逐列对齐）。
const orderColumns = `id, order_no, status, quality_standard, version, customer_name, sales_name, delivery_address, idempotency_key, prepared_at, contract_signed_at, cancel_requested_at, customer_id, region_id, currency_code, total_amount, coupon_id, coupon_amount, sales_id, supplier_id, inspector_id, supplier_lead_days, created_at, confirmed_at, sourcing_at, sourcing_review_at, supplier_selected_at, production_at, qc_passed_at, shipped_at, completed_at, cancelled_at`

// scanOrder 单行订单查询的统一取数（未命中 (nil,nil)；lock=true 追加 FOR UPDATE
// 行锁——QC 判重 / 人工完结快照 / 取消编排的事务内重读均经它，FF5 / OR20 ③）。
func scanOrder(ctx context.Context, q querier, query string, args ...any) (*model.Order, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query order: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*orderRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: scan order: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	o := list[0].toModel()
	return &o, nil
}

// querier 抽象 *sql.DB / *sql.Tx 的公共查询面（store 内部复用，不导出）。
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *mysqlStore) GetOrder(ctx context.Context, id string) (*model.Order, error) {
	return scanOrder(ctx, s.db, `SELECT `+orderColumns+` FROM orders WHERE id = ?`, id)
}

func (s *mysqlStore) GetOrderTx(ctx context.Context, tx *sql.Tx, id string, lock bool) (*model.Order, error) {
	q := `SELECT ` + orderColumns + ` FROM orders WHERE id = ?`
	if lock {
		q += ` FOR UPDATE`
	}
	return scanOrder(ctx, tx, q, id)
}

func (s *mysqlStore) GetOrderByIdempotencyKey(ctx context.Context, key string) (*model.Order, error) {
	return scanOrder(ctx, s.db, `SELECT `+orderColumns+` FROM orders WHERE idempotency_key = ?`, key)
}

// InsertOrderWithItemsTx CR3 落库：orders + order_items 同事务（调用方事务）。
// 事务内不做任何网络调用；created_at 等时间由 service 以注入 Clock 显式赋值（GC56 ③④）。
// 1062 分类上抛：uk_idempotency_key → 转读（OR16）；uk_order_no → 同连接续取重插（OR18）。
func (s *mysqlStore) InsertOrderWithItemsTx(ctx context.Context, tx *sql.Tx, order *model.Order, items []model.OrderItem) error {
	const insertOrder = `INSERT INTO orders (` + orderColumns + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := tx.ExecContext(ctx, insertOrder,
		order.ID, order.OrderNo, order.Status, order.QualityStandard, order.Version,
		order.CustomerName, order.SalesName, order.DeliveryAddress, order.IdempotencyKey,
		order.PreparedAt, order.ContractSignedAt, order.CancelRequestedAt,
		order.CustomerID, order.RegionID, order.CurrencyCode, order.TotalAmount,
		order.CouponID, order.CouponAmount, order.SalesID, order.SupplierID, order.InspectorID,
		order.SupplierLeadDays, order.CreatedAt, order.ConfirmedAt, order.SourcingAt,
		order.SourcingReviewAt, order.SupplierSelectedAt, order.ProductionAt, order.QcPassedAt,
		order.ShippedAt, order.CompletedAt, order.CancelledAt,
	)
	if err != nil {
		return classifyMySQLDuplicate(fmt.Errorf("store: insert order: %w", err))
	}
	if len(items) == 0 {
		return nil
	}
	// 明细批量 INSERT（下单最多 100 行，CR2；预分配避免循环内扩容）。
	var b strings.Builder
	b.Grow(len(items) * 30) // 每行占位符 + 分隔符上界，避免循环内多次扩容
	b.WriteString(`INSERT INTO order_items (id, order_id, sku_id, product_id, product_name, spec, category, pattern, qty, original_price, created_at) VALUES `)
	args := make([]any, 0, len(items)*11)
	for i, it := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)")
		args = append(args, it.ID, it.OrderID, it.SkuID, it.ProductID, it.ProductName,
			it.Spec, it.Category, it.Pattern, it.Qty, it.OriginalPrice, it.CreatedAt)
	}
	if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
		return classifyMySQLDuplicate(fmt.Errorf("store: insert order items: %w", err))
	}
	return nil
}

// advanceColumnStatus atColumn → 目标态固定双射（纯值映射，不是第二份状态机——
// 合法出边 map 只在 internal/order 一份，OR1；service 先校验合法性再调本 CAS）。
// supplier_selected_at 恒取事件原值（EV2 专用方法）、cancelled_at 走 FinalizeCancellationTx，
// 均不在本白名单；白名单外列名拒绝执行（列名拼接进 SQL，防注入）。
var advanceColumnStatus = map[string]model.Status{
	"confirmed_at":       model.StatusConfirmed,
	"sourcing_at":        model.StatusSourcing,
	"sourcing_review_at": model.StatusSourcingReview,
	"production_at":      model.StatusInProduction,
	"qc_passed_at":       model.StatusQcPassed,
	"shipped_at":         model.StatusShipped,
	"completed_at":       model.StatusCompleted,
}

// execCAS 条件更新以 affected rows 决胜；RowsAffected 错误显式上抛，
// 不得静默当作「版本冲突」（false, nil）。
func execCAS(ctx context.Context, tx *sql.Tx, query string, args ...any) (bool, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("store: cas exec: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: cas rows affected: %w", err)
	}
	return n > 0, nil
}

// AdvanceOrderTx 主链状态推进 CAS（OR14）：目标态由 atColumn 白名单派生，
// 时间戳 NOW(3)（DB 时钟，GC56 ③）；WHERE 前态 + version + 无取消声明。
func (s *mysqlStore) AdvanceOrderTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int, atColumn string) (bool, error) {
	to, ok := advanceColumnStatus[atColumn]
	if !ok {
		return false, fmt.Errorf("store: advance column %q not in whitelist", atColumn)
	}
	q := `UPDATE orders SET status = ?, ` + atColumn + ` = NOW(3), version = version + 1 WHERE id = ? AND status = ? AND version = ? AND cancel_requested_at IS NULL`
	return execCAS(ctx, tx, q, to, id, from, version)
}

// MarkPreparedTx CR4 ⑥ 就绪标记 CAS（OR17：不是状态；仅 PENDING + 无取消声明）。
func (s *mysqlStore) MarkPreparedTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error) {
	const q = `UPDATE orders SET prepared_at = NOW(3), version = version + 1 WHERE id = ? AND status = 'PENDING' AND version = ? AND cancel_requested_at IS NULL`
	return execCAS(ctx, tx, q, id, version)
}

// WriteContractSignedAtTx CR5 签章时间写入 CAS：signedAt 取 ca-svc 响应 timestamp
// （崩溃自愈不得用本地 Clock 当前值）或正常提交的本地时刻，与 #6 同事务由 service 编排。
func (s *mysqlStore) WriteContractSignedAtTx(ctx context.Context, tx *sql.Tx, id string, version int, signedAt time.Time) (bool, error) {
	const q = `UPDATE orders SET contract_signed_at = ?, version = version + 1 WHERE id = ? AND status = 'PENDING' AND version = ? AND cancel_requested_at IS NULL`
	return execCAS(ctx, tx, q, signedAt, id, version)
}

// ClearContractSignedAtTx signed 合同 VoidContract 成功后清空本地签章判据（OR7）。
// 属取消编排内写（OR14 豁免类）：守卫 = 取消声明存在；不递增 version——
// 终态 CAS 使用声明后读到的 version，中途递增会使其落败。
func (s *mysqlStore) ClearContractSignedAtTx(ctx context.Context, tx *sql.Tx, id string) error {
	const q = `UPDATE orders SET contract_signed_at = NULL WHERE id = ? AND cancel_requested_at IS NOT NULL`
	_, err := tx.ExecContext(ctx, q, id)
	if err != nil {
		return fmt.Errorf("store: clear contract signed at: %w", err)
	}
	return nil
}

// DeclareCancellationTx OR7 取消声明：短事务内 CAS 写 cancel_requested_at + version+1，
// 命中后同事务插唯一 RETRYING Saga 行（崩溃恢复入口；id 应用层 UUID，GC27；
// 初始 created_at/updated_at 用 DB NOW(3)，后续状态更新一律注入 Clock，OR13）。
// affected=0（重复声明 / version 冲突）不插行，service 转读复用既有 action 与 Saga 行。
func (s *mysqlStore) DeclareCancellationTx(ctx context.Context, tx *sql.Tx, id string, version int, action model.SagaAction) (bool, error) {
	const cas = `UPDATE orders SET cancel_requested_at = NOW(3), version = version + 1 WHERE id = ? AND version = ? AND cancel_requested_at IS NULL`
	ok, err := execCAS(ctx, tx, cas, id, version)
	if err != nil || !ok {
		return ok, err
	}
	const insertSaga = `INSERT INTO saga_compensations (id, order_id, action, payment_biz_no, reason, attempts, status, next_retry_at, created_at, updated_at) VALUES (?, ?, ?, '', NULL, 0, 'RETRYING', NULL, NOW(3), NOW(3))`
	if _, err := tx.ExecContext(ctx, insertSaga, uuid.NewString(), id, action); err != nil {
		return false, classifyMySQLDuplicate(fmt.Errorf("store: declare cancellation saga: %w", err))
	}
	return true, nil
}

// FinalizeCancellationTx OR7 / OR8 终态 CAS：必须要求取消声明存在
// （cancel_requested_at IS NOT NULL）；先 CAS 后事件、cancelled_at 与取消 Outbox
// 同事务由 service 编排；CAS 冲突整体回滚、两事件均不投递。
func (s *mysqlStore) FinalizeCancellationTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error) {
	const q = `UPDATE orders SET status = 'CANCELLED', cancelled_at = NOW(3), version = version + 1 WHERE id = ? AND version = ? AND cancel_requested_at IS NOT NULL`
	return execCAS(ctx, tx, q, id, version)
}

// AssignInspectorTx OR15 指派 / 改派 CAS：前置 CONFIRMED 至 IN_PRODUCTION（含两端）且未取消；
// 同值幂等判定在 service（不写字段不写审计）；改派显式覆盖 + 审计与 CAS 同事务。
// 状态集与 service 的 canAssign 同源，改一处必须同步另一处（OR15 权威声明）。
func (s *mysqlStore) AssignInspectorTx(ctx context.Context, tx *sql.Tx, id string, version int, inspectorID string) (bool, error) {
	const q = `UPDATE orders SET inspector_id = ?, version = version + 1 WHERE id = ? AND version = ? AND cancel_requested_at IS NULL AND status IN ('CONFIRMED','SOURCING','SOURCING_REVIEW','SUPPLIER_SELECTED','IN_PRODUCTION')`
	return execCAS(ctx, tx, q, inspectorID, id, version)
}

// SaveSupplierSelectionTx EV2 ①：SOURCING_REVIEW → SUPPLIER_SELECTED，三列同事务写入；
// selected_at 取事件原值；三列只在 supplier_selected_at IS NULL 时写（已有值不覆盖）。
func (s *mysqlStore) SaveSupplierSelectionTx(ctx context.Context, tx *sql.Tx, id string, version int, supplierID string, leadDays *int, selectedAt time.Time) (bool, error) {
	const q = `UPDATE orders SET status = 'SUPPLIER_SELECTED', supplier_id = ?, supplier_lead_days = ?, supplier_selected_at = ?, version = version + 1 WHERE id = ? AND status = 'SOURCING_REVIEW' AND version = ? AND cancel_requested_at IS NULL AND supplier_selected_at IS NULL`
	return execCAS(ctx, tx, q, supplierID, leadDays, selectedAt, id, version)
}

// PersistSelectionFactsTx EV2 ②③：不改状态、只落选定事实三列（supplier_selected_at
// IS NULL 才写）。SOURCING 分支带 OR14 取消守卫；CANCELLED 补历史为 EV2③ 显式特例
// （声明必然存在，不加取消守卫；状态与 cancelled_at 不变）。其他前态拒绝。
func (s *mysqlStore) PersistSelectionFactsTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int, supplierID string, leadDays *int, selectedAt time.Time) (bool, error) {
	var q string
	switch from {
	case model.StatusSourcing:
		q = `UPDATE orders SET supplier_id = ?, supplier_lead_days = ?, supplier_selected_at = ?, version = version + 1 WHERE id = ? AND status = 'SOURCING' AND version = ? AND cancel_requested_at IS NULL AND supplier_selected_at IS NULL`
	case model.StatusCancelled:
		q = `UPDATE orders SET supplier_id = ?, supplier_lead_days = ?, supplier_selected_at = ?, version = version + 1 WHERE id = ? AND status = 'CANCELLED' AND version = ? AND supplier_selected_at IS NULL`
	default:
		return false, fmt.Errorf("store: persist selection facts: invalid from status %q", from)
	}
	return execCAS(ctx, tx, q, supplierID, leadDays, selectedAt, id, version)
}

// AdvanceSourcingToSelectedTx EV1 直跳：review 到达时已有选定事实（EV2 先落）→
// SOURCING → SUPPLIER_SELECTED，写 sourcing_review_at、不触碰 supplier_selected_at
// （保留事件原值）；守卫 supplier_selected_at IS NOT NULL。
func (s *mysqlStore) AdvanceSourcingToSelectedTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error) {
	const q = `UPDATE orders SET status = 'SUPPLIER_SELECTED', sourcing_review_at = NOW(3), version = version + 1 WHERE id = ? AND status = 'SOURCING' AND version = ? AND cancel_requested_at IS NULL AND supplier_selected_at IS NOT NULL`
	return execCAS(ctx, tx, q, id, version)
}

// FinishStuckOrderTx OR20 ③ 人工完结 CAS：仅 SHIPPED 滞留 30d（shipped_at 起点）
// 且无取消声明；completed_at=NOW(3) 与 order.completed Outbox 同事务由 service 编排；
// affected=0 一律 409 且不写事件。
func (s *mysqlStore) FinishStuckOrderTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error) {
	const q = `UPDATE orders SET status = 'COMPLETED', completed_at = NOW(3), version = version + 1 WHERE id = ? AND status = 'SHIPPED' AND shipped_at < NOW(3) - INTERVAL 30 DAY AND version = ? AND cancel_requested_at IS NULL`
	return execCAS(ctx, tx, q, id, version)
}

// GetOrderDetail OR11 详情聚合：订单 + 明细 + 进度（created_at 倒序）+
// 质检（倒序）+ shipping（未登记为 nil）。payment_no / payment_status 由 service
// 经统一支付裁决补齐；供应商裁剪在 handler 视图层。订单未命中 (nil,nil)。
func (s *mysqlStore) GetOrderDetail(ctx context.Context, id string) (*model.OrderDetail, error) {
	order, err := s.GetOrder(ctx, id)
	if err != nil || order == nil {
		return nil, err
	}
	detail := &model.OrderDetail{Order: *order}

	itemRows, err := s.db.QueryContext(ctx, `SELECT id, order_id, sku_id, product_id, product_name, spec, category, pattern, qty, original_price, created_at FROM order_items WHERE order_id = ? ORDER BY created_at ASC, id ASC`, id)
	if err != nil {
		return nil, fmt.Errorf("store: detail items: %w", err)
	}
	defer func() { _ = itemRows.Close() }()
	var items []*orderItemRow
	if err := db.ScanRows(itemRows, &items); err != nil {
		return nil, fmt.Errorf("store: detail items scan: %w", err)
	}
	for _, r := range items {
		detail.Items = append(detail.Items, r.toModel())
	}

	progressRows, err := s.db.QueryContext(ctx, `SELECT id, order_id, stage_name, percent, remark, created_at FROM fulfillment_progress WHERE order_id = ? ORDER BY created_at DESC, id DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("store: detail progress: %w", err)
	}
	defer func() { _ = progressRows.Close() }()
	var progress []*progressRow
	if err := db.ScanRows(progressRows, &progress); err != nil {
		return nil, fmt.Errorf("store: detail progress scan: %w", err)
	}
	for _, r := range progress {
		detail.Progress = append(detail.Progress, r.toModel())
	}

	qcRows, err := s.db.QueryContext(ctx, `SELECT id, order_id, result, rework_reason, report_object_keys, created_at FROM qc_reports WHERE order_id = ? ORDER BY created_at DESC, id DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("store: detail qc: %w", err)
	}
	defer func() { _ = qcRows.Close() }()
	var qc []*qcReportRow
	if err := db.ScanRows(qcRows, &qc); err != nil {
		return nil, fmt.Errorf("store: detail qc scan: %w", err)
	}
	for _, r := range qc {
		m, err := r.toModel()
		if err != nil {
			return nil, err
		}
		detail.QCReports = append(detail.QCReports, m)
	}

	shipRows, err := s.db.QueryContext(ctx, `SELECT order_id, vessel_name, voyage_no, container_no, etd, remark, bl_object_key, created_at FROM shipping WHERE order_id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("store: detail shipping: %w", err)
	}
	defer func() { _ = shipRows.Close() }()
	var ships []*shippingRow
	if err := db.ScanRows(shipRows, &ships); err != nil {
		return nil, fmt.Errorf("store: detail shipping scan: %w", err)
	}
	if len(ships) > 0 {
		sh := ships[0].toModel()
		detail.Shipping = &sh
	}
	return detail, nil
}
