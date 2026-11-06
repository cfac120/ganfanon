package store

import (
	"context"
	"fmt"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
)

const statsTransactionSelect = "SELECT COUNT(*), COALESCE(SUM(status = 'SUCCESS'), 0), COALESCE(SUM(status = 'FAILED'), 0), " +
	"COALESCE(SUM(CASE WHEN status = 'SUCCESS' THEN amount END), 0), " +
	"COALESCE(SUM(CASE WHEN status = 'SUCCESS' AND payment_type = 'DEPOSIT' THEN amount END), 0), " +
	"COALESCE(SUM(CASE WHEN status = 'SUCCESS' AND payment_type = 'BALANCE' THEN amount END), 0) " +
	"FROM transactions"

const statsRefundSelect = "SELECT COUNT(*), COALESCE(SUM(amount), 0) FROM refunds"

// AggregateStats 按 PAY15 口径聚合：
//   - 交易四维（总数 / 成功数 / 失败数 / 总金额与分类型金额）排除原支付已 REFUNDED 的行；
//   - 退款两维独立按 refunds.created_at 过滤；
//   - 时间边界含边界（>= / <=）；金额 SUM 一律数据库 COALESCE 归零，不在 Go 中累加浮点。
func (s *mysqlStore) AggregateStats(ctx context.Context, filter model.StatsFilter) (model.PaymentStats, error) {
	var out model.PaymentStats

	txSQL, txArgs := statsTransactionQuery(filter)
	if err := s.db.QueryRowContext(ctx, txSQL, txArgs...).Scan(
		&out.TotalTransactions, &out.SuccessCount, &out.FailedCount,
		&out.TotalAmount, &out.DepositAmount, &out.BalanceAmount,
	); err != nil {
		return model.PaymentStats{}, fmt.Errorf("payment: aggregate transaction stats: %w", err)
	}

	rfSQL, rfArgs := statsRefundQuery(filter)
	if err := s.db.QueryRowContext(ctx, rfSQL, rfArgs...).Scan(
		&out.RefundedCount, &out.RefundedAmount,
	); err != nil {
		return model.PaymentStats{}, fmt.Errorf("payment: aggregate refund stats: %w", err)
	}
	return out, nil
}

func statsTransactionQuery(f model.StatsFilter) (string, []any) {
	sqlText := statsTransactionSelect + " WHERE status <> 'REFUNDED'"
	args := make([]any, 0, 2)
	if f.Start != nil {
		sqlText += " AND created_at >= ?"
		args = append(args, *f.Start)
	}
	if f.End != nil {
		sqlText += " AND created_at <= ?"
		args = append(args, *f.End)
	}
	return sqlText, args
}

func statsRefundQuery(f model.StatsFilter) (string, []any) {
	sqlText := statsRefundSelect
	args := make([]any, 0, 2)
	if f.Start != nil {
		sqlText += " WHERE created_at >= ?"
		args = append(args, *f.Start)
	}
	if f.End != nil {
		if f.Start != nil {
			sqlText += " AND created_at <= ?"
		} else {
			sqlText += " WHERE created_at <= ?"
		}
		args = append(args, *f.End)
	}
	return sqlText, args
}
