package service

import (
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStats_Empty 空库：九字段齐备，四个 Money 非 nil 且为 "0" + USD（PAY15 零值口径），rate=0。
func TestStats_Empty(t *testing.T) {
	st := newFakeStore()
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.PaymentStats(t.Context(), model.StatsFilter{})
	require.NoError(t, err)
	assert.Zero(t, resp.TotalTransactions)
	assert.Zero(t, resp.SuccessCount)
	assert.Zero(t, resp.FailedCount)
	assert.Zero(t, resp.RefundedCount)
	assert.Zero(t, resp.SuccessRate)
	assertMoneyZero(t, resp.TotalAmount)
	assertMoneyZero(t, resp.RefundedAmount)
	assertMoneyZero(t, resp.DepositAmount)
	assertMoneyZero(t, resp.BalanceAmount)
}

func assertMoneyZero(t *testing.T, m *commonv1.Money) {
	t.Helper()
	require.NotNil(t, m, "零值 Money 不得为 nil（PAY15）")
	assert.Equal(t, "0", m.Amount)
	assert.Equal(t, "USD", m.CurrencyCode)
}

// TestStats_Mixed 各维度混合：透传计数与金额、success_rate 服务端算好（分母 0 时 0）。
func TestStats_Mixed(t *testing.T) {
	st := newFakeStore()
	st.stats = model.PaymentStats{
		TotalTransactions: 4, SuccessCount: 2, FailedCount: 1, RefundedCount: 1,
		TotalAmount: "200.00", RefundedAmount: "100.00", DepositAmount: "150.00", BalanceAmount: "50.00",
	}
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.PaymentStats(t.Context(), model.StatsFilter{})
	require.NoError(t, err)
	assert.Equal(t, int64(4), resp.TotalTransactions)
	assert.Equal(t, int64(2), resp.SuccessCount)
	assert.Equal(t, int64(1), resp.FailedCount)
	assert.Equal(t, int64(1), resp.RefundedCount)
	assert.InDelta(t, 0.5, resp.SuccessRate, 1e-9)
	assert.Equal(t, "200.00", resp.TotalAmount.Amount)
	assert.Equal(t, "100.00", resp.RefundedAmount.Amount)
	assert.Equal(t, "150.00", resp.DepositAmount.Amount)
	assert.Equal(t, "50.00", resp.BalanceAmount.Amount)
	assert.Equal(t, "USD", resp.TotalAmount.CurrencyCode)
}

// TestStats_ZeroDenominator 分母 0 → success_rate=0（不除零）。
func TestStats_ZeroDenominator(t *testing.T) {
	st := newFakeStore()
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.PaymentStats(t.Context(), model.StatsFilter{})
	require.NoError(t, err)
	assert.Zero(t, resp.SuccessRate)
}

// TestStats_NumericZeroNormalized 聚合数值为 0（DECIMAL 求和产生的 "0.00"）也归一为
// "0" + USD（PAY15 2026-11-05 修订的归一范围）：store 层实测原样透传 "0.00"
// （见 store_stats_test 的 BalanceAmount 断言），归一责任在 service。
func TestStats_NumericZeroNormalized(t *testing.T) {
	st := newFakeStore()
	st.stats = model.PaymentStats{
		TotalAmount: "0.00", RefundedAmount: "0.00", DepositAmount: "0.00", BalanceAmount: "0.00",
	}
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.PaymentStats(t.Context(), model.StatsFilter{})
	require.NoError(t, err)
	assertMoneyZero(t, resp.TotalAmount)
	assertMoneyZero(t, resp.RefundedAmount)
	assertMoneyZero(t, resp.DepositAmount)
	assertMoneyZero(t, resp.BalanceAmount)
}

// TestStats_InvertedRange start > end 按空区间处理：不访问 store.Store、全零聚合 + WARN（PAY15）。
func TestStats_InvertedRange(t *testing.T) {
	st := newFakeStore()
	st.statsErr = errBoom // 若误访问 store.Store 即失败
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	resp, err := s.PaymentStats(t.Context(), model.StatsFilter{Start: &start, End: &end})
	require.NoError(t, err)
	assert.False(t, st.statsCalled, "逆序区间不得访问 store.Store")
	assert.Zero(t, resp.TotalTransactions)
	assertMoneyZero(t, resp.TotalAmount)
	assert.Equal(t, 1, recorded.FilterMessage("payment: inverted time range, returning zero aggregates").Len())
}

// TestStats_TimeRangePassedThrough 合法区间经 shell 机械转换为 model.StatsFilter 透传 store。
func TestStats_TimeRangePassedThrough(t *testing.T) {
	st := newFakeStore()
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	_, err := s.PaymentStats(t.Context(), model.StatsFilter{Start: &start})
	require.NoError(t, err)
	assert.True(t, st.statsCalled)
}
