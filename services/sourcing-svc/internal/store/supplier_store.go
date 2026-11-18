package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// ListActiveSupplierCapabilitiesTx 匹配候选（S4）：active 供应商主数据 + 全部标签副本
// （标签量级小、一次取齐在内存分组，避免批量 IN 动态 SQL）。
func (s *mysqlStore) ListActiveSupplierCapabilitiesTx(ctx context.Context, tx *sql.Tx) ([]model.SupplierCapability, error) {
	supRows, err := tx.QueryContext(ctx, `SELECT supplier_id, name, status, updated_at FROM suppliers WHERE status = 'active'`)
	if err != nil {
		return nil, fmt.Errorf("store: list active suppliers tx: %w", err)
	}
	defer func() { _ = supRows.Close() }()
	var supplierPtrs []*SupplierRow
	if err := db.ScanRows(supRows, &supplierPtrs); err != nil {
		return nil, err
	}

	tagRows, err := tx.QueryContext(ctx, `SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags`)
	if err != nil {
		return nil, fmt.Errorf("store: list supplier tags tx: %w", err)
	}
	defer func() { _ = tagRows.Close() }()
	var tagPtrs []*SupplierTagRow
	if err := db.ScanRows(tagRows, &tagPtrs); err != nil {
		return nil, err
	}

	tagsBySupplier := make(map[string][]model.SupplierTag, len(tagPtrs))
	for _, r := range tagPtrs {
		tagsBySupplier[r.SupplierID] = append(tagsBySupplier[r.SupplierID], *r.toTag())
	}
	caps := make([]model.SupplierCapability, 0, len(supplierPtrs))
	for _, r := range supplierPtrs {
		caps = append(caps, model.SupplierCapability{
			SupplierID: r.SupplierID,
			Tags:       tagsBySupplier[r.SupplierID],
		})
	}
	return caps, nil
}

// InsertInvitationsTx 邀约快照批量写入（S2：与寻源单同事务；空集合不写行）。
func (s *mysqlStore) InsertInvitationsTx(ctx context.Context, tx *sql.Tx, sourcingID string, supplierIDs []string, at time.Time) error {
	if len(supplierIDs) == 0 {
		return nil
	}
	var b strings.Builder
	b.Grow(96 + len(supplierIDs)*44)
	b.WriteString(`INSERT INTO sourcing_invitations (sourcing_id, supplier_id, invited_at) VALUES `)
	args := make([]any, 0, len(supplierIDs)*3)
	for i, id := range supplierIDs {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("(?, ?, ?)")
		args = append(args, sourcingID, id, at)
	}
	if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
		return fmt.Errorf("store: insert invitations %s: %w", sourcingID, err)
	}
	return nil
}

// UpsertSupplierTx 供应商主数据 upsert（S22：主数据一律按 supplier_id upsert，不物理删除）。
func (s *mysqlStore) UpsertSupplierTx(ctx context.Context, tx *sql.Tx, supplier model.Supplier) error {
	const q = `INSERT INTO suppliers (supplier_id, name, status, updated_at) VALUES (?, ?, ?, ?) ON DUPLICATE KEY UPDATE name = VALUES(name), status = VALUES(status), updated_at = VALUES(updated_at)`
	if _, err := tx.ExecContext(ctx, q, supplier.SupplierID, supplier.Name, supplier.Status, supplier.UpdatedAt); err != nil {
		return fmt.Errorf("store: upsert supplier %s: %w", supplier.SupplierID, err)
	}
	return nil
}

// UpsertSupplierTagTx 能力标签单行 upsert（S5 单行增量语义）。
func (s *mysqlStore) UpsertSupplierTagTx(ctx context.Context, tx *sql.Tx, tag model.SupplierTag) error {
	const q = `INSERT INTO supplier_tags (supplier_id, category, quality_standard, updated_at) VALUES (?, ?, ?, ?) ` +
		`ON DUPLICATE KEY UPDATE quality_standard = VALUES(quality_standard), updated_at = VALUES(updated_at)`
	if _, err := tx.ExecContext(ctx, q, tag.SupplierID, tag.Category, tag.QualityStandard, tag.UpdatedAt); err != nil {
		return fmt.Errorf("store: upsert supplier tag %s/%s: %w", tag.SupplierID, tag.Category, err)
	}
	return nil
}

