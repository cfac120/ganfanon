package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// JudgeMediaTx 回流首次判定（GC29a）：仅 judged_at IS NULL 且未被清理认领的行可写；
// affected=1 = 本次是首次判定（service 据此对 uploaded_by 的日计数键执行一次 DECR），
// 重复回流 affected=0 不再扣减。基础设施错误不得烧掉首次判定——调用方只在明确
// 合规 / 不合规结论时调用本方法（FF8）。
func (s *mysqlStore) JudgeMediaTx(ctx context.Context, tx *sql.Tx, objectKey string, usable bool, judgedAt time.Time) (bool, error) {
	const q = `UPDATE order_media SET usable = ?, judged_at = ? WHERE object_key = ? AND judged_at IS NULL AND cleanup_claimed_at IS NULL`
	return execCAS(ctx, tx, q, usable, judgedAt, objectKey)
}

// ClaimMediaCleanupTx 24h 未回流清理的 CAS 认领（FF8）：usable=0 且从未判定且
// 登记超 24h；崩溃认领超 5min 可被下轮重认（避免多副本重复删除）。
// 认领后回流必须拒绝（JudgeMediaTx 的 cleanup_claimed_at IS NULL 守卫）。
func (s *mysqlStore) ClaimMediaCleanupTx(ctx context.Context, tx *sql.Tx, objectKey string) (bool, error) {
	const q = `UPDATE order_media SET cleanup_claimed_at = NOW(3) WHERE object_key = ? AND usable = 0 AND judged_at IS NULL AND created_at < NOW(3) - INTERVAL 24 HOUR AND (cleanup_claimed_at IS NULL OR cleanup_claimed_at < NOW(3) - INTERVAL 5 MINUTE)`
	return execCAS(ctx, tx, q, objectKey)
}

const mediaColumns = `order_id, object_key, purpose, uploaded_by, usable, judged_at, cleanup_claimed_at, created_at`

// InsertMediaTx 预签名签发时写登记行（FF8：purpose 与归属的唯一落库点；
// usable=0 / judged_at=NULL 起步，object_key 服务端预生成 GC39）。
func (s *mysqlStore) InsertMediaTx(ctx context.Context, tx *sql.Tx, row model.OrderMedia) error {
	const q = `INSERT INTO order_media (order_id, object_key, purpose, uploaded_by, usable, judged_at, cleanup_claimed_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := tx.ExecContext(ctx, q, row.OrderID, row.ObjectKey, row.Purpose, row.UploadedBy,
		row.Usable, row.JudgedAt, row.CleanupClaimedAt, row.CreatedAt)
	if err != nil {
		return classifyMySQLDuplicate(fmt.Errorf("store: insert media: %w", err))
	}
	return nil
}

// GetMedia 登记行读取（下载二次校验 / 回流复核的归属与 purpose 依据）。未命中 (nil,nil)。
func (s *mysqlStore) GetMedia(ctx context.Context, objectKey string) (*model.OrderMedia, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+mediaColumns+` FROM order_media WHERE object_key = ?`, objectKey)
	if err != nil {
		return nil, fmt.Errorf("store: get media: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*mediaRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: get media scan: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	r := list[0].toModel()
	return &r, nil
}

// ListMediaCleanupCandidates 24h 未回流清理候选（FF8：usable=0 且从未判定且
// 登记超 24h；崩溃认领超 5min 可重认——与 ClaimMediaCleanupTx 同谓词）。
func (s *mysqlStore) ListMediaCleanupCandidates(ctx context.Context, limit int) ([]model.OrderMedia, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+mediaColumns+` FROM order_media WHERE usable = 0 AND judged_at IS NULL AND created_at < NOW(3) - INTERVAL 24 HOUR AND (cleanup_claimed_at IS NULL OR cleanup_claimed_at < NOW(3) - INTERVAL 5 MINUTE) ORDER BY created_at ASC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: media cleanup candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*mediaRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: media cleanup candidates scan: %w", err)
	}
	items := make([]model.OrderMedia, 0, len(list))
	for _, r := range list {
		items = append(items, r.toModel())
	}
	return items, nil
}

// DeleteMediaTx 清理成功后删登记行（FF8：对象删除成功才删行）。
func (s *mysqlStore) DeleteMediaTx(ctx context.Context, tx *sql.Tx, objectKey string) error {
	const q = `DELETE FROM order_media WHERE object_key = ?`
	if _, err := tx.ExecContext(ctx, q, objectKey); err != nil {
		return fmt.Errorf("store: delete media: %w", err)
	}
	return nil
}

// ClearMediaCleanupClaimTx 对象删除失败时保留登记行并清空本次认领（待下轮重试）。
func (s *mysqlStore) ClearMediaCleanupClaimTx(ctx context.Context, tx *sql.Tx, objectKey string) error {
	const q = `UPDATE order_media SET cleanup_claimed_at = NULL WHERE object_key = ?`
	if _, err := tx.ExecContext(ctx, q, objectKey); err != nil {
		return fmt.Errorf("store: clear media cleanup claim: %w", err)
	}
	return nil
}
