package service

import (
	"math/big"
	"sort"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// top3Threshold 排序与取顶的报价数阈值（S8 / S9 / S12：<3 不排序、≥3 取前 3，
// 与 select_service 的 ≥3 判定共用同一阈值）。
const top3Threshold = 3

// rankItem 排序中间态：携带精确 Rat 分数与决胜键。
type rankItem struct {
	bid      model.Bid
	scoreRat *big.Rat
	amount   *big.Rat
	recent   int64 // COALESCE(updated_at, created_at) 的 UnixMilli
}

// RankBids 加权评分排序（S8）：
//   - 无效报价（quote_amount ≤ 0 或 quote_lead_days ≤ 0）剔除——防御性兜底（正常路径 S6 已拦）；
//   - 有效报价 < 3 不排序：返回 nil（调用方以 quote_count 与空 top3 落库，S9）；
//   - score = 0.65 × (min_price / price) + 0.35 × (min_lead / lead)，子分归一化到 [0,1]；
//   - 决胜四键：score DESC → quote_amount 数值 ASC → 最近提交 COALESCE(updated_at, created_at) ASC
//     → supplier_id ASC；取前 3。
//
// 分数比较用 math/big.Rat 精确计算（0.65=13/20、0.35=7/20 为精确有理数），
// 最终 score 才转 float64（GC26：金额比较一律按数值语义，禁浮点金额）。
func RankBids(bids []model.Bid) []model.RankedBid {
	valid := make([]rankItem, 0, len(bids))
	for _, b := range bids {
		amount, ok := new(big.Rat).SetString(b.QuoteAmount)
		if !ok || amount.Sign() <= 0 || b.QuoteLeadDays <= 0 {
			continue // 无效报价剔除（S8 防御性兜底）
		}
		recent := b.CreatedAt
		if b.UpdatedAt != nil {
			recent = *b.UpdatedAt
		}
		valid = append(valid, rankItem{bid: b, amount: amount, recent: recent.UnixMilli()})
	}
	if len(valid) < top3Threshold {
		return nil
	}

	minPrice, minLead := valid[0].amount, int64(valid[0].bid.QuoteLeadDays)
	for _, it := range valid {
		if it.amount.Cmp(minPrice) < 0 {
			minPrice = it.amount
		}
		if int64(it.bid.QuoteLeadDays) < minLead {
			minLead = int64(it.bid.QuoteLeadDays)
		}
	}
	for i := range valid {
		it := &valid[i]
		// price_score = min/price、lead_score = min/lead，均以 Rat 相除。
		priceScore := new(big.Rat).Quo(new(big.Rat).Set(minPrice), it.amount)
		leadScore := new(big.Rat).Quo(big.NewRat(minLead, 1), big.NewRat(int64(it.bid.QuoteLeadDays), 1))
		// 0.65 = 13/20、0.35 = 7/20：精确有理系数，避免二进制浮点系数引入的偏序。
		it.scoreRat = new(big.Rat).Add(
			new(big.Rat).Mul(priceScore, big.NewRat(13, 20)),
			new(big.Rat).Mul(leadScore, big.NewRat(7, 20)),
		)
	}

	sort.SliceStable(valid, func(i, j int) bool {
		a, b := valid[i], valid[j]
		if c := a.scoreRat.Cmp(b.scoreRat); c != 0 {
			return c > 0 // score DESC
		}
		if c := a.amount.Cmp(b.amount); c != 0 {
			return c < 0 // 金额数值 ASC
		}
		if a.recent != b.recent {
			return a.recent < b.recent // 最近提交 ASC
		}
		return a.bid.SupplierID < b.bid.SupplierID // supplier_id ASC
	})

	out := make([]model.RankedBid, 0, top3Threshold)
	for _, it := range valid[:top3Threshold] {
		score, _ := it.scoreRat.Float64()
		out = append(out, model.RankedBid{
			SupplierID:    it.bid.SupplierID,
			QuoteAmount:   it.bid.QuoteAmount,
			QuoteLeadDays: it.bid.QuoteLeadDays,
			Score:         score,
		})
	}
	return out
}