// UpsertSupplierTagsTx 能力标签批量 upsert（S22 full_snapshot 替换的第二步；空集合不写行）。
// 多值 VALUES 一次往返，重复 (supplier_id, category) 末值胜出，与逐行 upsert 语义等价。
func (s *mysqlStore) UpsertSupplierTagsTx(ctx context.Context, tx *sql.Tx, tags []model.SupplierTag) error {
	if len(tags) == 0 {
		return nil
	}
	var b strings.Builder
	b.Grow(120 + len(tags)*52)
	b.WriteString(`INSERT INTO supplier_tags (supplier_id, category, quality_standard, updated_at) VALUES `)
	args := make([]any, 0, len(tags)*4)
	for i, t := range tags {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("(?, ?, ?, ?)")
		args = append(args, t.SupplierID, t.Category, t.QualityStandard, t.UpdatedAt)
	}
	b.WriteString(` ON DUPLICATE KEY UPDATE quality_standard = VALUES(quality_standard), updated_at = VALUES(updated_at)`)
	if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
		return fmt.Errorf("store: upsert supplier tags (%d rows): %w", len(tags), err)
	}
	return nil
}

// DeleteSupplierTagTx 能力标签单行删除（S5：quality_standard 为 NULL 时删除该行、其余行不动）。
func (s *mysqlStore) DeleteSupplierTagTx(ctx context.Context, tx *sql.Tx, supplierID, category string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM supplier_tags WHERE supplier_id = ? AND category = ?`, supplierID, category); err != nil {
		return fmt.Errorf("store: delete supplier tag %s/%s: %w", supplierID, category, err)
	}
	return nil
}

// DeleteAllSupplierTagsTx 删除该供应商全部标签（S22 full_snapshot 同事务替换的第一步；
// tags=[] 亦必须执行本删除，不影响其他供应商）。
func (s *mysqlStore) DeleteAllSupplierTagsTx(ctx context.Context, tx *sql.Tx, supplierID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM supplier_tags WHERE supplier_id = ?`, supplierID); err != nil {
		return fmt.Errorf("store: delete all supplier tags %s: %w", supplierID, err)
	}
	return nil
}

// ListActiveSuppliers active 名录（§9.4：强制 status='active'、不接受 status 参数；
// supplier_id ASC；分页 GC23）。
func (s *mysqlStore) ListActiveSuppliers(ctx context.Context, page, pageSize int) ([]model.Supplier, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list active suppliers paginate: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT supplier_id, name, status, updated_at FROM suppliers WHERE status = 'active' ORDER BY supplier_id ASC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list active suppliers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var supplierPtrs []*SupplierRow
	if err := db.ScanRows(rows, &supplierPtrs); err != nil {
		return nil, 0, err
	}
	items := make([]model.Supplier, 0, len(supplierPtrs))
	for _, r := range supplierPtrs {
		items = append(items, *r.toSupplier())
	}
	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM suppliers WHERE status = 'active'`), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list active suppliers count: %w", err)
	}
	return items, total, nil
}

// GetActiveSupplierByIDTx 行锁内复核名录目标当前为 active（S12 manual 选定一致性校验）。
// FOR UPDATE 与 S22 UpsertSupplierTx 在 suppliers 行上串行：禁用事件不得在
// 「复核 active → 选定提交」窗口内插队（check-then-act 竞态）。
// 未命中 / 非 active 一律 (nil, nil)。
func (s *mysqlStore) GetActiveSupplierByIDTx(ctx context.Context, tx *sql.Tx, supplierID string) (*model.Supplier, error) {
	row := &SupplierRow{}
	if err := tx.QueryRowContext(ctx, `SELECT supplier_id, name, status, updated_at FROM suppliers WHERE supplier_id = ? AND status = 'active' FOR UPDATE`, supplierID).
		Scan(&row.SupplierID, &row.Name, &row.Status, &row.UpdatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get active supplier %s: %w", supplierID, err)
	}
	return row.toSupplier(), nil
}
