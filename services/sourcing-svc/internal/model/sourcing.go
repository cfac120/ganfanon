// Package model 是 sourcing-svc 的纯领域模型（GC25：model 零依赖，
// 不 import store / service / handler 与任何框架）。
package model

import "time"

// 竞价生命周期四态（S14 为单一事实源）。CANCELLED 为绝对终态（无出边）；
// SUPPLIER_SELECTED 唯一出边 → CANCELLED（保留 supplier_id，释放以状态表达）；
// 无 CLOSED 中间态、无审批环节。非法迁移一律 FailedPrecondition（409）。
const (
	StatusOpen             = "OPEN"
	StatusUnderReview      = "UNDER_REVIEW"
	StatusSupplierSelected = "SUPPLIER_SELECTED"
	StatusCancelled        = "CANCELLED"
)

// 选定来源（S11 / S12）：有效报价 ≥3 只能从 Top 3 内指定（top3）；
// <3 经本地 active 名录指定（manual，允许未受邀供应商）。
const (
	SelectionSourceTop3   = "top3"
	SelectionSourceManual = "manual"
)

// 质量要求枚举（S4 ③，0–5，与 user-svc U9 同款六值，数值比较：
// 0 NONE < 1 SGS < 2 ISO9001 < 3 CE < 4 FDA < 5 LFGB）。
const (
	QualityNone    = 0
	QualitySGS     = 1
	QualityISO9001 = 2
	QualityCE      = 3
	QualityFDA     = 4
	QualityLFGB    = 5
)

// L1 材质 code 词汇（S4 / PR3 五类；supplier_tags.category、
// order.confirmed.categories 与 supplier_distribution.category 同值域）。
const (
	MaterialBoneChina   = "bone-china"
	MaterialPorcelain   = "porcelain"
	MaterialStoneware   = "stoneware"
	MaterialEarthenware = "earthenware"
	MaterialGlass       = "glass"
)

// SourcingItem 订单明细快照（S1 items 的 [{product_name, spec, qty}]；
// SP9 / AD34 的数量 / 规格唯一数据源，S4 匹配不使用）。
type SourcingItem struct {
	ProductName string `json:"product_name"`
	Spec        string `json:"spec"`
	Qty         int    `json:"qty"`
}

// RankedBid Top 3 元素（S1 top3 的 [{supplier_id, quote_amount, quote_lead_days, score}]）。
// Score 为最终评分（0.0–1.0，double）；金额保持十进制字符串（GC26）。
type RankedBid struct {
	SupplierID    string  `json:"supplier_id"`
	QuoteAmount   string  `json:"quote_amount"`
	QuoteLeadDays int     `json:"quote_lead_days"`
	Score         float64 `json:"score"`
}

// SourcingRequest 寻源单领域模型（sourcing_requests 行，S1 17 列）。
type SourcingRequest struct {
	ID                      string
	OrderID                 string
	Status                  string
	Deadline                time.Time
	QuoteDeadlineNotifiedAt *time.Time
	SalesID                 *string
	Categories              []string
	Items                   []SourcingItem
	QualityStandard         int
	SupplierID              *string
	SelectionSource         *string
	QuoteCount              int
	Top3                    []RankedBid
	SelectedAt              *time.Time
	CancelledAt             *time.Time
	CreatedAt               time.Time
	UpdatedAt               time.Time
}

// Bid 报价行（bids 表 7 列，S6）。金额为十进制字符串（GC26，禁浮点）；
// UpdatedAt 首次报价为 nil、仅值变化时写入（同值重提交不刷新，S6）。
type Bid struct {
	ID            string
	SourcingID    string
	SupplierID    string
	QuoteAmount   string
	QuoteLeadDays int
	UpdatedAt     *time.Time
	CreatedAt     time.Time
}

// BidInput 报价入参（S6 / §9.4 POST /sourcing/{id}/bids）——组件⑥ DTO 映射的共用输入模型。
type BidInput struct {
	QuoteAmount   string
	QuoteLeadDays int
}

