package store

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// 持久化行结构（db.ScanRows 只支持导出平铺字段 + db tag）。
// JSON 列（report_object_keys / payload / trace_context）一律 json.RawMessage；
// NULL 时间 / 字符串用指针；金额保持十进制字符串（GC26）。
// 行↔领域转换只做映射，不承载状态机、匹配、排序等业务规则（GC25）。

// orderRow orders 行（O1 恰 32 列，与 000001 逐列对齐）。
type orderRow struct {
	ID                 string     `db:"id"`
	OrderNo            string     `db:"order_no"`
	Status             string     `db:"status"`
	QualityStandard    int        `db:"quality_standard"`
	Version            int        `db:"version"`
	CustomerName       string     `db:"customer_name"`
	SalesName          string     `db:"sales_name"`
	DeliveryAddress    string     `db:"delivery_address"`
	IdempotencyKey     string     `db:"idempotency_key"`
	PreparedAt         *time.Time `db:"prepared_at"`
	ContractSignedAt   *time.Time `db:"contract_signed_at"`
	CancelRequestedAt  *time.Time `db:"cancel_requested_at"`
	CustomerID         string     `db:"customer_id"`
	RegionID           int        `db:"region_id"`
	CurrencyCode       string     `db:"currency_code"`
	TotalAmount        string     `db:"total_amount"`
	CouponID           *string    `db:"coupon_id"`
	CouponAmount       string     `db:"coupon_amount"`
	SalesID            *string    `db:"sales_id"`
	SupplierID         *string    `db:"supplier_id"`
	InspectorID        *string    `db:"inspector_id"`
	SupplierLeadDays   *int       `db:"supplier_lead_days"`
	CreatedAt          time.Time  `db:"created_at"`
	ConfirmedAt        *time.Time `db:"confirmed_at"`
	SourcingAt         *time.Time `db:"sourcing_at"`
	SourcingReviewAt   *time.Time `db:"sourcing_review_at"`
	SupplierSelectedAt *time.Time `db:"supplier_selected_at"`
	ProductionAt       *time.Time `db:"production_at"`
	QcPassedAt         *time.Time `db:"qc_passed_at"`
	ShippedAt          *time.Time `db:"shipped_at"`
	CompletedAt        *time.Time `db:"completed_at"`
	CancelledAt        *time.Time `db:"cancelled_at"`
}

func (r *orderRow) toModel() model.Order {
	return model.Order{
		ID: r.ID, OrderNo: r.OrderNo, Status: model.Status(r.Status),
		QualityStandard: r.QualityStandard, Version: r.Version,
		CustomerName: r.CustomerName, SalesName: r.SalesName, DeliveryAddress: r.DeliveryAddress,
		IdempotencyKey: r.IdempotencyKey, PreparedAt: r.PreparedAt,
		ContractSignedAt: r.ContractSignedAt, CancelRequestedAt: r.CancelRequestedAt,
		CustomerID: r.CustomerID, RegionID: r.RegionID, CurrencyCode: r.CurrencyCode,
		TotalAmount: r.TotalAmount, CouponID: r.CouponID, CouponAmount: r.CouponAmount,
		SalesID: r.SalesID, SupplierID: r.SupplierID, InspectorID: r.InspectorID,
		SupplierLeadDays: r.SupplierLeadDays, CreatedAt: r.CreatedAt,
		ConfirmedAt: r.ConfirmedAt, SourcingAt: r.SourcingAt, SourcingReviewAt: r.SourcingReviewAt,
		SupplierSelectedAt: r.SupplierSelectedAt, ProductionAt: r.ProductionAt,
		QcPassedAt: r.QcPassedAt, ShippedAt: r.ShippedAt, CompletedAt: r.CompletedAt,
		CancelledAt: r.CancelledAt,
	}
}

// orderItemRow order_items 行（O1 恰 11 列）。
type orderItemRow struct {
	ID            string    `db:"id"`
	OrderID       string    `db:"order_id"`
	SkuID         string    `db:"sku_id"`
	ProductID     string    `db:"product_id"`
	ProductName   string    `db:"product_name"`
	Spec          string    `db:"spec"`
	Category      string    `db:"category"`
	Pattern       string    `db:"pattern"`
	Qty           int       `db:"qty"`
	OriginalPrice string    `db:"original_price"`
	CreatedAt     time.Time `db:"created_at"`
}

func (r *orderItemRow) toModel() model.OrderItem {
	return model.OrderItem{
		ID: r.ID, OrderID: r.OrderID, SkuID: r.SkuID, ProductID: r.ProductID,
		ProductName: r.ProductName, Spec: r.Spec, Category: r.Category, Pattern: r.Pattern,
		Qty: r.Qty, OriginalPrice: r.OriginalPrice, CreatedAt: r.CreatedAt,
	}
}

// paymentRefRow order_payments 台账行（O1 恰 7 列）。
type paymentRefRow struct {
	OrderID     string    `db:"order_id"`
	PaymentType string    `db:"payment_type"`
	Seq         int       `db:"seq"`
	BizNo       string    `db:"biz_no"`
	PaymentNo   *string   `db:"payment_no"`
	Status      string    `db:"status"`
	CreatedAt   time.Time `db:"created_at"`
}

