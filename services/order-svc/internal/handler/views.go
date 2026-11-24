package handler

import (
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
)

// OR11 视图投影 + 供应商裁剪 + OR3 / CL42 客户视角状态映射（仅视图层）。

type itemRowView struct {
	SkuID         string `json:"sku_id"`
	ProductID     string `json:"product_id"`
	ProductName   string `json:"product_name"`
	Spec          string `json:"spec"`
	Category      string `json:"category"`
	Pattern       string `json:"pattern"`
	Qty           int    `json:"qty"`
	OriginalPrice string `json:"original_price,omitempty"` // 供应商视角剔除
}

type progressView struct {
	StageName string    `json:"stage_name"`
	Percent   int       `json:"percent"`
	Remark    *string   `json:"remark"`
	CreatedAt time.Time `json:"created_at"`
}

type qcView struct {
	Result           string    `json:"result"`
	ReworkReason     *string   `json:"rework_reason"`
	ReportObjectKeys []string  `json:"report_object_keys,omitempty"` // 供应商视角剔除
	CreatedAt        time.Time `json:"created_at"`
}

type shippingView struct {
	VesselName  string    `json:"vessel_name"`
	VoyageNo    string    `json:"voyage_no"`
	ContainerNo string    `json:"container_no"`
	Etd         time.Time `json:"etd"`
	Remark      *string   `json:"remark"`
	BlObjectKey *string   `json:"bl_object_key"`
}

// listItemView OR11 列表项字段集（权威源；列表不含明细 / 时间戳组）。
// 供应商裁剪：去 total_amount / coupon_amount / customer_id / customer_name / sales_id。
type listItemView struct {
	OrderID          string    `json:"order_id"`
	OrderNo          string    `json:"order_no"`
	Status           string    `json:"status"`
	QualityStandard  int       `json:"quality_standard"`
	CustomerID       string    `json:"customer_id,omitempty"`
	CustomerName     string    `json:"customer_name,omitempty"`
	SalesID          *string   `json:"sales_id,omitempty"`
	SupplierID       *string   `json:"supplier_id"`
	SupplierLeadDays *int      `json:"supplier_lead_days"`
	CreatedAt        time.Time `json:"created_at"`
	TotalAmount      string    `json:"total_amount,omitempty"`
	CouponAmount     string    `json:"coupon_amount,omitempty"`
}

// orderView OR11 列表项 + 详情增量字段（供应商裁剪：去 original_price /
// total_amount / coupon_amount / customer_id / customer_name / sales_id /
// qc report_object_keys；保留 quality_standard / supplier_lead_days / 时间戳组 /
// shipping / progress / prepared_at）。
// 详情字段集 = 列表项 + 明细 + 状态时间戳组 + 增量字段
// （时间戳组 / shipping / payment / prepared_at 恒渲染，未设为 null）。
type orderView struct {
	listItemView
	Items              []itemRowView  `json:"order_items"`
	ConfirmedAt        *time.Time     `json:"confirmed_at"`
	SourcingAt         *time.Time     `json:"sourcing_at"`
	SourcingReviewAt   *time.Time     `json:"sourcing_review_at"`
	SupplierSelectedAt *time.Time     `json:"supplier_selected_at"`
	ProductionAt       *time.Time     `json:"production_at"`
	QcPassedAt         *time.Time     `json:"qc_passed_at"`
	ShippedAt          *time.Time     `json:"shipped_at"`
	CompletedAt        *time.Time     `json:"completed_at"`
	CancelledAt        *time.Time     `json:"cancelled_at"`
	PaymentNo          *string        `json:"payment_no"`
	PaymentStatus      *string        `json:"payment_status"`
	Shipping           *shippingView  `json:"shipping"`
	Progress           []progressView `json:"fulfillment_progress"`
	QCReports          []qcView       `json:"qc_reports"`
	PreparedAt         *time.Time     `json:"prepared_at"`
}

// customerStatus OR3 / CL42：SOURCING / SOURCING_REVIEW / SUPPLIER_SELECTED →
// 统一显示"寻源排产中"（映射仅在 handler 视图层，不变更状态机与 DB）。
func customerStatus(role string, st model.Status) string {
	if role == jwtx.RoleCustomer {
		switch st {
		case model.StatusSourcing, model.StatusSourcingReview, model.StatusSupplierSelected:
			return "寻源排产中"
		}
	}
	return string(st)
}

func listRow(o model.Order, role string) listItemView {
	v := listItemView{
		OrderID: o.ID, OrderNo: o.OrderNo, Status: customerStatus(role, o.Status),
		QualityStandard: o.QualityStandard, SupplierID: o.SupplierID,
		SupplierLeadDays: o.SupplierLeadDays, CreatedAt: o.CreatedAt,
	}
	if role != jwtx.RoleSupplier {
		v.CustomerID = o.CustomerID
		v.CustomerName = o.CustomerName
		v.SalesID = o.SalesID
		v.TotalAmount = o.TotalAmount
		v.CouponAmount = o.CouponAmount
	}
	return v
}

