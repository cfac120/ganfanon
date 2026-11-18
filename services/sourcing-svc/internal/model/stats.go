package model

import "time"

// StatsFilter Dashboard 统计筛选（S20）：Start/End 各自 nil = 该侧不限，
// 有效区间两端均含；仅作用于①—③（按 sourcing_requests.created_at 筛选），
// ④ 始终为当前 active 副本快照。TopN 为④分布条数上限（0 = 不限）。
type StatsFilter struct {
	Start *time.Time
	End   *time.Time
	TopN  int32
}

// SupplierStatsFilter 供应商竞标成功率筛选（S21）：SupplierID nil = 全量；
// TimeFrom/TimeTo 按 bids.created_at 含边界筛选，各自 nil = 该侧不限。
type SupplierStatsFilter struct {
	SupplierID *string
	TimeFrom   *time.Time
	TimeTo     *time.Time
}

// DashboardStats GetSourcingStats 四类指标（S20）：
//   - ActiveAuctions = OPEN + UNDER_REVIEW；AwaitingSelection = UNDER_REVIEW（active 子集）；
//   - CompletedAuctions = SUPPLIER_SELECTED + CANCELLED；
//   - 恒等式 ActiveAuctions + CompletedAuctions = TotalAuctions（三聚合字段直加会重复计）；
//   - ActiveBids = 有效报价数（S9 quote_count 口径：剔除价格 ≤0 / 交期 ≤0）；
//   - AvgBidRate = 有效报价数 ÷ 邀约快照数，SelectionRate = SUPPLIER_SELECTED ÷ 总数（分母含 CANCELLED）；
//     两比率服务端算好下发、分母为 0 取 0（不得 NaN / ±Inf）。
type DashboardStats struct {
	ActiveAuctions       int64
	AwaitingSelection    int64
	CompletedAuctions    int64
	ActiveBids           int64
	AvgBidRate           float64
	SelectionRate        float64
	SupplierDistribution []CategoryCount
	TotalAuctions        int64
}

// SupplierBid 我的历史报价行（S23 响应七字段：sourcing_id / status / quote_amount /
// quote_lead_days / created_at / updated_at / win）。
type SupplierBid struct {
	SourcingID    string     `json:"sourcing_id"`
	Status        string     `json:"status"`
	QuoteAmount   string     `json:"quote_amount"`
	QuoteLeadDays int        `json:"quote_lead_days"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     *time.Time `json:"updated_at"`
	Win           bool       `json:"win"`
}

// SupplierBidStats 供应商竞标成功率行（S21 / §9.4 suppliers/stats 五字段）。
// WinRate = Wins ÷ TotalBids（double 0.0–1.0；TotalBids 为 0 时取 0，禁 NaN / ±Inf）。
type SupplierBidStats struct {
	SupplierID   string  `json:"supplier_id"`
	SupplierName string  `json:"supplier_name"`
	TotalBids    int     `json:"total_bids"`
	Wins         int     `json:"wins"`
	WinRate      float64 `json:"win_rate"`
}

// CategoryCount 供应商材质分布元素（S20 ④：仅 L1 材质维度，无 region 维度）。
type CategoryCount struct {
	Category string `json:"category"`
	Count    int64  `json:"count"`
}
