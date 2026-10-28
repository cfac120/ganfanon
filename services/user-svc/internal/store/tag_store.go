package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// tagQueryer 抽象可执行查询的数据库句柄，*sql.DB 与 *sql.Tx 均实现该接口
// （GetSupplierTags 与 GetSupplierTagsTx 共用 querySupplierTags 核心）。
type tagQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// GetSupplierTags 查供应商全部能力标签，按品类名排序。
func (s *mysqlStore) GetSupplierTags(ctx context.Context, supplierID string) ([]model.SupplierTag, error) {
	return querySupplierTags(ctx, s.db, supplierID)
}

// GetSupplierTagsTx 事务内查供应商全部能力标签（U9 upsert/delete 同事务读
// "变更后全量"供响应；事务外读会因 REPEATABLE READ 看不到未提交变更）。
func (s *mysqlStore) GetSupplierTagsTx(ctx context.Context, tx *sql.Tx, supplierID string) ([]model.SupplierTag, error) {
	return querySupplierTags(ctx, tx, supplierID)
}

// querySupplierTags 是 GetSupplierTags/GetSupplierTagsTx 的共用核心。
func querySupplierTags(ctx context.Context, q tagQueryer, supplierID string) ([]model.SupplierTag, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT "+tagCols+" FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC",
		supplierID)
	if err != nil {
		return nil, fmt.Errorf("store: get supplier tags: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var tagPtrs []*model.SupplierTag
	if err := db.ScanRows(rows, &tagPtrs); err != nil {
		return nil, fmt.Errorf("store: get supplier tags: scan: %w", err)
	}
	tags := make([]model.SupplierTag, len(tagPtrs))
	for i, t := range tagPtrs {
		tags[i] = *t
	}
	return tags, nil
}

// UpsertSupplierTagTx 标签唯一写入入口（U9 upsert：同品类重复提交 = 更新）。
// 自然键 PK (supplier_id, category) 下单条 INSERT ... ON DUPLICATE KEY UPDATE
// 原子完成（无 check-then-act 竞态）；updated_at 应用侧时刻（GC56 ③）。
func (s *mysqlStore) UpsertSupplierTagTx(ctx context.Context, tx *sql.Tx, supplierID, category string, qualityStandard int, now time.Time) error {
	_, err := tx.ExecContext(ctx,
		"INSERT INTO supplier_tags (supplier_id, category, quality_standard, updated_at) VALUES (?, ?, ?, ?) "+
			"ON DUPLICATE KEY UPDATE quality_standard = VALUES(quality_standard), updated_at = VALUES(updated_at)",
		supplierID, category, qualityStandard, now)
	if err != nil {
		return fmt.Errorf("store: upsert supplier tag: %w", err)
	}
	return nil
}

// DeleteSupplierTagTx 按自然键删除（U9：category 不存在为幂等空操作），
// 返回是否实际删除（affected>0）——调用方据此决定是否发事件 / 写审计。
func (s *mysqlStore) DeleteSupplierTagTx(ctx context.Context, tx *sql.Tx, supplierID, category string) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"DELETE FROM supplier_tags WHERE supplier_id = ? AND category = ?",
		supplierID, category)
	if err != nil {
		return false, fmt.Errorf("store: delete supplier tag: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: delete supplier tag: rows affected: %w", err)
	}
	return affected > 0, nil
}

// tagsBySuppliers 按页内 supplier_id 集合一次查询标签并聚合为 map（避免逐行 N+1）。
func (s *mysqlStore) tagsBySuppliers(ctx context.Context, users []*model.User) (map[string][]model.SupplierTag, error) {
	return s.tagsBySuppliersWith(ctx, s.db, users, "")
}

func (s *mysqlStore) tagsBySuppliersWith(ctx context.Context, q queryer, users []*model.User, suffix string) (map[string][]model.SupplierTag, error) {
	result := make(map[string][]model.SupplierTag, len(users))
	if len(users) == 0 {
		return result, nil
	}
	ids := make([]string, len(users))
	for i, u := range users {
		ids[i] = u.ID
	}
	clause, args, err := db.InClause("supplier_id", toAnySlice(ids))
	if err != nil {
		return nil, fmt.Errorf("store: tags by suppliers: %w", err)
	}
	rows, err := q.QueryContext(ctx, "SELECT "+tagCols+" FROM supplier_tags WHERE "+clause+suffix, args...)
	if err != nil {
		return nil, fmt.Errorf("store: tags by suppliers: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var tagPtrs []*model.SupplierTag
	if err := db.ScanRows(rows, &tagPtrs); err != nil {
		return nil, fmt.Errorf("store: tags by suppliers: scan: %w", err)
	}
	for _, tag := range tagPtrs {
		result[tag.SupplierID] = append(result[tag.SupplierID], *tag)
	}
	return result, nil
}
