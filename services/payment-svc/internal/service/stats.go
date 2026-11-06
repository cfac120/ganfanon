package service

import (
	"context"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"

	"github.com/cfac120/ganfanon/pkg/logger"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
)

// PaymentStats 实现 Dashboard 聚合（PAY15）：
//
//   - start > end 按空区间处理：不访问 store.Store，返回全零聚合 + WARN（P3 / U14 同款）；
//   - success_rate 由服务端算好下发（= success_count / total_transactions，分母 0 时 0），
//     gateway 与前端不自行派生；
//   - 四个 Money 字段零值口径：金额为空或数值为 0 时统一 "0" + USD，不得返回 nil；
//   - options.top_n 预留不生效（MVP 各维度均为标量）。
func (s *Service) PaymentStats(ctx context.Context, filter model.StatsFilter) (*paymentv1.GetPaymentStatsResponse, error) {
	if filter.Start != nil && filter.End != nil && filter.Start.After(*filter.End) {
		logger.LFromContext(ctx).Warn("payment: inverted time range, returning zero aggregates")
		return zeroStatsResponse(), nil
	}
	ps, err := s.store.AggregateStats(ctx, filter)
	if err != nil {
		return nil, errToStatus(ctx, err)
	}
	rate := 0.0
	if ps.TotalTransactions > 0 {
		rate = float64(ps.SuccessCount) / float64(ps.TotalTransactions)
	}
	return &paymentv1.GetPaymentStatsResponse{
		TotalTransactions: ps.TotalTransactions,
		TotalAmount:       moneyOrZero(ps.TotalAmount),
		SuccessCount:      ps.SuccessCount,
		FailedCount:       ps.FailedCount,
		RefundedCount:     ps.RefundedCount,
		RefundedAmount:    moneyOrZero(ps.RefundedAmount),
		SuccessRate:       rate,
		DepositAmount:     moneyOrZero(ps.DepositAmount),
		BalanceAmount:     moneyOrZero(ps.BalanceAmount),
	}, nil
}

// zeroStatsResponse 是逆序区间的全零聚合（PAY15 空区间口径）。
func zeroStatsResponse() *paymentv1.GetPaymentStatsResponse {
	return &paymentv1.GetPaymentStatsResponse{
		TotalAmount:    moneyOrZero(""),
		RefundedAmount: moneyOrZero(""),
		DepositAmount:  moneyOrZero(""),
		BalanceAmount:  moneyOrZero(""),
	}
}

// moneyOrZero 归一零值：空串或数值为 0 的金额统一 "0" + USD（PAY15 零值口径，
// 免 gateway 与前端三端各写 nil / 0.00 兜底）。
func moneyOrZero(amount string) *commonv1.Money {
	zeroAmount, zeroCode := zeroMoney()
	if amount == "" || amountEqual(amount, "0") {
		return &commonv1.Money{Amount: zeroAmount, CurrencyCode: zeroCode}
	}
	return &commonv1.Money{Amount: amount, CurrencyCode: zeroCode}
}
