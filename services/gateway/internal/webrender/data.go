package webrender

import "html/template"

// 本文件只声明被动 DTO：字段逐项对齐 plan 组件 07 的「模板数据契约」表与所指权威行。
// 金额一律十进制字符串、时间一律 ISO 8601 UTC（FE1 / FE11），后端不做显示层数值换算。

// CurrentUserPageData 是 U23 的 15 字段全集，三端 base 公共消费
// （Header / 账号安全 / AD1 强制改密 / CL58 补发判断）。
type CurrentUserPageData struct {
	UserID             string `json:"user_id"`
	Email              string `json:"email"`
	Name               string `json:"name"`
	Role               string `json:"role"`
	Language           string `json:"language"`
	Country            string `json:"country"`
	RegionID           int    `json:"region_id"`
	RegionName         string
	Status             string `json:"status"`
	MustChangePassword bool   `json:"must_change_password"`
	SalesID            string `json:"sales_id"`
	CertID             string `json:"cert_id"`
	CertStatus         string `json:"cert_status"`
	CertIssuedAt       string `json:"cert_issued_at"`
	CreatedAt          string `json:"created_at"`
}

// ErrorPageData 由 apperr.NewErrorResponse 构造后传入，模板只读这三项。
type ErrorPageData struct {
	Code    int
	Message string
	TraceID string
}