func (r *paymentRefRow) toModel() model.PaymentRef {
	return model.PaymentRef{
		OrderID: r.OrderID, PaymentType: model.PaymentType(r.PaymentType), Seq: r.Seq,
		BizNo: r.BizNo, PaymentNo: r.PaymentNo, Status: model.PaymentStatus(r.Status),
		CreatedAt: r.CreatedAt,
	}
}

// progressRow fulfillment_progress 行（O1 恰 6 列）。
type progressRow struct {
	ID        string    `db:"id"`
	OrderID   string    `db:"order_id"`
	StageName string    `db:"stage_name"`
	Percent   int       `db:"percent"`
	Remark    *string   `db:"remark"`
	CreatedAt time.Time `db:"created_at"`
}

func (r *progressRow) toModel() model.FulfillmentProgress {
	return model.FulfillmentProgress{
		ID: r.ID, OrderID: r.OrderID, StageName: r.StageName,
		Percent: r.Percent, Remark: r.Remark, CreatedAt: r.CreatedAt,
	}
}

// qcReportRow qc_reports 行（O1 恰 6 列；report_object_keys JSON 数组）。
type qcReportRow struct {
	ID               string          `db:"id"`
	OrderID          string          `db:"order_id"`
	Result           string          `db:"result"`
	ReworkReason     *string         `db:"rework_reason"`
	ReportObjectKeys json.RawMessage `db:"report_object_keys"`
	CreatedAt        time.Time       `db:"created_at"`
}

func (r *qcReportRow) toModel() (model.QCReport, error) {
	var keys []string
	if err := json.Unmarshal(r.ReportObjectKeys, &keys); err != nil {
		return model.QCReport{}, fmt.Errorf("store: qc report %s object keys: %w", r.ID, err)
	}
	return model.QCReport{
		ID: r.ID, OrderID: r.OrderID, Result: r.Result, ReworkReason: r.ReworkReason,
		ReportObjectKeys: keys, CreatedAt: r.CreatedAt,
	}, nil
}

// shippingRow shipping 行（O1 恰 8 列）。
type shippingRow struct {
	OrderID     string    `db:"order_id"`
	VesselName  string    `db:"vessel_name"`
	VoyageNo    string    `db:"voyage_no"`
	ContainerNo string    `db:"container_no"`
	Etd         time.Time `db:"etd"`
	Remark      *string   `db:"remark"`
	BlObjectKey *string   `db:"bl_object_key"`
	CreatedAt   time.Time `db:"created_at"`
}

func (r *shippingRow) toModel() model.Shipping {
	return model.Shipping{
		OrderID: r.OrderID, VesselName: r.VesselName, VoyageNo: r.VoyageNo,
		ContainerNo: r.ContainerNo, Etd: r.Etd, Remark: r.Remark,
		BlObjectKey: r.BlObjectKey, CreatedAt: r.CreatedAt,
	}
}

// sagaRow saga_compensations 行（O1 恰 10 列）。
type sagaRow struct {
	ID           string     `db:"id"`
	OrderID      string     `db:"order_id"`
	Action       string     `db:"action"`
	PaymentBizNo string     `db:"payment_biz_no"`
	Reason       *string    `db:"reason"`
	Attempts     int        `db:"attempts"`
	Status       string     `db:"status"`
	NextRetryAt  *time.Time `db:"next_retry_at"`
	CreatedAt    time.Time  `db:"created_at"`
	UpdatedAt    time.Time  `db:"updated_at"`
}

