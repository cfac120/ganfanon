package webrender

import (
	"context"

	"github.com/cfac120/ganfanon/pkg/jwtx"
)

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
	data := OrderListData{Pagination: raw.view(), Items: make([]OrderListItem, 0, len(raw.Items))}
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
		PreparedAt         string `json:"prepared_at"`
		CreatedAt          string `json:"created_at"`
		ConfirmedAt        string `json:"confirmed_at"`
		SourcingAt         string `json:"sourcing_at"`
		SourcingReviewAt   string `json:"sourcing_review_at"`
		SupplierSelectedAt string `json:"supplier_selected_at"`
		ProductionAt       string `json:"production_at"`
		QCPassedAt         string `json:"qc_passed_at"`
		ShippedAt          string `json:"shipped_at"`
		CompletedAt        string `json:"completed_at"`
		CancelledAt        string `json:"cancelled_at"`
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
		StatusTimestamps: make([]StatusTimestamp, 0, 10), OrderItems: make([]OrderItemView, 0, len(raw.OrderItems)),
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
	var data CashierData
	// 收银台页面经 order-svc 的客户专属支付单端点取数（OR19）。
	if err := fetchJSON(ctx, pc, "order-svc", "/api/v1/payments/"+pathParam(pc), nil, &data); err != nil {
		return err
	}
	pc.Page = data
	return nil
}
