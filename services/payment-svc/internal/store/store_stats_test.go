package store

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_StatsPredicates — PAY15 聚合口径：
// 交易四维排除原支付已 REFUNDED 的行；退款独立按 refunds 计数；
// 时间边界含边界（>= / <=）且两侧各按各自表的 created_at 过滤；
// 金额 SUM 由数据库 COALESCE 归零，不在 Go 中累加浮点。
func TestStore_StatsPredicates(t *testing.T) {
	const txSelect = "SELECT COUNT(*), COALESCE(SUM(status = 'SUCCESS'), 0), COALESCE(SUM(status = 'FAILED'), 0), " +
		"COALESCE(SUM(CASE WHEN status = 'SUCCESS' THEN amount END), 0), " +
		"COALESCE(SUM(CASE WHEN status = 'SUCCESS' AND payment_type = 'DEPOSIT' THEN amount END), 0), " +
		"COALESCE(SUM(CASE WHEN status = 'SUCCESS' AND payment_type = 'BALANCE' THEN amount END), 0) " +
		"FROM transactions"
	const rfSelect = "SELECT COUNT(*), COALESCE(SUM(amount), 0) FROM refunds"

	start, end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 23, 59, 59, 999000000, time.UTC)

	cases := []struct {
		name   string
		filter model.StatsFilter
		txSQL  string
		rfSQL  string
	}{
		{
			name:   "全量无过滤：交易侧排除 REFUNDED、退款侧无过滤",
			filter: model.StatsFilter{},
			txSQL:  txSelect + " WHERE status <> 'REFUNDED'",
			rfSQL:  rfSelect,
		},
		{
			name:   "仅 start：两侧 created_at >= ? 含边界",
			filter: model.StatsFilter{Start: &start},
			txSQL:  txSelect + " WHERE status <> 'REFUNDED' AND created_at >= ?",
			rfSQL:  rfSelect + " WHERE created_at >= ?",
		},
		{
			name:   "仅 end：两侧 created_at <= ? 含边界",
			filter: model.StatsFilter{End: &end},
			txSQL:  txSelect + " WHERE status <> 'REFUNDED' AND created_at <= ?",
			rfSQL:  rfSelect + " WHERE created_at <= ?",
		},
		{
			name:   "双侧边界：交易侧 AND、退款侧 WHERE/AND 组合",
			filter: model.StatsFilter{Start: &start, End: &end},
			txSQL:  txSelect + " WHERE status <> 'REFUNDED' AND created_at >= ? AND created_at <= ?",
			rfSQL:  rfSelect + " WHERE created_at >= ? AND created_at <= ?",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			mock.ExpectQuery(tc.txSQL).WillReturnRows(
				sqlmock.NewRows([]string{"total", "success", "failed", "total_amount", "deposit_amount", "balance_amount"}).
					AddRow(int64(2), int64(1), int64(1), "100.00", "100.00", "0.00"))
			mock.ExpectQuery(tc.rfSQL).WillReturnRows(
				sqlmock.NewRows([]string{"refunded_count", "refunded_amount"}).
					AddRow(int64(1), "100.00"))

			got, err := NewMySQLStore(db).AggregateStats(context.Background(), tc.filter)
			require.NoError(t, err)
			assert.Equal(t, model.PaymentStats{
				TotalTransactions: 2,
				SuccessCount:      1,
				FailedCount:       1,
				RefundedCount:     1,
				TotalAmount:       "100.00",
				RefundedAmount:    "100.00",
				DepositAmount:     "100.00",
				BalanceAmount:     "0.00",
			}, got)
			require.NoError(t, mock.ExpectationsWereMet(), "两条聚合查询均须执行")
		})
	}
}