// SelectInput 选定入参（S12 / §9.4 POST /sourcing/{id}/select）。
type SelectInput struct {
	SupplierID      string
	SelectionSource string
}

// Actor 调用方身份（REST 认证用户；系统动作用 user_id="-" 的审计口径在 service 层表达）。
type Actor struct {
	UserID string
	Role   string
}

// OrderConfirmedEvent order.confirmed 消费入站结构（§2.2 / S2）。
// QualityStandard 用指针区分「缺失」（= 非法事件，按 OB7 重试 / 死信，不静默取 0）与显式 0（NONE）。
type OrderConfirmedEvent struct {
	EventID         string          `json:"event_id"`
	OrderID         string          `json:"order_id"`
	SalesID         *string         `json:"sales_id"`
	Categories      []string        `json:"categories"`
	QualityStandard *int            `json:"quality_standard"`
	Items           []ConfirmedItem `json:"items"`
}

// ConfirmedItem 明细快照元素（product_name / spec / qty，S1 items 的唯一数据源）。
// Qty 用指针区分缺失与 0（缺失即非法事件，S2）。
type ConfirmedItem struct {
	ProductName string `json:"product_name"`
	Spec        string `json:"spec"`
	Qty         *int   `json:"qty"`
}

// OrderCancelledEvent order.cancelled 消费入站结构（§2.2 / S17）。
type OrderCancelledEvent struct {
	EventID string `json:"event_id"`
	OrderID string `json:"order_id"`
}

// SourcingListQuery 列表查询（service 入口，含调用方与分页）。
type SourcingListQuery struct {
	Actor        Actor
	Statuses     []string
	BidSubmitted *bool
	Win          *bool
	Page         int
	PageSize     int
}

// SourcingListFilter 列表查询（store 口径：角色已展开为谓词所需的两值）。
type SourcingListFilter struct {
	ActorRole    string
	ActorID      string
	Statuses     []string
	BidSubmitted *bool
	Win          *bool
	Page         int
	PageSize     int
}

// SourcingListItem 列表行：领域行 + SUP 视角的 bid_submitted
// （store 以 EXISTS 子查询一次性带出；内部视角不输出该字段，由 handler 视图裁剪）。
type SourcingListItem struct {
	SourcingRequest
	BidSubmitted bool
}

// SourcingPage 列表分页响应模型。
type SourcingPage struct {
	Items    []SourcingListItem
	Total    int64
	Page     int
	PageSize int
}

// SourcingDetail 详情：领域行全量 + 内部视角 bids（quote_amount 数值升序）+
// SUP 视角 OwnBid（自身报价，无报价 nil → 渲染 bid=null，§9.4）。
type SourcingDetail struct {
	Request SourcingRequest
	Bids    []Bid
	OwnBid  *Bid
}

// MyBidsQuery 我的历史报价查询（S23；win 缺省不过滤）。
type MyBidsQuery struct {
	Win      *bool
	Page     int
	PageSize int
}

// MyBidsPage 我的历史报价分页响应模型（行字段 = SupplierBid，S23 响应七字段）。
type MyBidsPage struct {
	Items    []SupplierBid
	Total    int64
	Page     int
	PageSize int
}

// SupplierPage active 供应商名录分页响应模型（§9.4，supplier_id ASC）。
type SupplierPage struct {
	Items    []Supplier
	Total    int64
	Page     int
	PageSize int
}

// SupplierStatsQuery 供应商竞标成功率查询（S21；TimeFrom/TimeTo 各自缺省 = 该侧不限）。
type SupplierStatsQuery struct {
	SupplierID *string
	TimeFrom   *time.Time
	TimeTo     *time.Time
}

// SupplierStatsPage 供应商竞标成功率响应（全量、不分页，GC23 例外）。
type SupplierStatsPage struct {
	Items []SupplierBidStats
}

// DeadLetterPage 双死信归一列表分页响应模型。
type DeadLetterPage struct {
	Items    []DeadLetterItem
	Total    int64
	Page     int
	PageSize int
}
