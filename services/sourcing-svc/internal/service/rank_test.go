package service

import (
	"testing"
	"time"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func bid(id, supplier, amount string, lead int, updated *time.Time, created time.Time) model.Bid {
	return model.Bid{ID: id, SourcingID: "s1", SupplierID: supplier, QuoteAmount: amount, QuoteLeadDays: lead, UpdatedAt: updated, CreatedAt: created}
}

// TestRankBids — S8 加权评分（价格 65% + 交期 35%、子分归一化）+ 四键同分决胜：
// score DESC、quote_amount 数值 ASC、最近提交 COALESCE(updated_at, created_at) ASC、
// supplier_id ASC；无效报价剔除；<3 不排序（返回空、不计算）。
func TestRankBids(t *testing.T) {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	later := base.Add(time.Hour)
	recent := base.Add(-time.Hour)

	t.Run("无效报价剔除（价格 ≤0 / 交期 ≤0 防御性兜底，S6 已拦截）", func(t *testing.T) {
		got := RankBids([]model.Bid{
			bid("b1", "u1", "0.00", 10, nil, base),
			bid("b2", "u2", "10.00", 0, nil, base),
			bid("b3", "u3", "10.00", 10, nil, base),
			bid("b4", "u4", "20.00", 10, nil, base),
			bid("b5", "u5", "30.00", 10, nil, base),
		})
		require.Len(t, got, 3)
		assert.Equal(t, []string{"u3", "u4", "u5"}, []string{got[0].SupplierID, got[1].SupplierID, got[2].SupplierID})
	})

	t.Run("有效报价不足 3 家 → 不排序", func(t *testing.T) {
		got := RankBids([]model.Bid{
			bid("b1", "u1", "0.00", 10, nil, base),
			bid("b2", "u2", "10.00", 10, nil, base),
			bid("b3", "u3", "20.00", 10, nil, base),
		})
		require.Empty(t, got)
	})

	t.Run("归一化分数与排序（价格与交期双最优 = 1.0）", func(t *testing.T) {
		got := RankBids([]model.Bid{
			bid("b1", "u1", "100.00", 30, nil, base),
			bid("b2", "u2", "50.00", 15, nil, base), // 双最低 → score 1.0
			bid("b3", "u3", "200.00", 60, nil, base),
		})
		require.Len(t, got, 3)
		assert.Equal(t, "u2", got[0].SupplierID)
		assert.InDelta(t, 1.0, got[0].Score, 1e-9)
		assert.Equal(t, "u1", got[1].SupplierID)
		// 价格子分 50/100=0.5、交期子分 15/30=0.5 → 0.65*0.5+0.35*0.5 = 0.5
		assert.InDelta(t, 0.5, got[1].Score, 1e-9)
		assert.Equal(t, "u3", got[2].SupplierID)
	})

	t.Run("只取前 3（Top 3 边界）", func(t *testing.T) {
		got := RankBids([]model.Bid{
			bid("b1", "u1", "10.00", 10, nil, base),
			bid("b2", "u2", "20.00", 10, nil, base),
			bid("b3", "u3", "30.00", 10, nil, base),
			bid("b4", "u4", "40.00", 10, nil, base),
		})
		require.Len(t, got, 3)
		assert.Equal(t, []string{"u1", "u2", "u3"}, []string{got[0].SupplierID, got[1].SupplierID, got[2].SupplierID})
	})

	t.Run("同分四键决胜：金额数值 ASC → 最近提交 ASC → supplier_id ASC", func(t *testing.T) {
		// 全同价同交期 → score 相同；按金额（同）、提交时间、supplier_id 决胜。
		got := RankBids([]model.Bid{
			bid("b1", "u9", "10.00", 10, &later, base), // 最晚提交 → 排后
			bid("b2", "u1", "10.00", 10, nil, base),
			bid("b3", "u2", "10.00", 10, &recent, base), // 最早提交 → 排前
			bid("b4", "u3", "10.00", 10, nil, base),
		})
		require.Len(t, got, 3)
		assert.Equal(t, "u2", got[0].SupplierID, "最早提交者居前")
		assert.Equal(t, "u1", got[1].SupplierID, "同为未修改者按 supplier_id ASC")
		assert.Equal(t, "u3", got[2].SupplierID)
	})

	t.Run("同分且同提交时间 → supplier_id ASC 决胜", func(t *testing.T) {
		got := RankBids([]model.Bid{
			bid("b1", "u3", "10.00", 10, nil, base),
			bid("b2", "u1", "10.00", 10, nil, base),
			bid("b3", "u2", "10.00", 10, nil, base),
		})
		require.Len(t, got, 3)
		assert.Equal(t, []string{"u1", "u2", "u3"}, []string{got[0].SupplierID, got[1].SupplierID, got[2].SupplierID})
	})

	t.Run("修改过的报价以 updated_at 参与决胜", func(t *testing.T) {
		got := RankBids([]model.Bid{
			bid("b1", "u1", "10.00", 10, &later, recent), // updated 最晚
			bid("b2", "u2", "10.00", 10, &recent, base),  // updated 最早
			bid("b3", "u3", "10.00", 10, nil, base),
		})
		require.Len(t, got, 3)
		assert.Equal(t, "u2", got[0].SupplierID)
		assert.Equal(t, "u3", got[1].SupplierID)
		assert.Equal(t, "u1", got[2].SupplierID)
	})
}
