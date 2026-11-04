package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// ListSuppliersWithTags 全量供应商（status != pending_review，含 disabled）+ 标签聚合，
// 供 U22 每日 00:00 full_snapshot=true 全量快照（pending_review 不进 sourcing 名录）。
func (s *mysqlStore) ListSuppliersWithTags(ctx context.Context) ([]SupplierRow, error) {
	return s.listSuppliersWithTags(ctx, s.db, "")
}

func (s *mysqlStore) ListSuppliersWithTagsForSnapshotTx(ctx context.Context, tx *sql.Tx) ([]SupplierRow, error) {
	return s.listSuppliersWithTags(ctx, tx, " FOR SHARE")
}

func (s *mysqlStore) listSuppliersWithTags(ctx context.Context, q queryer, suffix string) ([]SupplierRow, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT "+userCols+" FROM users WHERE role = 'supplier' AND status != 'pending_review' ORDER BY id ASC"+suffix)
	if err != nil {
		return nil, fmt.Errorf("store: list suppliers with tags: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: list suppliers with tags: scan: %w", err)
	}

	tagsBySupplier, err := s.tagsBySuppliersWith(ctx, q, users, suffix)
	if err != nil {
		return nil, err
	}

	items := make([]SupplierRow, 0, len(users))
	for _, u := range users {
		items = append(items, SupplierRow{User: *u, Tags: tagsBySupplier[u.ID]})
	}
	return items, nil
}

// MarkSupplierSnapshotRunTx 以 run_date 主键占用当日快照执行权；唯一冲突即当日已成功。
func (s *mysqlStore) MarkSupplierSnapshotRunTx(ctx context.Context, tx *sql.Tx, runDate string, now time.Time) (bool, error) {
	_, err := tx.ExecContext(ctx,
		"INSERT INTO supplier_snapshot_runs (run_date, created_at) VALUES (?, ?)",
		runDate, now)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			return false, nil
		}
		return false, fmt.Errorf("store: mark supplier snapshot run: %w", err)
	}
	return true, nil
}
