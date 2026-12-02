package webrender

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/locale"
)

// fetchJSON 是所有主动取数的共用出口：沿用调用方传入的页面 ctx（含 UPSTREAM_TIMEOUT
// 剩余预算与入口取消），检查业务状态、关闭 body，再解码到页面 DTO。
// 业务错误保留其 envelope 的 code/message，不伪装成网络错误（GW9）。
func fetchJSON(ctx context.Context, pc *PageContext, service, path string, query url.Values, out any) error {
	if pc.Fetch == nil {
		return fmt.Errorf("webrender: PageContext.Fetch is nil")
	}
	resp, err := pc.Fetch.Fetch(ctx, service, http.MethodGet, path, pc.AccessToken, query)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("webrender: read %s body: %w", service, err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var env struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &env) == nil && env.Code != 0 {
			return &apperr.AppError{Code: env.Code, Message: env.Message, HTTPStatus: apperr.HTTPStatus(env.Code)}
		}
		e := apperr.ErrServiceUnavailable
		return &e
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("webrender: decode %s response: %w", service, err)
	}
	return nil
}

// pathParam 取实际请求路径的最后一段（详情页的 {id} / {payment_no}）。
func pathParam(pc *PageContext) string {
	if pc.Request == nil {
		return ""
	}
	segs := strings.Split(strings.Trim(pc.Request.URL.Path, "/"), "/")
	return segs[len(segs)-1]
}

