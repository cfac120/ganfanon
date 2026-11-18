package service

import (
	"errors"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/stretchr/testify/require"
)

// TestSubmitBid_Rejections — 未受邀 403、非 OPEN / 过期 409、非法金额 / 交期 400（S6 / §9.4）。
func TestSubmitBid_Rejections(t *testing.T) {
	t.Run("未受邀报价 → 403", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{invited: false, windowOpen: true}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: "10.00", QuoteLeadDays: 15})
		require.True(t, errors.Is(err, apperr.ErrForbidden), "实际: %v", err)
	})

	t.Run("非 OPEN / 已过期 → 409", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{invited: true, windowOpen: false}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: "10.00", QuoteLeadDays: 15})
		require.True(t, errors.Is(err, apperr.ErrFailedPrecondition), "实际: %v", err)
	})

	amountCases := []struct{ name, amount string }{
		{name: "金额零值", amount: "0.00"},
		{name: "金额非规范形", amount: "01.00"},
		{name: "金额负值", amount: "-1.00"},
		{name: "金额超精度", amount: "1.001"},
	}
	for _, tc := range amountCases {
		t.Run(tc.name, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			ms := &mockStore{invited: true}
			svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

			_, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: tc.amount, QuoteLeadDays: 15})
			require.True(t, errors.Is(err, apperr.ErrInvalidParam), "实际: %v", err)
			require.Nil(t, ms.upsertedBid, "无效报价不得落库")
		})
	}

	leadCases := []struct {
		name    string
		lead    int
		wantErr bool
	}{
		{name: "交期 0", lead: 0, wantErr: true},
		{name: "交期负值", lead: -1, wantErr: true},
		{name: "交期上界外 65536", lead: 65536, wantErr: true},
		{name: "交期下界 1", lead: 1, wantErr: false},
		{name: "交期上界 65535", lead: 65535, wantErr: false},
	}
	for _, tc := range leadCases {
		t.Run(tc.name, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			ms := &mockStore{invited: true, windowOpen: true, savedBid: &model.Bid{QuoteAmount: "10.00", QuoteLeadDays: 15}}
			svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

			_, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: "10.00", QuoteLeadDays: tc.lead})
			if tc.wantErr {
				require.True(t, errors.Is(err, apperr.ErrInvalidParam), "实际: %v", err)
				require.Nil(t, ms.upsertedBid)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestSubmitBid_UpsertResponse — 锁内 upsert 后回读响应：created_at 保持首次值、
// updated_at 仅修改时更新（S6 响应五字段口径）。
func TestSubmitBid_UpsertResponse(t *testing.T) {
	firstCreated := time.Date(2026, 11, 10, 1, 0, 0, 0, time.UTC)
	updated := time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC)

	t.Run("首次报价：updated_at nil、created_at 为回读首次值", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			invited: true, windowOpen: true,
			savedBid: &model.Bid{
				ID: "b1", SourcingID: "s1", SupplierID: "u1",
				QuoteAmount: "10.00", QuoteLeadDays: 15, CreatedAt: firstCreated,
			},
		}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		got, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: "10.00", QuoteLeadDays: 15})
		require.NoError(t, err)
		require.Equal(t, "s1", got.SourcingID)
		require.Equal(t, "10.00", got.QuoteAmount)
		require.Equal(t, 15, got.QuoteLeadDays)
		require.Equal(t, firstCreated, got.CreatedAt)
		require.Nil(t, got.UpdatedAt)
	})

	t.Run("修改报价：updated_at 回读非 nil", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			invited: true, windowOpen: true,
			existingBid: &model.Bid{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "9.00", QuoteLeadDays: 10, CreatedAt: firstCreated},
			savedBid: &model.Bid{
				ID: "b1", SourcingID: "s1", SupplierID: "u1",
				QuoteAmount: "8.50", QuoteLeadDays: 12, CreatedAt: firstCreated, UpdatedAt: &updated,
			},
		}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		got, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: "8.50", QuoteLeadDays: 12})
		require.NoError(t, err)
		require.Equal(t, "8.50", got.QuoteAmount)
		require.Equal(t, firstCreated, got.CreatedAt, "created_at 保持首次值")
		require.NotNil(t, got.UpdatedAt, "updated_at 仅修改时更新")
		require.Equal(t, updated, *got.UpdatedAt)
	})
}