// PaginationView 是 GC23 分页信封的展示部分。
type PaginationView struct {
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// ProductListItem 是 §9.2 GET /products 列表项（SPU 花色系列）。
type ProductListItem struct {
	ProductID    string `json:"product_id"`
	Name         string `json:"name"`
	Pattern      string `json:"pattern"`
	Category     string `json:"category"`
	ThumbnailURL string `json:"thumbnail_url"`
	PriceFrom    string `json:"price_from"`
}

// ProductListData 是 /api/v1/products 页面数据。
type ProductListData struct {
	Items      []ProductListItem `json:"items"`
	Pagination PaginationView
	Categories []CategoryOption `json:"categories"`
	Quality    string
}

// CategoryOption 是 §9.2 GET /categories 的 {id, code, name}。
type CategoryOption struct {
	ID   string `json:"id"`
	Code string
	Name string `json:"name"`
}

// SKUView 是 §9.2 详情的 SKU 行。
type SKUView struct {
	SKU       string `json:"sku_id"`
	ShapeCode string `json:"shape_code"`
	SizeLabel string `json:"size_label"`
	Specs     string `json:"specs"`
	MOQ       int64  `json:"moq"`
	Price     string `json:"price"`
}

// GalleryImage 是详情轮播项。
type GalleryImage struct {
	ThumbnailURL string `json:"thumbnail_url"`
}

// ProductDetailData 是 /api/v1/products/{id} 页面数据。
// Description 是**唯一**经 safeRichHTML 净化的富文本字段（GC38）；
// 类型必须是 template.HTML，否则 html/template 会对已净化内容二次转义。
type ProductDetailData struct {
	ProductID            string `json:"product_id"`
	Name                 string `json:"name"`
	Pattern              string `json:"pattern"`
	Category             string `json:"category"`
	Description          template.HTML
	Featured             bool           `json:"featured"`
	GalleryImages        []GalleryImage `json:"gallery_images"`
	DetailImageURL       string         `json:"detail_image_url"`
	AvailableCouponCount *int64         `json:"available_coupon_count"`
	SKUs                 []SKUView      `json:"skus"`
	Quality              string
}

// HomeData 是 / 首页数据（PR22 在售推荐 + 宣传位 + 认证区块）。
type HomeData struct {
	Products      []ProductListItem  `json:"products"`
	Promotions    []PromotionItem    `json:"promotions"`
	Coupons       []CouponView       `json:"coupons"`
	Notifications []NotificationItem `json:"notifications"`
	InboxUnread   int64
	SessionUnread int64
	Authenticated bool
}

// PromotionItem 是 §9.2 GET /promotions 的 items[]。
type PromotionItem struct {
	ObjectKey string `json:"object_key"`
	PublicURL string `json:"public_url"`
}

// CouponView 是 §9.2 GET /coupons/available 行（发放时快照）。
type CouponView struct {
	CouponID      string `json:"coupon_id"`
	TemplateID    string `json:"template_id"`
	Name          string `json:"name"`
	DiscountRate  string `json:"discount_rate"`
	CategoryScope string `json:"category_scope"`
	Pattern       string `json:"pattern"`
	MinOrderQty   int64  `json:"min_order_qty"`
	RegionScope   string `json:"region_scope"`
	ValidFrom     string `json:"valid_from"`
	ValidTo       string `json:"valid_to"`
}

// OrderListItem 是 OR11 列表字段；supplier 视角由取数器删除金额与客户/sales 字段。
type OrderListItem struct {
	OrderID          string `json:"order_id"`
	OrderNo          string `json:"order_no"`
	Status           string `json:"status"`
	StatusLabel      string
	QualityStandard  int64  `json:"quality_standard"`
	CustomerID       string `json:"customer_id"`
	CustomerName     string `json:"customer_name"`
	SalesID          string `json:"sales_id"`
	SupplierID       string `json:"supplier_id"`
	SupplierLeadDays int64  `json:"supplier_lead_days"`
	CreatedAt        string `json:"created_at"`
	TotalAmount      string `json:"total_amount"`
	CouponAmount     string `json:"coupon_amount"`
	ShowMoney        bool
	ShowCustomer     bool
}

// OrderListData 是 /api/v1/orders 页面数据。
type OrderListData struct {
	Items      []OrderListItem `json:"items"`
	Pagination PaginationView
}

// OrderItemView 是 OR11 的 order_items[] 行。
type OrderItemView struct {
	SKU           string `json:"sku_id"`
	ProductID     string `json:"product_id"`
	ProductName   string `json:"product_name"`
	Spec          string `json:"spec"`
	Category      string `json:"category"`
	Pattern       string `json:"pattern"`
	Qty           int64  `json:"qty"`
	OriginalPrice string `json:"original_price"`
}

// QCReportView 是质检报告行；supplier 视角删除 ReportObjectKeys。
type QCReportView struct {
	Result           string   `json:"result"`
	ReworkReason     string   `json:"rework_reason"`
	ReportObjectKeys []string `json:"report_object_keys"`
	CreatedAt        string   `json:"created_at"`
}

// ProgressView 是生产进度行。
type ProgressView struct {
	StageName string `json:"stage_name"`
	Percent   int64  `json:"percent"`
	Remark    string `json:"remark"`
	CreatedAt string `json:"created_at"`
}

// ShippingView 是出运信息。
type ShippingView struct {
	VesselName  string `json:"vessel_name"`
	VoyageNo    string `json:"voyage_no"`
	ContainerNo string `json:"container_no"`
	ETD         string `json:"etd"`
	BLObjectKey string `json:"bl_object_key"`
}

// OrderDetailData 是 /api/v1/orders/{id} 页面数据（OR11 详情字段集）。
type OrderDetailData struct {
	OrderListItem
	OrderItems          []OrderItemView   `json:"order_items"`
	StatusTimestamps    []StatusTimestamp `json:"status_timestamps"`
	PaymentNo           string            `json:"payment_no"`
	PaymentStatus       string            `json:"payment_status"`
	Shipping            *ShippingView     `json:"shipping"`
	FulfillmentProgress []ProgressView    `json:"fulfillment_progress"`
	QCReports           []QCReportView    `json:"qc_reports"`
	PreparedAt          string            `json:"prepared_at"`
	ShowMoney           bool
	ShowCustomer        bool
	ShowQCObjectKeys    bool
}

// StatusTimestamp 是九节点时间线 + 取消节点（O1 的状态时间戳列为唯一数据源）。
type StatusTimestamp struct {
	Node string
	At   string
}

// ContractData 是合同独立原文（GW9a③）：HTML 逐字节输出，不套 base、无 partial。
type ContractData struct {
	HTML string `json:"html"`
}

// CashierData 是 OR19 / PAY11 的收银台字段集。
type CashierData struct {
	PaymentNo   string `json:"payment_no"`
	Status      string `json:"status"`
	PaymentType string `json:"payment_type"`
	Amount      string `json:"amount"`
	Currency    string `json:"currency_code"`
	ExpireAt    string `json:"expire_at"`
	PayToken    string `json:"pay_token"`
	OrderID     string `json:"order_id"`
}

// NotificationItem 是 N32/N34 的 inbox 行（id 为 ObjectId hex）。
type NotificationItem struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Read      bool   `json:"read"`
	RefType   string `json:"ref_type"`
	RefID     string `json:"ref_id"`
	CreatedAt string `json:"created_at"`
}