// listEnvelope 是 GC23 分页信封。
type listEnvelope struct {
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

func (e listEnvelope) view() PaginationView {
	return PaginationView(e)
}

// fetchCurrentUser 是 FE12 的公共取数：U23 全 15 字段，每请求恰一次。
func fetchCurrentUser(ctx context.Context, pc *PageContext) error {
	var raw struct {
		UserID             string `json:"user_id"`
		Email              string `json:"email"`
		Name               string `json:"name"`
		Role               string `json:"role"`
		Language           string `json:"language"`
		Country            string `json:"country"`
		RegionID           int    `json:"region_id"`
		RegionName         string `json:"region_name"`
		Status             string `json:"status"`
		MustChangePassword bool   `json:"must_change_password"`
		SalesID            string `json:"sales_id"`
		CertID             string `json:"cert_id"`
		CertStatus         string `json:"cert_status"`
		CertIssuedAt       string `json:"cert_issued_at"`
		CreatedAt          string `json:"created_at"`
	}
	if err := fetchJSON(ctx, pc, "user-svc", "/api/v1/users/me", nil, &raw); err != nil {
		return err
	}
	regionName := raw.RegionName
	if regionName == "" {
		if name, err := locale.RegionNameInt(raw.RegionID); err == nil {
			regionName = name
		}
	}
	pc.CurrentUser = &CurrentUserPageData{
		UserID: raw.UserID, Email: raw.Email, Name: raw.Name, Role: raw.Role,
		Language: raw.Language, Country: raw.Country, RegionID: raw.RegionID, RegionName: regionName,
		Status: raw.Status, MustChangePassword: raw.MustChangePassword, SalesID: raw.SalesID,
		CertID: raw.CertID, CertStatus: raw.CertStatus, CertIssuedAt: raw.CertIssuedAt, CreatedAt: raw.CreatedAt,
	}
	return nil
}

// productRowJSON 是 §9.2 公开列表项。
type productRowJSON struct {
	ProductID    string `json:"product_id"`
	Name         string `json:"name"`
	Pattern      string `json:"pattern"`
	Category     string `json:"category"`
	ThumbnailURL string `json:"thumbnail_url"`
	PriceFrom    string `json:"price_from"`
	Status       string `json:"status"`
	Description  string `json:"description"`
	Featured     bool   `json:"featured"`
}

func (r productRowJSON) view() ProductListItem {
	return ProductListItem{
		ProductID: r.ProductID, Name: r.Name, Pattern: r.Pattern, Category: r.Category,
		ThumbnailURL: r.ThumbnailURL, PriceFrom: r.PriceFrom,
	}
}

func fetchCategories(ctx context.Context, pc *PageContext) []CategoryOption {
	var items []CategoryOption
	// 材质名录失败不拖垮整页：下拉退化为空，模板按 code 显示。
	_ = fetchJSON(ctx, pc, "product-svc", "/api/v1/categories", nil, &items)
	return items
}

func fetchProductList(ctx context.Context, pc *PageContext) error {
	q := url.Values{}
	for _, k := range []string{"category", "quality_standard", "sort", "page", "page_size", "limit", "featured"} {
		if v := pc.Query.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	var raw struct {
		listEnvelope
		Items []productRowJSON `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", "/api/v1/products", q, &raw); err != nil {
		return err
	}
	data := ProductListData{Pagination: raw.view(), Categories: fetchCategories(ctx, pc), Quality: pc.Query.Get("quality_standard")}
	for _, it := range raw.Items {
		data.Items = append(data.Items, it.view())
	}
	pc.Page = data
	return nil
}

func fetchProductDetail(ctx context.Context, pc *PageContext) error {
	var raw struct {
		productRowJSON
		GalleryImages        []GalleryImage `json:"gallery_images"`
		DetailImageURL       string         `json:"detail_image_url"`
		AvailableCouponCount *int64         `json:"available_coupon_count"`
		SKUs                 []struct {
			SKU       string `json:"sku_id"`
			ShapeCode string `json:"shape_code"`
			SizeLabel string `json:"size_label"`
			Specs     string `json:"specs"`
			MOQ       int64  `json:"moq"`
			Price     string `json:"price"`
		} `json:"skus"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", pc.Request.URL.Path, pc.Query, &raw); err != nil {
		return err
	}
	data := ProductDetailData{
		ProductID: raw.ProductID, Name: raw.Name, Pattern: raw.Pattern, Category: raw.Category,
		// description 是唯一富文本字段：净化后才标记为可信 HTML（GW9a②）。
		Description:          safeRichHTML(raw.Description),
		Featured:             raw.Featured,
		GalleryImages:        raw.GalleryImages,
		DetailImageURL:       raw.DetailImageURL,
		AvailableCouponCount: raw.AvailableCouponCount,
		Quality:              pc.Query.Get("quality_standard"),
	}
	for _, s := range raw.SKUs {
		data.SKUs = append(data.SKUs, SKUView{SKU: s.SKU, ShapeCode: s.ShapeCode, SizeLabel: s.SizeLabel, Specs: s.Specs, MOQ: s.MOQ, Price: s.Price})
	}
	pc.Page = data
	return nil
}

func fetchHome(ctx context.Context, pc *PageContext) error {
	data := HomeData{Authenticated: pc.AccessToken != ""}
	var products struct {
		Items []productRowJSON `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", "/api/v1/products", url.Values{"sort": {"newest"}, "limit": {"8"}}, &products); err != nil {
		return err
	}
	for _, it := range products.Items {
		data.Products = append(data.Products, it.view())
	}
	var promos struct {
		Items []PromotionItem `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", "/api/v1/promotions", nil, &promos); err != nil {
		return err
	}
	data.Promotions = promos.Items

	// 有效 customer 身份才追加认证区块；匿名整块省略。
	if pc.Role == jwtx.RoleCustomer && pc.AccessToken != "" {
		var coupons []CouponView
		if err := fetchJSON(ctx, pc, "product-svc", "/api/v1/coupons/available", nil, &coupons); err != nil {
			return err
		}
		data.Coupons = coupons
		var inbox struct {
			Items []NotificationItem `json:"items"`
		}
		if err := fetchJSON(ctx, pc, "notify-svc", "/api/v1/notifications", url.Values{"limit": {"5"}}, &inbox); err != nil {
			return err
		}
		data.Notifications = inbox.Items
		var inboxUnread, sessionUnread struct {
			UnreadCount int64 `json:"unread_count"`
		}
		if err := fetchJSON(ctx, pc, "notify-svc", "/api/v1/notifications/unread-count", nil, &inboxUnread); err != nil {
			return err
		}
		if err := fetchJSON(ctx, pc, "notify-svc", "/api/v1/conversations/unread-count", nil, &sessionUnread); err != nil {
			return err
		}
		data.InboxUnread, data.SessionUnread = inboxUnread.UnreadCount, sessionUnread.UnreadCount
	}
	pc.Page = data
	return nil
}

// orderRowJSON 是 OR11 列表字段。
type orderRowJSON struct {
	OrderID          string `json:"order_id"`
	OrderNo          string `json:"order_no"`
	Status           string `json:"status"`
	QualityStandard  int64  `json:"quality_standard"`
	CustomerID       string `json:"customer_id"`
	CustomerName     string `json:"customer_name"`
	SalesID          string `json:"sales_id"`
	SupplierID       string `json:"supplier_id"`
	SupplierLeadDays int64  `json:"supplier_lead_days"`
	CreatedAt        string `json:"created_at"`
	TotalAmount      string `json:"total_amount"`
	CouponAmount     string `json:"coupon_amount"`
}

// customerInternalStatuses 是 CL42 / OR3 的客户视角状态映射（仅展示层，不改状态机）。
var customerInternalStatuses = map[string]string{
	"SOURCING":          "寻源排产中",
	"SOURCING_REVIEW":   "寻源排产中",
	"SUPPLIER_SELECTED": "寻源排产中",
}

func (r orderRowJSON) view(role string) OrderListItem {
	item := OrderListItem{
		OrderID: r.OrderID, OrderNo: r.OrderNo, Status: r.Status, StatusLabel: r.Status,
		QualityStandard: r.QualityStandard, SupplierID: r.SupplierID,
		SupplierLeadDays: r.SupplierLeadDays, CreatedAt: r.CreatedAt,
		ShowMoney: role != jwtx.RoleSupplier, ShowCustomer: role != jwtx.RoleSupplier,
	}
	if role == jwtx.RoleCustomer {
		if label, ok := customerInternalStatuses[r.Status]; ok {
			item.StatusLabel = label
		}
	}
	if item.ShowMoney {
		item.TotalAmount, item.CouponAmount = r.TotalAmount, r.CouponAmount
	}
	if item.ShowCustomer {
		item.CustomerID, item.CustomerName, item.SalesID = r.CustomerID, r.CustomerName, r.SalesID
	}
	return item
}

func fetchOrderList(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []orderRowJSON `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "order-svc", "/api/v1/orders", pc.Query, &raw); err != nil {
		return err
	}
	data := OrderListData{Pagination: raw.view()}
	for _, it := range raw.Items {
		data.Items = append(data.Items, it.view(pc.Role))
	}
	pc.Page = data
	return nil
}

func fetchOrderDetail(ctx context.Context, pc *PageContext) error {
	var raw struct {
		orderRowJSON
		OrderItems []struct {
			SKU           string `json:"sku_id"`
			ProductID     string `json:"product_id"`
			ProductName   string `json:"product_name"`
			Spec          string `json:"spec"`
			Category      string `json:"category"`
			Pattern       string `json:"pattern"`
			Qty           int64  `json:"qty"`
			OriginalPrice string `json:"original_price"`
		} `json:"order_items"`
		PaymentNo     string `json:"payment_no"`
		PaymentStatus string `json:"payment_status"`
		Shipping      *struct {
			VesselName  string `json:"vessel_name"`
			VoyageNo    string `json:"voyage_no"`
			ContainerNo string `json:"container_no"`
			ETD         string `json:"etd"`
			BLObjectKey string `json:"bl_object_key"`
		} `json:"shipping"`
		FulfillmentProgress []ProgressView `json:"fulfillment_progress"`
		QCReports           []struct {
			Result           string   `json:"result"`
			ReworkReason     string   `json:"rework_reason"`
			ReportObjectKeys []string `json:"report_object_keys"`
			CreatedAt        string   `json:"created_at"`
		} `json:"qc_reports"`
		PreparedAt       string `json:"prepared_at"`
		CreatedAt        string `json:"created_at"`
		ConfirmedAt      string `json:"confirmed_at"`
		SourcingAt       string `json:"sourcing_at"`
		SourcingReviewAt string `json:"sourcing_review_at"`
		SupplierSelectedAt string `json:"supplier_selected_at"`
		ProductionAt     string `json:"production_at"`
		QCPassedAt       string `json:"qc_passed_at"`
		ShippedAt        string `json:"shipped_at"`
		CompletedAt      string `json:"completed_at"`
		CancelledAt      string `json:"cancelled_at"`
	}
	if err := fetchJSON(ctx, pc, "order-svc", pc.Request.URL.Path, nil, &raw); err != nil {
		return err
	}
	isSupplier := pc.Role == jwtx.RoleSupplier
	data := OrderDetailData{
		OrderListItem: raw.view(pc.Role),
		PaymentNo:     raw.PaymentNo, PaymentStatus: raw.PaymentStatus,
		FulfillmentProgress: raw.FulfillmentProgress, PreparedAt: raw.PreparedAt,
		ShowMoney: !isSupplier, ShowCustomer: !isSupplier, ShowQCObjectKeys: !isSupplier,
	}
	// O1 的九个状态时间戳列是状态时间线唯一数据源；CANCELLED 为分支终态，单独展示。
	for _, node := range []struct{ name, at string }{
		{"PENDING", raw.CreatedAt}, {"CONFIRMED", raw.ConfirmedAt},
		{"SOURCING", raw.SourcingAt}, {"SOURCING_REVIEW", raw.SourcingReviewAt},
		{"SUPPLIER_SELECTED", raw.SupplierSelectedAt}, {"IN_PRODUCTION", raw.ProductionAt},
		{"QC_PASSED", raw.QCPassedAt}, {"SHIPPED", raw.ShippedAt}, {"COMPLETED", raw.CompletedAt},
		{"CANCELLED", raw.CancelledAt},
	} {
		if node.at != "" {
			data.StatusTimestamps = append(data.StatusTimestamps, StatusTimestamp{Node: node.name, At: node.at})
		}
	}
	for _, it := range raw.OrderItems {
		data.OrderItems = append(data.OrderItems, OrderItemView{
			SKU: it.SKU, ProductID: it.ProductID, ProductName: it.ProductName, Spec: it.Spec,
			Category: it.Category, Pattern: it.Pattern, Qty: it.Qty, OriginalPrice: it.OriginalPrice,
		})
	}
	if raw.Shipping != nil {
		data.Shipping = &ShippingView{
			VesselName: raw.Shipping.VesselName, VoyageNo: raw.Shipping.VoyageNo,
			ContainerNo: raw.Shipping.ContainerNo, ETD: raw.Shipping.ETD, BLObjectKey: raw.Shipping.BLObjectKey,
		}
	}
	for _, qc := range raw.QCReports {
		row := QCReportView{Result: qc.Result, ReworkReason: qc.ReworkReason, CreatedAt: qc.CreatedAt}
		if !isSupplier {
			row.ReportObjectKeys = qc.ReportObjectKeys
		}
		data.QCReports = append(data.QCReports, row)
	}
	pc.Page = data
	return nil
}

// fetchContract 取 order-svc 透传的 ca-svc html 原值（GW9a③ 冻结文档例外）。
func fetchContract(ctx context.Context, pc *PageContext) error {
	var raw struct {
		HTML string `json:"html"`
	}
	if err := fetchJSON(ctx, pc, "order-svc", pc.Request.URL.Path, nil, &raw); err != nil {
		return err
	}
	pc.Page = ContractData{HTML: raw.HTML}
	return nil
}

func fetchCashier(ctx context.Context, pc *PageContext) error {
	var raw struct {
		PaymentNo   string `json:"payment_no"`
		Status      string `json:"status"`
		PaymentType string `json:"payment_type"`
		Amount      string `json:"amount"`
		Currency    string `json:"currency_code"`
		ExpireAt    string `json:"expire_at"`
		PayToken    string `json:"pay_token"`
		OrderID     string `json:"order_id"`
	}
	// 收银台页面经 order-svc 的客户专属支付单端点取数（OR19）。
	if err := fetchJSON(ctx, pc, "order-svc", "/api/v1/payments/"+pathParam(pc), nil, &raw); err != nil {
		return err
	}
	pc.Page = CashierData{
		PaymentNo: raw.PaymentNo, Status: raw.Status, PaymentType: raw.PaymentType,
		Amount: raw.Amount, Currency: raw.Currency, ExpireAt: raw.ExpireAt,
		PayToken: raw.PayToken, OrderID: raw.OrderID,
	}
	return nil
}

func fetchNotifications(ctx context.Context, pc *PageContext) error {
	var raw struct {
		Items      []NotificationItem `json:"items"`
		NextCursor string             `json:"next_cursor"`
	}
	if err := fetchJSON(ctx, pc, "notify-svc", "/api/v1/notifications", pc.Query, &raw); err != nil {
		return err
	}
	pc.Page = NotificationListData{
		Items: raw.Items, NextCursor: raw.NextCursor,
		Type: pc.Query.Get("type"), CreatedFrom: pc.Query.Get("created_from"), CreatedTo: pc.Query.Get("created_to"),
	}
	return nil
}

func fetchConversations(ctx context.Context, pc *PageContext) error {
	var raw struct {
		Items      []ConversationItem `json:"items"`
		NextCursor string             `json:"next_cursor"`
	}
	if err := fetchJSON(ctx, pc, "notify-svc", "/api/v1/conversations", pc.Query, &raw); err != nil {
		return err
	}
	pc.Page = ConversationListData{Items: raw.Items, NextCursor: raw.NextCursor}
	return nil
}

// sourcingRowJSON 覆盖内部视角与 supplier 白名单两种形态。
type sourcingRowJSON struct {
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
}

func (r sourcingRowJSON) view(internal bool) SourcingListItem {
	item := SourcingListItem{
		ID: r.ID, Status: r.Status, Deadline: r.Deadline, Categories: r.Categories,
		QualityStandard: r.QualityStandard, BidSubmitted: r.BidSubmitted,
		SelectedAt: r.SelectedAt, SupplierID: r.SupplierID, InternalView: internal,
	}
	if internal {
		item.CreatedAt, item.OrderID, item.SalesID, item.QuoteCount = r.CreatedAt, r.OrderID, r.SalesID, r.QuoteCount
	}
	return item
}

func isInternalRole(role string) bool {
	switch role {
	case jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin:
		return true
	}
	return false
}

func fetchSourcingList(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []sourcingRowJSON `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "sourcing-svc", "/api/v1/sourcing", pc.Query, &raw); err != nil {
		return err
	}
	internal := isInternalRole(pc.Role)
	data := SourcingListData{Pagination: raw.view()}
	for _, it := range raw.Items {
		data.Items = append(data.Items, it.view(internal))
	}
	pc.Page = data
	return nil
}

func fetchSourcingDetail(ctx context.Context, pc *PageContext) error {
	var raw struct {
		sourcingRowJSON
		Items []SourcingItemView `json:"items"`
		Bids  []BidView          `json:"bids"`
		Top3  []BidView          `json:"top3"`
		Bid   *BidView           `json:"bid"`
	}
	if err := fetchJSON(ctx, pc, "sourcing-svc", pc.Request.URL.Path, nil, &raw); err != nil {
		return err
	}
	internal := isInternalRole(pc.Role)
	data := SourcingDetailData{
		SourcingListItem: raw.view(internal),
		Items:            raw.Items, Bids: raw.Bids, Top3: raw.Top3, Bid: raw.Bid,
		QuoteCount: raw.QuoteCount, InternalView: internal,
	}
	// quote_count>=3 只渲染 Top3 选择器；<3 改取 active 名录（S11/S12）。
	if internal && raw.QuoteCount < 3 {
		var roster struct {
			Items []SupplierOption `json:"items"`
		}
		if err := fetchJSON(ctx, pc, "sourcing-svc", "/api/v1/sourcing/suppliers", url.Values{"page_size": {"100"}}, &roster); err != nil {
			return err
		}
		data.ManualRoster = roster.Items
	}
	pc.Page = data
	return nil
}

func fetchBidList(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []BidView `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "sourcing-svc", "/api/v1/sourcing/bids", pc.Query, &raw); err != nil {
		return err
	}
	pc.Page = BidListData{Items: raw.Items, Pagination: raw.view()}
	return nil
}

func fetchAdminProducts(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []productRowJSON `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", "/api/v1/admin/products", pc.Query, &raw); err != nil {
		return err
	}
	data := AdminProductListData{Pagination: raw.view(), Categories: fetchCategories(ctx, pc)}
	for _, it := range raw.Items {
		data.Items = append(data.Items, AdminProductRow{ProductListItem: it.view(), Status: it.Status, Description: it.Description, Featured: it.Featured})
	}
	pc.Page = data
	return nil
}

