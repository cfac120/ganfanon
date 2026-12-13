package store

import (
	"context"
	"database/sql"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_CASAffectedRows — 状态迁移的条件更新以 affected rows 决胜（PAY6 / PAY12 / PAY8）：
// 首次命中为 true、再次为 false；WHERE 谓词只匹配各自合法来源态
// （ClosePayment 仅匹配 INIT——FAILED 不被命中，PAY16 无 FAILED→CLOSED）。
func TestStore_CASAffectedRows(t *testing.T) {
	cases := []struct {
		name    string
		sqlRe   string
		rows    int64
		want    bool
		needsTx bool
		call    func(ctx context.Context, s Store, tx *sql.Tx) (bool, error)
	}{
		{
			name:    "MarkPaymentSuccess 首次命中 INIT/FAILED → true（同语句写 trade_no）",
			sqlRe:   regexp.QuoteMeta("UPDATE transactions SET status = 'SUCCESS', trade_no = ? WHERE payment_no = ? AND status IN ('INIT','FAILED')"),
			rows:    1,
			want:    true,
			needsTx: true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.MarkPaymentSuccessTx(ctx, tx, "PAY2026110400000000001", "TRD-uuid")
			},
		},
		{
			name:    "MarkPaymentSuccess 与关单竞争落败（rows=0）→ false",
			sqlRe:   regexp.QuoteMeta("UPDATE transactions SET status = 'SUCCESS', trade_no = ? WHERE payment_no = ? AND status IN ('INIT','FAILED')"),
			rows:    0,
			want:    false,
			needsTx: true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.MarkPaymentSuccessTx(ctx, tx, "PAY2026110400000000001", "TRD-uuid")
			},
		},
		{
			name:    "MarkPaymentFailed 命中 INIT/FAILED → true",
			sqlRe:   regexp.QuoteMeta("UPDATE transactions SET status = 'FAILED' WHERE payment_no = ? AND status IN ('INIT','FAILED')"),
			rows:    1,
			want:    true,
			needsTx: true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.MarkPaymentFailedTx(ctx, tx, "PAY2026110400000000001")
			},
		},
		{
			name:  "ClosePayment 首次命中 INIT → true",
			sqlRe: regexp.QuoteMeta("UPDATE transactions SET status = 'CLOSED' WHERE payment_no = ? AND status = 'INIT'"),
			rows:  1,
			want:  true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.ClosePayment(ctx, "PAY2026110400000000001")
			},
		},
		{
			name:  "ClosePayment 第二次（rows=0）→ false",
			sqlRe: regexp.QuoteMeta("UPDATE transactions SET status = 'CLOSED' WHERE payment_no = ? AND status = 'INIT'"),
			rows:  0,
			want:  false,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.ClosePayment(ctx, "PAY2026110400000000001")
			},
		},
		{
			name:    "MarkRefundedTx 命中 SUCCESS → true",
			sqlRe:   regexp.QuoteMeta("UPDATE transactions SET status = 'REFUNDED' WHERE id = ? AND status = 'SUCCESS'"),
			rows:    1,
			want:    true,
			needsTx: true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.MarkRefundedTx(ctx, tx, 42)
			},
		},
		{
			name:    "MarkRefundedTx rows=0 → false（仅 SUCCESS 可退款，PAY16）",
			sqlRe:   regexp.QuoteMeta("UPDATE transactions SET status = 'REFUNDED' WHERE id = ? AND status = 'SUCCESS'"),
			rows:    0,
			want:    false,
			needsTx: true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.MarkRefundedTx(ctx, tx, 42)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			var tx *sql.Tx
			if tc.needsTx {
				mock.ExpectBegin()
				tx, err = db.Begin()
				require.NoError(t, err)
			}
			mock.ExpectExec(tc.sqlRe).WillReturnResult(sqlmock.NewResult(0, tc.rows))

			got, err := tc.call(context.Background(), NewMySQLStore(db), tx)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			require.NoError(t, mock.ExpectationsWereMet(), "全部 sqlmock 期望必须被消费")
		})
	}
}