// NotificationListData 是 /api/v1/notifications 页面数据。
type NotificationListData struct {
	Items       []NotificationItem `json:"items"`
	NextCursor  string             `json:"next_cursor"`
	Type        string             `json:"type"`
	CreatedFrom string             `json:"created_from"`
	CreatedTo   string             `json:"created_to"`
}

// ConversationItem 是 N39 的会话列表行。
type ConversationItem struct {
	ConversationID string `json:"conversation_id"`
	PeerUserID     string `json:"peer_user_id"`
	PeerName       string `json:"peer_name"`
	PeerRole       string `json:"peer_role"`
	LastMessage    string `json:"last_message"`
	LastMessageAt  string `json:"last_message_at"`
	UnreadCount    int64  `json:"unread_count"`
}

// ConversationListData 是 /api/v1/conversations 页面数据。
type ConversationListData struct {
	Items      []ConversationItem `json:"items"`
	NextCursor string             `json:"next_cursor"`
}

// SourcingListItem 按 §9.4 角色裁剪：内部视角为 S1 完整列（无 items/top3），
// supplier 视角为显式白名单八字段。
type SourcingListItem struct {
	ID              string   `json:"id"`
	Status          string   `json:"status"`
	Deadline        string   `json:"deadline"`
	Categories      []string `json:"categories"`
	QualityStandard int64    `json:"quality_standard"`
	BidSubmitted    bool     `json:"bid_submitted"`
	SelectedAt      string   `json:"selected_at"`
	SupplierID      string   `json:"supplier_id"`
	CreatedAt       string   `json:"created_at"`
	OrderID         string   `json:"order_id"`
	SalesID         string   `json:"sales_id"`
	QuoteCount      int64    `json:"quote_count"`
	InternalView    bool
}

// SourcingListData 是 /api/v1/sourcing 页面数据。
type SourcingListData struct {
	Items      []SourcingListItem `json:"items"`
	Pagination PaginationView
}