func (r *sagaRow) toModel() model.SagaCompensation {
	return model.SagaCompensation{
		ID: r.ID, OrderID: r.OrderID, Action: model.SagaAction(r.Action),
		PaymentBizNo: r.PaymentBizNo, Reason: r.Reason, Attempts: r.Attempts,
		Status: model.SagaStatus(r.Status), NextRetryAt: r.NextRetryAt,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// mediaRow order_media 登记行（O1 恰 8 列）。
type mediaRow struct {
	OrderID          string     `db:"order_id"`
	ObjectKey        string     `db:"object_key"`
	Purpose          string     `db:"purpose"`
	UploadedBy       string     `db:"uploaded_by"`
	Usable           bool       `db:"usable"`
	JudgedAt         *time.Time `db:"judged_at"`
	CleanupClaimedAt *time.Time `db:"cleanup_claimed_at"`
	CreatedAt        time.Time  `db:"created_at"`
}

func (r *mediaRow) toModel() model.OrderMedia {
	return model.OrderMedia{
		OrderID: r.OrderID, ObjectKey: r.ObjectKey, Purpose: r.Purpose,
		UploadedBy: r.UploadedBy, Usable: r.Usable, JudgedAt: r.JudgedAt,
		CleanupClaimedAt: r.CleanupClaimedAt, CreatedAt: r.CreatedAt,
	}
}

// stuckRow 卡单扫描行（EV8 四档 UNION ALL；stuck_since 按分支原样取值）。
type stuckRow struct {
	OrderID    string    `db:"order_id"`
	OrderNo    string    `db:"order_no"`
	Status     string    `db:"status"`
	CreatedAt  time.Time `db:"created_at"`
	StuckSince time.Time `db:"stuck_since"`
}

func (r *stuckRow) toModel() model.StuckOrder {
	return model.StuckOrder{
		OrderID: r.OrderID, OrderNo: r.OrderNo, Status: model.Status(r.Status),
		CreatedAt: r.CreatedAt, StuckSince: r.StuckSince,
	}
}

// sagaOpsRow 运维 Saga 列表行（OR20 ① JOIN orders 取 order_no）。
type sagaOpsRow struct {
	ID           string    `db:"id"`
	OrderNo      string    `db:"order_no"`
	Action       string    `db:"action"`
	PaymentBizNo string    `db:"payment_biz_no"`
	Reason       *string   `db:"reason"`
	Attempts     int       `db:"attempts"`
	Status       string    `db:"status"`
	UpdatedAt    time.Time `db:"updated_at"`
}

func (r *sagaOpsRow) toModel() model.SagaOpsItem {
	return model.SagaOpsItem{
		ID: r.ID, OrderNo: r.OrderNo, Action: model.SagaAction(r.Action),
		PaymentBizNo: r.PaymentBizNo, Reason: r.Reason, Attempts: r.Attempts,
		Status: model.SagaStatus(r.Status), UpdatedAt: r.UpdatedAt,
	}
}

// reopenRow 支付重开超限列表行（OR20 ②）。
type reopenRow struct {
	OrderID      string `db:"order_id"`
	OrderNo      string `db:"order_no"`
	PaymentType  string `db:"payment_type"`
	PaymentCount int    `db:"payment_count"`
}

func (r *reopenRow) toModel() model.ReopenExhaustedItem {
	return model.ReopenExhaustedItem{
		OrderID: r.OrderID, OrderNo: r.OrderNo,
		PaymentType: model.PaymentType(r.PaymentType), PaymentCount: r.PaymentCount,
	}
}

// deadLetterRow 双死信归一行（OR20 ④ UNION ALL；发布侧 topic 先置空串由 service 回填，
// moved_at 消费侧为 NULL）。
type deadLetterRow struct {
	ID               string           `db:"id"`
	AggregateID      string           `db:"aggregate_id"`
	Source           string           `db:"source"`
	EventID          string           `db:"event_id"`
	EventType        string           `db:"event_type"`
	Topic            string           `db:"topic"`
	ConsumerGroup    string           `db:"consumer_group"`
	Payload          *json.RawMessage `db:"payload"`
	ErrorMessage     *string          `db:"error_message"`
	DeliveryAttempts int              `db:"delivery_attempts"`
	TraceContext     *json.RawMessage `db:"trace_context"`
	CreatedAt        time.Time        `db:"created_at"`
	MovedAt          *time.Time       `db:"moved_at"`
}

func (r *deadLetterRow) toModel() model.DeadLetterItem {
	var payload, trace json.RawMessage
	if r.Payload != nil {
		payload = *r.Payload
	}
	if r.TraceContext != nil {
		trace = *r.TraceContext
	}
	return model.DeadLetterItem{
		ID: r.ID, AggregateID: r.AggregateID, Source: r.Source, EventID: r.EventID, EventType: r.EventType,
		Topic: r.Topic, ConsumerGroup: r.ConsumerGroup, Payload: payload,
		ErrorMessage: r.ErrorMessage, DeliveryAttempts: r.DeliveryAttempts,
		TraceContext: trace, CreatedAt: r.CreatedAt, MovedAt: r.MovedAt,
		Replayable: true,
	}
}

// statusCountRow 内部十态计数行（外部六态映射与固定补零在 service，OR10）。
type statusCountRow struct {
	Status string `db:"status"`
	Cnt    int64  `db:"cnt"`
}

// regionStatRow / salesStatRow / supplierStatRow / categoryStatRow 四维度聚合行。
// 金额一律行原价口径 Σ original_price×qty（OR10，不含券分摊）。
type regionStatRow struct {
	RegionID    int    `db:"region_id"`
	OrderCount  int64  `db:"order_count"`
	TotalAmount string `db:"total_amount"`
}

type salesStatRow struct {
	// sales_id 列允许 NULL（无绑定销售防御口径）；指针承接避免 ScanRows 对 NULL 报错。
	SalesID     *string `db:"sales_id"`
	SalesName   string `db:"sales_name"`
	OrderCount  int64  `db:"order_count"`
	TotalAmount string `db:"total_amount"`
}

type supplierStatRow struct {
	SupplierID  string `db:"supplier_id"`
	OrderCount  int64  `db:"order_count"`
	TotalAmount string `db:"total_amount"`
}

type categoryStatRow struct {
	Category    string `db:"category"`
	OrderCount  int64  `db:"order_count"`
	TotalAmount string `db:"total_amount"`
}