func fetchAdminProductDetail(ctx context.Context, pc *PageContext) error {
	var raw struct {
		productRowJSON
		GalleryImages  []GalleryImage `json:"gallery_images"`
		DetailImageURL string         `json:"detail_image_url"`
		SKUs           []struct {
			SKU       string `json:"sku_id"`
			ShapeCode string `json:"shape_code"`
			SizeLabel string `json:"size_label"`
			Specs     string `json:"specs"`
			MOQ       int64  `json:"moq"`
			Price     string `json:"price"`
			BasePrice string `json:"base_price"`
		} `json:"skus"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", pc.Request.URL.Path, nil, &raw); err != nil {
		return err
	}
	data := AdminProductDetailData{
		AdminProductRow: AdminProductRow{ProductListItem: raw.view(), Status: raw.Status, Description: raw.Description, Featured: raw.Featured},
		GalleryImages:   raw.GalleryImages, DetailImageURL: raw.DetailImageURL,
		Categories: fetchCategories(ctx, pc),
	}
	for _, s := range raw.SKUs {
		data.SKUs = append(data.SKUs, AdminSKUView{
			SKUView:   SKUView{SKU: s.SKU, ShapeCode: s.ShapeCode, SizeLabel: s.SizeLabel, Specs: s.Specs, MOQ: s.MOQ, Price: s.Price},
			BasePrice: s.BasePrice,
		})
	}
	pc.Page = data
	return nil
}

func fetchAdminCustomers(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []CustomerRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "user-svc", "/api/v1/admin/customers", pc.Query, &raw); err != nil {
		return err
	}
	pc.Page = CustomerListData{Items: raw.Items, Pagination: raw.view()}
	return nil
}

// orderStatuses 是 OR1 的十态（AD52：客户详情逐状态读 total，不新增统计端点）。
var orderStatuses = []string{
	"PENDING", "CONFIRMED", "SOURCING", "SOURCING_REVIEW", "SUPPLIER_SELECTED",
	"IN_PRODUCTION", "QC_PASSED", "SHIPPED", "COMPLETED", "CANCELLED",
}

func fetchAdminCustomerDetail(ctx context.Context, pc *PageContext) error {
	var customer CustomerRow
	if err := fetchJSON(ctx, pc, "user-svc", pc.Request.URL.Path, nil, &customer); err != nil {
		return err
	}
	data := CustomerDetailData{CustomerRow: customer}
	id := pathParam(pc)
	for _, status := range orderStatuses {
		var env listEnvelope
		q := url.Values{"customer_id": {id}, "status": {status}, "page_size": {"1"}}
		if err := fetchJSON(ctx, pc, "order-svc", "/api/v1/orders", q, &env); err != nil {
			return err
		}
		data.StatusCounts = append(data.StatusCounts, OrderStatusCount{Status: status, Total: env.Total})
	}
	pc.Page = data
	return nil
}

func fetchAdminSuppliers(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []SupplierRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "user-svc", "/api/v1/admin/suppliers", pc.Query, &raw); err != nil {
		return err
	}
	data := SupplierListData{Pagination: raw.view(), Items: raw.Items}
	// 按 supplier_id 归并竞标统计；缺行补全零，只有 stats 请求失败才显示加载失败。
	var stats struct {
		Items []struct {
			SupplierID string  `json:"supplier_id"`
			TotalBids  int64   `json:"total_bids"`
			Wins       int64   `json:"wins"`
			WinRate    float64 `json:"win_rate"`
		} `json:"items"`
	}
	statsErr := fetchJSON(ctx, pc, "sourcing-svc", "/api/v1/sourcing/suppliers/stats", nil, &stats)
	byID := make(map[string]int, len(stats.Items))
	for i, s := range stats.Items {
		byID[s.SupplierID] = i
	}
	for i := range data.Items {
		if statsErr != nil {
			data.Items[i].StatsFailed = true
			continue
		}
		if idx, ok := byID[data.Items[i].UserID]; ok {
			s := stats.Items[idx]
			data.Items[i].TotalBids, data.Items[i].Wins = s.TotalBids, s.Wins
			data.Items[i].WinRate = strconv.FormatFloat(s.WinRate, 'f', -1, 64)
		}
	}
	pc.Page = data
	return nil
}

func fetchAdminSupplierDetail(ctx context.Context, pc *PageContext) error {
	var raw SupplierRow
	if err := fetchJSON(ctx, pc, "user-svc", pc.Request.URL.Path, nil, &raw); err != nil {
		return err
	}
	pc.Page = SupplierDetailData{SupplierRow: raw, Categories: fetchCategories(ctx, pc)}
	return nil
}

func fetchAdminCoupons(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []CouponTemplateRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", "/api/v1/admin/coupon-templates", pc.Query, &raw); err != nil {
		return err
	}
	data := CouponTemplateListData{Items: raw.Items, Pagination: raw.view()}
	var stats struct {
		Items []CouponStatsRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", "/api/v1/admin/coupons/stats", nil, &stats); err != nil {
		return err
	}
	data.Stats = stats.Items
	var usages struct {
		Items []CouponUsageRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "product-svc", "/api/v1/admin/coupons/usages", nil, &usages); err != nil {
		return err
	}
	data.Usages = usages.Items
	pc.Page = data
	return nil
}

func fetchAdminEmployees(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []EmployeeRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "user-svc", "/api/v1/admin/employees", pc.Query, &raw); err != nil {
		return err
	}
	data := EmployeeListData{Items: raw.Items, Pagination: raw.view()}
	var options struct {
		Items []EmployeeOption `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "user-svc", "/api/v1/admin/employees/options", url.Values{"role": {"inspector"}}, &options); err != nil {
		return err
	}
	data.Inspectors = options.Items
	pc.Page = data
	return nil
}

