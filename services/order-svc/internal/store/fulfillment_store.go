package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// InsertShippingTx 订舱登记（FF7：order_id PK 每订单至多一行；并发订舱 PK 冲突
// 上抛 ErrDuplicateShipping，service 重读比对内容——同内容 200 / 异内容 409）。
func (s *mysqlStore) InsertShippingTx(ctx context.Context, tx *sql.Tx, row model.Shipping) error {
	const q = `INSERT INTO shipping (order_id, vessel_name, voyage_no, container_no, etd, remark, bl_object_key, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := tx.ExecContext(ctx, q,
		row.OrderID, row.VesselName, row.VoyageNo, row.ContainerNo, row.Etd,
		row.Remark, row.BlObjectKey, row.CreatedAt)
	if err != nil {
		return classifyMySQLDuplicate(fmt.Errorf("store: insert shipping: %w", err))
	}
	return nil
}

// InsertProgressTx 进度追加（FF2：追加式、天然非幂等，每次一行 + 一条 #12）。
func (s *mysqlStore) InsertProgressTx(ctx context.Context, tx *sql.Tx, row model.FulfillmentProgress) error {
	const q = `INSERT INTO fulfillment_progress (id, order_id, stage_name, percent, remark, created_at) VALUES (?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, q, row.ID, row.OrderID, row.StageName, row.Percent, row.Remark, row.CreatedAt); err != nil {
		return fmt.Errorf("store: insert progress: %w", err)
	}
	return nil
}

// InsertQCReportTx 质检录入（FF5 / FF6：逐行追加、无唯一约束；指纹判重在 service
// 事务内先锁订单行再读最新一条）。report_object_keys JSON 数组至少一份（O1 / AD30）。
func (s *mysqlStore) InsertQCReportTx(ctx context.Context, tx *sql.Tx, row model.QCReport) error {
	if len(row.ReportObjectKeys) == 0 {
		return fmt.Errorf("store: qc report object keys must not be empty")
	}
	keys, err := json.Marshal(row.ReportObjectKeys)
	if err != nil {
		return fmt.Errorf("store: marshal qc report keys: %w", err)
	}
	const q = `INSERT INTO qc_reports (id, order_id, result, rework_reason, report_object_keys, created_at) VALUES (?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, q, row.ID, row.OrderID, row.Result, row.ReworkReason, keys, row.CreatedAt); err != nil {
		return fmt.Errorf("store: insert qc report: %w", err)
	}
	return nil
}

// GetLatestQCReportTx 锁订单行后重读最新一条（FF5 判重指纹的数据源；
// 调用方须先 GetOrderTx(lock=true)）。未命中 (nil,nil)。
func (s *mysqlStore) GetLatestQCReportTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.QCReport, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, order_id, result, rework_reason, report_object_keys, created_at FROM qc_reports WHERE order_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, orderID)
	if err != nil {
		return nil, fmt.Errorf("store: latest qc report: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*qcReportRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: latest qc report scan: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	r, err := list[0].toModel()
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// GetShippingTx 订舱行读取（FF7 重放比对 / FF8 BL 落库前校验）。未命中 (nil,nil)。
func (s *mysqlStore) GetShippingTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.Shipping, error) {
	rows, err := tx.QueryContext(ctx, `SELECT order_id, vessel_name, voyage_no, container_no, etd, remark, bl_object_key, created_at FROM shipping WHERE order_id = ?`, orderID)
	if err != nil {
		return nil, fmt.Errorf("store: get shipping: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*shippingRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: get shipping scan: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	r := list[0].toModel()
	return &r, nil
}

// TouchOrderTx 履约附加写入的订单版本 CAS：在锁行重读后使取消/改派等并发
// 关键更新无法与本事务共存，同时保留当前业务状态。
func (s *mysqlStore) TouchOrderTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int) (bool, error) {
	const q = `UPDATE orders SET version = version + 1 WHERE id = ? AND status = ? AND version = ? AND cancel_requested_at IS NULL`
	return execCAS(ctx, tx, q, id, from, version)
}

// UpdateShippingBLTx 提单对象键落库（FF8：与媒体判定 / CAS SHIPPED / #16 / #17
// 同事务由 service 编排）。
func (s *mysqlStore) UpdateShippingBLTx(ctx context.Context, tx *sql.Tx, orderID string, blObjectKey string) error {
	const q = `UPDATE shipping SET bl_object_key = ? WHERE order_id = ?`
	if _, err := tx.ExecContext(ctx, q, blObjectKey, orderID); err != nil {
		return fmt.Errorf("store: update shipping bl: %w", err)
	}
	return nil
}