func detailView(d model.OrderDetail, role string, paymentNo *string, paymentStatus *string) orderView {
	o := d.Order
	v := orderView{listItemView: listRow(o, role)}
	v.Items = make([]itemRowView, 0, len(d.Items))
	v.Progress = make([]progressView, 0, len(d.Progress))
	v.QCReports = make([]qcView, 0, len(d.QCReports))
	v.ConfirmedAt = o.ConfirmedAt
	v.SourcingAt = o.SourcingAt
	v.SourcingReviewAt = o.SourcingReviewAt
	v.SupplierSelectedAt = o.SupplierSelectedAt
	v.ProductionAt = o.ProductionAt
	v.QcPassedAt = o.QcPassedAt
	v.ShippedAt = o.ShippedAt
	v.CompletedAt = o.CompletedAt
	v.CancelledAt = o.CancelledAt
	v.PreparedAt = o.PreparedAt
	v.PaymentNo = paymentNo
	v.PaymentStatus = paymentStatus
	for _, it := range d.Items {
		row := itemRowView{
			SkuID: it.SkuID, ProductID: it.ProductID, ProductName: it.ProductName,
			Spec: it.Spec, Category: it.Category, Pattern: it.Pattern, Qty: it.Qty,
		}
		if role != jwtx.RoleSupplier {
			row.OriginalPrice = it.OriginalPrice
		}
		v.Items = append(v.Items, row)
	}
	for _, p := range d.Progress {
		v.Progress = append(v.Progress, progressView{StageName: p.StageName, Percent: p.Percent, Remark: p.Remark, CreatedAt: p.CreatedAt})
	}
	for _, q := range d.QCReports {
		row := qcView{Result: q.Result, ReworkReason: q.ReworkReason, CreatedAt: q.CreatedAt}
		if role != jwtx.RoleSupplier {
			row.ReportObjectKeys = q.ReportObjectKeys
		}
		v.QCReports = append(v.QCReports, row)
	}
	if d.Shipping != nil {
		v.Shipping = &shippingView{
			VesselName: d.Shipping.VesselName, VoyageNo: d.Shipping.VoyageNo,
			ContainerNo: d.Shipping.ContainerNo, Etd: d.Shipping.Etd,
			Remark: d.Shipping.Remark, BlObjectKey: d.Shipping.BlObjectKey,
		}
	}
	return v
}

type latestPaymentView struct {
	PaymentNo    string     `json:"payment_no"`
	Amount       *string    `json:"amount,omitempty"`
	CurrencyCode string     `json:"currency_code"`
	ExpireAt     *time.Time `json:"expire_at"`
	Status       string     `json:"status"`
	PaymentType  string     `json:"payment_type"`
	OrderID      string     `json:"order_id"`
}

func latestPaymentRow(view order.PaymentView, role string) latestPaymentView {
	row := latestPaymentView{
		PaymentNo: view.PaymentNo, CurrencyCode: view.CurrencyCode, ExpireAt: view.ExpireAt,
		Status: view.Status, PaymentType: view.PaymentType, OrderID: view.OrderID,
	}
	if role != jwtx.RoleSupplier {
		row.Amount = &view.Amount
	}
	return row
}

type sagaOpsView struct {
	ID           string           `json:"id"`
	OrderNo      string           `json:"order_no"`
	Action       model.SagaAction `json:"action"`
	PaymentBizNo string           `json:"payment_biz_no"`
	Reason       *string          `json:"reason"`
	Attempts     int              `json:"attempts"`
	Status       model.SagaStatus `json:"status"`
}

func sagaOpsRows(items []model.SagaOpsItem) []sagaOpsView {
	rows := make([]sagaOpsView, 0, len(items))
	for _, item := range items {
		rows = append(rows, sagaOpsView{
			ID: item.ID, OrderNo: item.OrderNo, Action: item.Action, PaymentBizNo: item.PaymentBizNo,
			Reason: item.Reason, Attempts: item.Attempts, Status: item.Status,
		})
	}
	return rows
}

type reopenExhaustedView struct {
	OrderID      string            `json:"order_id"`
	OrderNo      string            `json:"order_no"`
	PaymentType  model.PaymentType `json:"payment_type"`
	PaymentCount int               `json:"payment_count"`
}

func reopenExhaustedRows(items []model.ReopenExhaustedItem) []reopenExhaustedView {
	rows := make([]reopenExhaustedView, 0, len(items))
	for _, item := range items {
		rows = append(rows, reopenExhaustedView{
			OrderID: item.OrderID, OrderNo: item.OrderNo, PaymentType: item.PaymentType, PaymentCount: item.PaymentCount,
		})
	}
	return rows
}

type stuckOrderView struct {
	OrderID    string       `json:"order_id"`
	OrderNo    string       `json:"order_no"`
	Status     model.Status `json:"status"`
	CreatedAt  time.Time    `json:"created_at"`
	StuckSince time.Time    `json:"stuck_since"`
}

func stuckOrderRows(items []model.StuckOrder) []stuckOrderView {
	rows := make([]stuckOrderView, 0, len(items))
	for _, item := range items {
		rows = append(rows, stuckOrderView{
			OrderID: item.OrderID, OrderNo: item.OrderNo, Status: item.Status,
			CreatedAt: item.CreatedAt, StuckSince: item.StuckSince,
		})
	}
	return rows
}
