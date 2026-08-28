package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/go-sql-driver/mysql"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// isMySQLDuplicate 判断是否为 MySQL 唯一键冲突（1062）。
func isMySQLDuplicate(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}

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
// "变更后全量"供事件 payload 与响应；事务外读会因 REPEATABLE READ 看不到未提交变更）。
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

// UpsertSupplierTagTx 标签唯一写入入口（无独立 Create）：事务内先按自然键
// (supplier_id, category) 判定存在性——未命中 INSERT（返回 created=true），
// 命中 UPDATE quality_standard（返回 created=false，供 service 审计分流 tag_create/tag_update）。
func (s *mysqlStore) UpsertSupplierTagTx(ctx context.Context, tx *sql.Tx, tag *model.SupplierTag) (bool, error) {
	if tag == nil {
		return false, fmt.Errorf("store: UpsertSupplierTagTx: tag is nil")
	}
	exists, err := s.tagExists(ctx, tx, tag.SupplierID, tag.Category)
	if err != nil {
		return false, err
	}
	if !exists {
		// InsertRow 零值跳过：quality_standard=NONE(0) 时列由 DEFAULT 0 兜底（迁移 000002 注释口径）
		if _, err := db.InsertRow(ctx, tx, "supplier_tags", tag); err != nil {
			// check-then-act 竞态：并发同自然键写入时 INSERT 撞 uk_supplier_category（1062），
			// InnoDB 事务未中断，回退 UPDATE 分支，语义等同"已存在"（created=false）
			if !isMySQLDuplicate(err) {
				return false, fmt.Errorf("store: upsert supplier tag: insert: %w", err)
			}
		} else {
			return true, nil
		}
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE supplier_tags SET quality_standard = ? WHERE supplier_id = ? AND category = ?",
		tag.QualityStandard, tag.SupplierID, tag.Category); err != nil {
		return false, fmt.Errorf("store: upsert supplier tag: update: %w", err)
	}
	return false, nil
}

// DeleteSupplierTagTx 按自然键删除（不用 tagID）。
func (s *mysqlStore) DeleteSupplierTagTx(ctx context.Context, tx *sql.Tx, supplierID, category string) error {
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM supplier_tags WHERE supplier_id = ? AND category = ?",
		supplierID, category); err != nil {
		return fmt.Errorf("store: delete supplier tag: %w", err)
	}
	return nil
}

// tagExists 事务内查自然键是否存在。
func (s *mysqlStore) tagExists(ctx context.Context, tx *sql.Tx, supplierID, category string) (bool, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT id FROM supplier_tags WHERE supplier_id = ? AND category = ?",
		supplierID, category)
	if err != nil {
		return false, fmt.Errorf("store: upsert supplier tag: exists: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return rows.Next(), rows.Err()
}

// tagsBySuppliers 按页内 supplier_id 集合一次查询标签并聚合为 map（避免逐行 N+1）。
func (s *mysqlStore) tagsBySuppliers(ctx context.Context, users []*model.User) (map[string][]model.SupplierTag, error) {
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
	rows, err := s.db.QueryContext(ctx, "SELECT "+tagCols+" FROM supplier_tags WHERE "+clause, args...)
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