func fetchAdminCertificates(ctx context.Context, pc *PageContext) error {
	var raw struct {
		listEnvelope
		Items []CertificateRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "user-svc", "/api/v1/admin/certificates", pc.Query, &raw); err != nil {
		return err
	}
	data := CertificateListData{Pagination: raw.view()}
	for _, it := range raw.Items {
		// active 映射「有效」，不展示吊销时间、不渲染补发按钮（U21①）。
		if it.CertStatus == "active" {
			it.StatusLabel = "有效"
		} else {
			it.StatusLabel = it.CertStatus
		}
		data.Items = append(data.Items, it)
	}
	pc.Page = data
	return nil
}

// deadLetterServices 是 §九 通用约定 ⑥ 的五服务白名单（同页分别拉取）。
var deadLetterServices = []string{"order-svc", "user-svc", "sourcing-svc", "product-svc", "notify-svc"}

func fetchAdminOps(ctx context.Context, pc *PageContext) error {
	data := OpsListData{DeadLetters: make(map[string][]OpsRow, len(deadLetterServices)), DeadLetterCursor: map[string]string{}}
	var saga struct {
		listEnvelope
		Items []OpsRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "order-svc", "/api/v1/admin/ops/saga-compensations", pc.Query, &saga); err != nil {
		return err
	}
	data.SagaCompensations, data.SagaPagination = saga.Items, saga.view()

	var reopen struct {
		Items []OpsRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "order-svc", "/api/v1/admin/ops/payment-reopen-exhausted", nil, &reopen); err != nil {
		return err
	}
	data.PaymentReopenExhausted = reopen.Items

	var stuck struct {
		Items []OpsRow `json:"items"`
	}
	if err := fetchJSON(ctx, pc, "order-svc", "/api/v1/admin/ops/stuck-orders", nil, &stuck); err != nil {
		return err
	}
	data.StuckOrders = stuck.Items

	for _, svc := range deadLetterServices {
		var raw struct {
			Items      []OpsRow `json:"items"`
			NextCursor string   `json:"next_cursor"`
		}
		// MySQL 四服务用 page/page_size，notify-svc 用 cursor/limit（N34/N37）。
		q := url.Values{"page_size": {"20"}}
		if svc == "notify-svc" {
			q = url.Values{"limit": {"20"}}
		}
		if err := fetchJSON(ctx, pc, svc, "/api/v1/admin/ops/"+svc+"/dead-letters", q, &raw); err != nil {
			return err
		}
		data.DeadLetters[svc] = raw.Items
		data.DeadLetterCursor[svc] = raw.NextCursor
	}
	pc.Page = data
	return nil
}