// BidView 是 S6 的报价对象。
type BidView struct {
	SourcingID    string `json:"sourcing_id"`
	QuoteAmount   string `json:"quote_amount"`
	QuoteLeadDays int64  `json:"quote_lead_days"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
	Win           bool   `json:"win"`
	Status        string `json:"status"`
	SupplierID    string `json:"supplier_id"`
	SupplierName  string `json:"supplier_name"`
	Score         string `json:"score"`
}

// SourcingItemView 是 S1 明细快照行。
type SourcingItemView struct {
	Category        string `json:"category"`
	QualityStandard int64  `json:"quality_standard"`
	Qty             int64  `json:"qty"`
}

// SourcingDetailData 是 /api/v1/sourcing/{id} 页面数据。
type SourcingDetailData struct {
	SourcingListItem
	Items        []SourcingItemView `json:"items"`
	Bids         []BidView          `json:"bids"`
	Top3         []BidView          `json:"top3"`
	Bid          *BidView           `json:"bid"`
	QuoteCount   int64              `json:"quote_count"`
	ManualRoster []SupplierOption
	InternalView bool
}

// SupplierOption 是 /sourcing/suppliers 的 active 名录行。
type SupplierOption struct {
	SupplierID   string `json:"supplier_id"`
	SupplierName string `json:"supplier_name"`
	Status       string `json:"status"`
}

// BidListData 是 /api/v1/sourcing/bids 页面数据（S23）。
type BidListData struct {
	Items      []BidView `json:"items"`
	Pagination PaginationView
}

// AdminProductRow 是管理端产品行（公开列表字段 + status/description/featured）。
type AdminProductRow struct {
	ProductListItem
	Status      string `json:"status"`
	Description string `json:"description"`
	Featured    bool   `json:"featured"`
}

// AdminProductListData 是 /api/v1/admin/products 页面数据。
type AdminProductListData struct {
	Items      []AdminProductRow `json:"items"`
	Pagination PaginationView
	Categories []CategoryOption `json:"categories"`
}

// AdminProductDetailData 是 /api/v1/admin/products/{id} 编辑表单数据。
type AdminProductDetailData struct {
	AdminProductRow
	GalleryImages  []GalleryImage   `json:"gallery_images"`
	DetailImageURL string           `json:"detail_image_url"`
	SKUs           []AdminSKUView   `json:"skus"`
	Categories     []CategoryOption `json:"categories"`
}

// AdminSKUView 是管理端 SKU 行（含 base_price）。
type AdminSKUView struct {
	SKUView
	BasePrice string `json:"base_price"`
}

// CustomerRow 是 U16 客户列表项。
type CustomerRow struct {
	UserID       string `json:"user_id"`
	Email        string `json:"email"`
	Name         string `json:"name"`
	RegionID     int64  `json:"region_id"`
	Country      string `json:"country"`
	Language     string `json:"language"`
	Status       string `json:"status"`
	SalesID      string `json:"sales_id"`
	SalesBoundAt string `json:"sales_bound_at"`
	CreatedAt    string `json:"created_at"`
}

// CustomerListData 是 /api/v1/admin/customers 页面数据。
type CustomerListData struct {
	Items      []CustomerRow `json:"items"`
	Pagination PaginationView
}

// OrderStatusCount 是客户详情的十状态分布行（AD52：逐状态调 orders 读 total）。
type OrderStatusCount struct {
	Status string `json:"status"`
	Total  int64  `json:"total"`
}

// CustomerDetailData 是 /api/v1/admin/customers/{id} 页面数据。
type CustomerDetailData struct {
	CustomerRow
	StatusCounts []OrderStatusCount
}

// SupplierTag 是 U9 能力标签。
type SupplierTag struct {
	Category        string `json:"category"`
	QualityStandard int64  `json:"quality_standard"`
}

// SupplierRow 是 U19 供应商列表项。
type SupplierRow struct {
	UserID      string        `json:"user_id"`
	Email       string        `json:"email"`
	Name        string        `json:"name"`
	Country     string        `json:"country"`
	RegionID    int64         `json:"region_id"`
	Language    string        `json:"language"`
	Status      string        `json:"status"`
	CreatedAt   string        `json:"created_at"`
	Tags        []SupplierTag `json:"tags"`
	TotalBids   int64         `json:"total_bids"`
	Wins        int64         `json:"wins"`
	WinRate     string        `json:"win_rate"`
	StatsFailed bool
}

// SupplierListData 是 /api/v1/admin/suppliers 页面数据。
type SupplierListData struct {
	Items      []SupplierRow `json:"items"`
	Pagination PaginationView
}

// SupplierDetailData 是 /api/v1/admin/suppliers/{id} 页面数据。
type SupplierDetailData struct {
	SupplierRow
	Categories []CategoryOption `json:"categories"`
}

// CouponTemplateRow 是 PR12 全字段。
type CouponTemplateRow struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	DiscountRate  string `json:"discount_rate"`
	CategoryScope string `json:"category_scope"`
	Pattern       string `json:"pattern"`
	MinOrderQty   int64  `json:"min_order_qty"`
	RegionScope   string `json:"region_scope"`
	TargetScope   string `json:"target_scope"`
	ValidFrom     string `json:"valid_from"`
	ValidTo       string `json:"valid_to"`
	Enabled       bool   `json:"enabled"`
	ScheduleType  string `json:"schedule_type"`
	TriggerType   string `json:"trigger_type"`
	CreatedAt     string `json:"created_at"`
}

// CouponTemplateListData 是 /api/v1/admin/coupon-templates 页面数据（含 AD59 两组统计）。
type CouponTemplateListData struct {
	Items      []CouponTemplateRow `json:"items"`
	Pagination PaginationView
	Stats      []CouponStatsRow `json:"stats"`
	Usages     []CouponUsageRow `json:"usages"`
}

// CouponStatsRow 是 §9.2 /admin/coupons/stats 行。
type CouponStatsRow struct {
	TemplateID   string `json:"template_id"`
	IssuedCount  int64  `json:"issued_count"`
	UsedCount    int64  `json:"used_count"`
	ExpiredCount int64  `json:"expired_count"`
}

// CouponUsageRow 是 §9.2 /admin/coupons/usages 行。
type CouponUsageRow struct {
	OrderID    string `json:"order_id"`
	CustomerID string `json:"customer_id"`
	RedeemedAt string `json:"redeemed_at"`
}

// EmployeeRow 是 U18 员工字段（绝不含 password/token）。
type EmployeeRow struct {
	UserID             string `json:"user_id"`
	Email              string `json:"email"`
	Name               string `json:"name"`
	Role               string `json:"role"`
	EmployeeNo         string `json:"employee_no"`
	RegionID           int64  `json:"region_id"`
	Country            string `json:"country"`
	Language           string `json:"language"`
	Status             string `json:"status"`
	MustChangePassword bool   `json:"must_change_password"`
	CreatedAt          string `json:"created_at"`
}

// EmployeeListData 是 /api/v1/admin/employees 页面数据。
type EmployeeListData struct {
	Items      []EmployeeRow `json:"items"`
	Pagination PaginationView
	Inspectors []EmployeeOption `json:"inspectors"`
}

// EmployeeOption 是 OR15 指派驻场监造的下拉项。
type EmployeeOption struct {
	UserID     string `json:"user_id"`
	Name       string `json:"name"`
	EmployeeNo string `json:"employee_no"`
}

// CertificateRow 是 U21① 的证书管理行。
type CertificateRow struct {
	CertID       string `json:"cert_id"`
	CertStatus   string `json:"cert_status"`
	CertIssuedAt string `json:"cert_issued_at"`
	Email        string `json:"email"`
	Name         string `json:"name"`
	StatusLabel  string
}

// CertificateListData 是 /api/v1/admin/certificates 页面数据。
type CertificateListData struct {
	Items      []CertificateRow `json:"items"`
	Pagination PaginationView
}

// OpsRow 是 OR20 四组待人工处理行的归一字段。
type OpsRow struct {
	ID         string `json:"id"`
	Source     string `json:"source"`
	OrderNo    string `json:"order_no"`
	Action     string `json:"action"`
	Reason     string `json:"reason"`
	RetryCount int64  `json:"retry_count"`
	EventType  string `json:"event_type"`
	CreatedAt  string `json:"created_at"`
	Replayable bool   `json:"replayable"`
	Degraded   bool
}

// OpsListData 是 /api/v1/admin/ops/saga-compensations 页面数据（同页加载其余三类）。
type OpsListData struct {
	SagaCompensations      []OpsRow
	PaymentReopenExhausted []OpsRow
	StuckOrders            []OpsRow
	DeadLetters            map[string][]OpsRow
	SagaPagination         PaginationView
	DeadLetterCursor       map[string]string
}

// AuditRow 是 AD67 七字段。
type AuditRow struct {
	Timestamp string `json:"timestamp"`
	Service   string `json:"service"`
	UserID    string `json:"user_id"`
	Action    string `json:"action"`
	Resource  string `json:"resource"`
	Result    string `json:"result"`
	TraceID   string
}

// AuditPageData 是 /api/v1/admin/audit-logs 页面数据。
type AuditPageData struct {
	Total    int64      `json:"total"`
	Page     int        `json:"page"`
	PageSize int        `json:"page_size"`
	Items    []AuditRow `json:"items"`
}

// DashboardCard 是管理后台单卡的展示形态：失败时 Degraded=true，页面显示 "—"。
type DashboardCard struct {
	Name     string `json:"name"`
	Degraded bool
	Fields   []DashboardField
}

// DashboardField 是卡片内的一个展示字段（金额保持字符串）。
type DashboardField struct {
	Label string
	Value string
}

// DashboardRegionRow 是 by_region 的展示行（区域名已由 dashboard 映射）。
type DashboardRegionRow struct {
	RegionID    uint32 `json:"region_id"`
	RegionName  string
	OrderCount  int64
	TotalAmount string `json:"total_amount"`
	Currency    string `json:"currency_code"`
}

// DashboardCategoryRow 是品类展示行（code → 显示名，失败回退 code）。
type DashboardCategoryRow struct {
	Code        string
	Name        string `json:"name"`
	OrderCount  int64
	TotalAmount string `json:"total_amount"`
	Currency    string `json:"currency_code"`
	Count       int64
}

// DashboardPageData 是 /api/v1/dashboard 页面数据。
type DashboardPageData struct {
	Cards      []DashboardCard
	Regions    []DashboardRegionRow
	Categories []DashboardCategoryRow `json:"categories"`
}

// SupplierPageData 是 /supplier 页面数据（SP4/SP5/SP6）。
type SupplierPageData struct {
	PendingQuotes    int64
	WonAuctions      int64
	ActiveOrders     int64
	SourcingDegraded bool
	OrderDegraded    bool
}
