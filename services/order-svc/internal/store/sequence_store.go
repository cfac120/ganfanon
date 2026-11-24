package store

import (
	"context"
	"database/sql"
	"fmt"
)

// NextDBSequenceTx OR18 DB 降级序号（Redis 故障或撞号续取时由 service 在 CR3
// 事务内调用）：同一 tx 连接执行 INSERT ... ON DUPLICATE KEY UPDATE
// seq=LAST_INSERT_ID(seq+1)，由 date PK 原子串行化同日争用。
// RowsAffected=1（首插）→ 同连接显式 SELECT seq 回读（不得直接返回常量；
// 并发下回读值可能已被其他连接递增，以 DB 为准，撞 orders.order_no UNIQUE
// 由 OR18 同连接续取兜底）；RowsAffected=2（既有行）→ 同连接 SELECT LAST_INSERT_ID()。
func (s *mysqlStore) NextDBSequenceTx(ctx context.Context, tx *sql.Tx, day string) (uint64, error) {
	const insert = "INSERT INTO order_seq (`date`, seq) VALUES (?, 1) ON DUPLICATE KEY UPDATE seq = LAST_INSERT_ID(seq + 1)"
	res, err := tx.ExecContext(ctx, insert, day)
	if err != nil {
		return 0, fmt.Errorf("store: next db sequence: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: next db sequence rows affected: %w", err)
	}
	switch affected {
	case 1:
		var seq uint64
		if err := tx.QueryRowContext(ctx, "SELECT seq FROM order_seq WHERE `date` = ?", day).Scan(&seq); err != nil {
			return 0, fmt.Errorf("store: next db sequence readback: %w", err)
		}
		return seq, nil
	case 2:
		var seq uint64
		if err := tx.QueryRowContext(ctx, "SELECT LAST_INSERT_ID()").Scan(&seq); err != nil {
			return 0, fmt.Errorf("store: next db sequence last_insert_id: %w", err)
		}
		return seq, nil
	default:
		return 0, fmt.Errorf("store: next db sequence: unexpected rows affected %d", affected)
	}
}
