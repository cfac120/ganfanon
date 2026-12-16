package handler

import (
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/order-svc/internal/client"
	"github.com/cfac120/ganfanon/services/order-svc/internal/fulfillment"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/gin-gonic/gin"
)

// Handlers REST 端点集合（薄壳：binding → actor → service → 视图 / respondError）。
type Handlers struct {
	deps Deps
}

// NewHandlers 构造端点集合。
func NewHandlers(deps Deps) *Handlers { return &Handlers{deps: deps} }

func actor(c *gin.Context) model.Actor {
	return model.Actor{UserID: middleware.CtxUserID(c), Role: middleware.CtxUserRole(c)}
}

// auditFallback E9 / E11 兜底审计：仅当出站错误经 apperr 兜底（fellBack=true）时落
// Warn（client.AuditFallback 内判），action 按端点取 L18 order 组已登记值，result 固定
// failed，resource 取 L20 ④ 的 `order:{id}` UUID 形态（只有路径 id、不另读库解析 order_no）。
// **未点名的端点一律落默认 advance_order**：`readonly_reject` 是 CR8 专指下单只读校验
// 拒绝的 action（result 域仅 price_mismatch / coupon_invalid / moq_not_met / sales_unbound），
// 不得用于 GET 列表 / 合同取数等只读端点。
func auditFallback(c *gin.Context, err error) {
	action := order.ActionAdvanceOrder
	switch c.Request.Method + " " + c.FullPath() {
	case "POST /api/v1/orders":
		action = order.ActionCreateOrder
	case "POST /api/v1/orders/:id/cancel":
		action = order.ActionCancelOrder
	case "POST /api/v1/orders/:id/contract/signatures":
		action = order.ActionSubmitSignature
	case "POST /api/v1/orders/:id/payments", "POST /api/v1/orders/:id/acceptance":
		action = order.ActionCreatePayment
	case "PUT /api/v1/orders/:id/assignment":
		action = order.ActionOrderStaffAssigned
	case "POST /api/v1/orders/:id/production":
		action = order.ActionStartProduction
	case "POST /api/v1/orders/:id/qc":
		action = order.ActionRecordQC
	case "POST /api/v1/orders/:id/shipment", "POST /api/v1/orders/:id/shipment/bl":
		action = order.ActionRecordShipping
	case "POST /api/v1/orders/:id/media/presign":
		action = order.ActionPresign
	case "GET /api/v1/orders/:id/media/download":
		action = order.ActionMediaUpload
	case "POST /api/v1/admin/ops/saga-compensations/:id/replay", "POST /api/v1/admin/ops/:service/dead-letters/:id/replay":
		action = order.ActionOpsReplay
	case "POST /api/v1/admin/ops/stuck-orders/:id/finish":
		action = order.ActionManualFinish
	}
	resource := "-"
	if id := c.Param("id"); id != "" {
		resource = "order:" + id
	}
	if paymentNo := c.Param("payment_no"); paymentNo != "" {
		resource = "payment:" + paymentNo
	}
	if strings.Contains(c.FullPath(), "dead-letters") && c.Param("id") != "" {
		resource = "dead_letter:" + c.Param("id")
	}
	client.AuditFallback(c.Request.Context(), err, actor(c).UserID, action, resource, order.ResultFailed)
}

func respondOK(c *gin.Context, v any) { c.JSON(http.StatusOK, v) }

func noStore(c *gin.Context) { c.Header("Cache-Control", "no-store") }

// respondError 统一错误出口（E12：禁 gin.H 手拼；价格 / MOQ 差异明细经
// NewErrorResponseWithDetails 唯一出口，E5）。
func respondError(c *gin.Context, err error) {
	auditFallback(c, err)
	traceID := apperr.TraceIDFromCtx(c.Request.Context())
	if re, ok := errors.AsType[*order.ReadonlyRejectError](err); ok {
		c.JSON(re.AppErr.HTTPStatus, apperr.NewErrorResponseWithDetails(&re.AppErr, traceID, re.Details))
		return
	}
	appErr := apperr.ErrInternal
	var ae *apperr.AppError
	if errors.As(err, &ae) && ae != nil {
		appErr = *ae
	} else {
		var valueErr apperr.AppError
		if errors.As(err, &valueErr) {
			appErr = valueErr
		}
	}
	c.JSON(appErr.HTTPStatus, apperr.NewErrorResponse(&appErr, traceID))
}

// paging GC23 / M6：Gin query binding 负责输入校验，db.Paginate 负责上界与归一化。
func paging(c *gin.Context) (page, pageSize int, ok bool) {
	var q middleware.PagingQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid pagination parameters"))
		return 0, 0, false
	}
	page, pageSize = q.Page, q.PageSize
	if _, _, err := db.Paginate(page, pageSize); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid pagination parameters"))
		return 0, 0, false
	}
	if page == 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	return page, pageSize, true
}

func pageEnvelope(items any, total int64, page, pageSize int) gin.H {
	return gin.H{"items": items, "total": total, "page": page, "page_size": pageSize}
}

// snapshotView 五个默认快照端点（cancel / assignment / production / progress / qc）
// 的 OR11 详情字段集视图（payment_status 取 QueryPayment 权威值，不触发裁决副作用）。
func (h *Handlers) snapshotView(c *gin.Context, d *model.OrderDetail) orderView {
	no, status := h.deps.Orders.PaymentSnapshot(c.Request.Context(), d.Order.ID)
	return detailView(*d, actor(c).Role, no, status)
}

// Create 确认订单。
// @Summary 确认订单（一次性创建 PENDING）
// @Tags orders
// @Accept json
// @Produce json
// @Param Idempotency-Key header string true "幂等键 UUID"
// @Param body body object true "items/coupon_id/quality_standard/delivery_address"
// @Success 200 {object} object
// @Router /api/v1/orders [post]
func (h *Handlers) Create(c *gin.Context) {
	key := c.GetHeader("Idempotency-Key")
	if key == "" {
		respondError(c, apperr.ErrInvalidParam.WithMessage("Idempotency-Key header is required"))
		return
	}
	var body struct {
		Items []struct {
			SkuID         string `json:"sku_id"`
			Qty           int    `json:"qty"`
			SnapshotPrice string `json:"snapshot_price"`
		} `json:"items"`
		CouponID        *string `json:"coupon_id"`
		QualityStandard *int    `json:"quality_standard"`
		DeliveryAddress string  `json:"delivery_address"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	in := order.CreateOrderInput{
		Actor: actor(c), IdempotencyKey: key,
		CouponID: body.CouponID, QualityStandard: body.QualityStandard, DeliveryAddress: body.DeliveryAddress,
	}
	for _, it := range body.Items {
		in.Items = append(in.Items, order.CreateOrderItem{SkuID: it.SkuID, Qty: it.Qty, SnapshotPrice: it.SnapshotPrice})
	}
	res, err := h.deps.Orders.CreateOrder(c.Request.Context(), in)
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, gin.H{
		"order":      detailView(res.Order, actor(c).Role, &res.PaymentNo, &res.PaymentStatus),
		"payment_no": res.PaymentNo,
		"pay_token":  res.PayToken,
		"expire_at":  res.ExpireAt,
	})
}

// List 订单列表。
// @Summary 订单列表（归属过滤恒在参数之上）
// @Tags orders
// @Produce json
// @Param status query []string false "状态多值"
// @Param created_from query string false "ISO8601 UTC"
// @Param created_to query string false "ISO8601 UTC"
// @Param customer_id query string false "仅 S/A/SA"
// @Param page query int false "页码"
// @Param page_size query int false "页大小"
// @Success 200 {object} object
// @Router /api/v1/orders [get]
func (h *Handlers) List(c *gin.Context) {
	role := actor(c).Role
	if c.Query("customer_id") != "" && role != jwtx.RoleSales && role != jwtx.RoleAdmin && role != jwtx.RoleSeniorAdmin {
		respondError(c, apperr.ErrInvalidParam.WithMessage("customer_id is only allowed for sales/admin/senior_admin"))
		return
	}
	page, pageSize, ok := paging(c)
	if !ok {
		return
	}
	f := model.OrderListFilter{Actor: actor(c), CustomerID: c.Query("customer_id"), Page: page, PageSize: pageSize}
	for _, s := range c.QueryArray("status") {
		f.Statuses = append(f.Statuses, model.Status(s))
	}
	if v := c.Query("created_from"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			respondError(c, apperr.ErrInvalidParam)
			return
		}
		f.CreatedFrom = &t
	}
	if v := c.Query("created_to"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			respondError(c, apperr.ErrInvalidParam)
			return
		}
		f.CreatedTo = &t
	}
	items, total, err := h.deps.Orders.ListOrders(c.Request.Context(), f)
	if err != nil {
		respondError(c, err)
		return
	}
	views := make([]listItemView, 0, len(items))
	for _, o := range items {
		views = append(views, listRow(o, actor(c).Role))
	}
	respondOK(c, pageEnvelope(views, total, page, pageSize))
}

// Get 订单详情（统一支付裁决副作用 + no-store）。
// @Summary 订单详情
// @Tags orders
// @Produce json
// @Param id path string true "订单 ID"
// @Success 200 {object} object
// @Router /api/v1/orders/{id} [get]
func (h *Handlers) Get(c *gin.Context) {
	noStore(c)
	view, err := h.deps.Orders.GetOrder(c.Request.Context(), c.Param("id"), actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, detailView(view.OrderDetail, actor(c).Role, view.PaymentNo, &view.PaymentStatus))
}

// Cancel 取消订单。
// @Summary 取消订单（四区间）
// @Tags orders
// @Produce json
// @Param id path string true "订单 ID"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/cancel [post]
func (h *Handlers) Cancel(c *gin.Context) {
	d, err := h.deps.Orders.CancelOrder(c.Request.Context(), c.Param("id"), actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, h.snapshotView(c, d))
}

// GetContract 合同取数。
// @Summary 合同 HTML + 签章要素
// @Tags orders
// @Produce json
// @Param id path string true "订单 ID"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/contract [get]
func (h *Handlers) GetContract(c *gin.Context) {
	view, err := h.deps.Orders.GetContract(c.Request.Context(), c.Param("id"), actor(c).UserID)
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, gin.H{
		"html": view.HTML, "signing_payload": view.DocumentHash, "document_hash": view.DocumentHash,
		"status": view.Status, "signed_at": view.SignedAt, "voided_at": view.VoidedAt,
	})
}

// SubmitSignature 提交签章。
// @Summary 合同签章（verified=false 携 reason_code）
// @Tags orders
// @Accept json
// @Produce json
// @Param id path string true "订单 ID"
// @Param body body object true "cert_id/document_hash/signature"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/contract/signatures [post]
func (h *Handlers) SubmitSignature(c *gin.Context) {
	var body struct {
		CertID       string `json:"cert_id"`
		DocumentHash string `json:"document_hash"`
		Signature    string `json:"signature"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	clientIP, err := resolveClientIP(c.Request, h.deps.TrustedProxyCIDRs)
	if err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid client IP"))
		return
	}
	res, err := h.deps.Orders.SubmitSignature(c.Request.Context(), c.Param("id"), actor(c).UserID, order.SignatureInput{
		CertID: body.CertID, DocumentHash: body.DocumentHash, Signature: body.Signature, ClientIP: clientIP,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	if !res.Verified {
		respondOK(c, gin.H{"verified": false, "reason_code": res.ReasonCode})
		return
	}
	respondOK(c, gin.H{"verified": true, "signature_id": res.SignatureID, "signed_at": res.SignedAt})
}

// ReopenPayments 重开支付单（台账驱动，不读 Idempotency-Key）。
// @Summary 重开支付单
// @Tags orders
// @Accept json
// @Produce json
// @Param id path string true "订单 ID"
// @Param body body object false "payment_type 缺省 DEPOSIT"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/payments [post]
func (h *Handlers) ReopenPayments(c *gin.Context) {
	var body struct {
		PaymentType string `json:"payment_type"`
	}
	if err := c.ShouldBindJSON(&body); err != nil && !errors.Is(err, io.EOF) {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	kind := model.PaymentDeposit
	if body.PaymentType != "" {
		kind = model.PaymentType(body.PaymentType)
		if !model.ValidPaymentType(kind) {
			respondError(c, apperr.ErrInvalidParam)
			return
		}
	}
	cred, err := h.deps.Payments.ReopenPayment(c.Request.Context(), c.Param("id"), kind, actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, gin.H{"payment_no": cred.PaymentNo, "pay_token": cred.PayToken, "expire_at": cred.ExpireAt, "biz_no": cred.BizNo, "seq": cred.Seq})
}

// LatestPayment 最近支付单（七字段无 token，no-store）。
// @Summary 最近支付单权威状态
// @Tags orders
// @Produce json
// @Param id path string true "订单 ID"
// @Param payment_type query string false "DEPOSIT/BALANCE 缺省 DEPOSIT"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/payments/latest [get]
func (h *Handlers) LatestPayment(c *gin.Context) {
	noStore(c)
	kind := model.PaymentType(c.DefaultQuery("payment_type", "DEPOSIT"))
	if !model.ValidPaymentType(kind) {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	view, err := h.deps.Payments.LatestPayment(c.Request.Context(), c.Param("id"), kind, actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, latestPaymentRow(*view, actor(c).Role))
}

// GetPayment 收银台取数（全字段含 token，no-store）。
// @Summary 收银台取数
// @Tags payments
// @Produce json
// @Param payment_no path string true "支付单号"
// @Success 200 {object} object
// @Router /api/v1/payments/{payment_no} [get]
func (h *Handlers) GetPayment(c *gin.Context) {
	noStore(c)
	view, err := h.deps.Payments.GetPaymentByNo(c.Request.Context(), c.Param("payment_no"), actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, view)
}

// CashierConfirm 收银台确认付款。
// @Summary 确认付款（pay_token 原样透传）
// @Tags cashier
// @Accept json
// @Produce json
// @Param payment_no path string true "支付单号"
// @Param body body object true "pay_token"
// @Success 200 {object} object
// @Router /api/v1/cashier/{payment_no}/confirm [post]
func (h *Handlers) CashierConfirm(c *gin.Context) {
	var body struct {
		PayToken string `json:"pay_token"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.PayToken == "" {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	view, err := h.deps.Payments.ConfirmPay(c.Request.Context(), c.Param("payment_no"), body.PayToken, actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, gin.H{"payment_no": view.PaymentNo, "status": view.Status})
}

// CashierCancel 收银台取消支付（只关支付单）。
// @Summary 取消支付
// @Tags cashier
// @Produce json
// @Param payment_no path string true "支付单号"
// @Success 200 {object} object
// @Router /api/v1/cashier/{payment_no}/cancel [post]
func (h *Handlers) CashierCancel(c *gin.Context) {
	view, err := h.deps.Payments.ClosePay(c.Request.Context(), c.Param("payment_no"), actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, gin.H{"payment_no": view.PaymentNo, "status": view.Status})
}

// Accept 客户验收（创建尾款单）。
// @Summary 确认验收
// @Tags orders
// @Produce json
// @Param id path string true "订单 ID"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/acceptance [post]
func (h *Handlers) Accept(c *gin.Context) {
	cred, err := h.deps.Payments.AcceptOrder(c.Request.Context(), c.Param("id"), actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, gin.H{"payment_no": cred.PaymentNo})
}

// Assign 指派驻场监造。
// @Summary 指派 / 改派监造
// @Tags orders
// @Accept json
// @Produce json
// @Param id path string true "订单 ID"
// @Param body body object true "inspector_id"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/assignment [put]
func (h *Handlers) Assign(c *gin.Context) {
	var body struct {
		InspectorID string `json:"inspector_id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.InspectorID == "" {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	d, err := h.deps.Fulfillment.AssignInspector(c.Request.Context(), c.Param("id"), actor(c), body.InspectorID)
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, h.snapshotView(c, d))
}

// Production 确认生产开始。
// @Summary 确认生产开始
// @Tags orders
// @Produce json
// @Param id path string true "订单 ID"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/production [post]
func (h *Handlers) Production(c *gin.Context) {
	d, err := h.deps.Fulfillment.StartProduction(c.Request.Context(), c.Param("id"), actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, h.snapshotView(c, d))
}

// Progress 生产进度追加。
// @Summary 生产进度更新
// @Tags orders
// @Accept json
// @Produce json
// @Param id path string true "订单 ID"
// @Param body body object true "stage_name/percent/remark"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/progress [post]
func (h *Handlers) Progress(c *gin.Context) {
	var body struct {
		StageName string  `json:"stage_name"`
		Percent   *int    `json:"percent"`
		Remark    *string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Percent == nil {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	d, err := h.deps.Fulfillment.AddProgress(c.Request.Context(), c.Param("id"), actor(c), fulfillment.ProgressInput{
		StageName: body.StageName, Percent: *body.Percent, Remark: body.Remark,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, h.snapshotView(c, d))
}

// QC 质检录入。
// @Summary 质检结果录入
// @Tags orders
// @Accept json
// @Produce json
// @Param id path string true "订单 ID"
// @Param body body object true "result/rework_reason/report_object_keys"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/qc [post]
func (h *Handlers) QC(c *gin.Context) {
	var body struct {
		Result           string   `json:"result"`
		ReworkReason     *string  `json:"rework_reason"`
		ReportObjectKeys []string `json:"report_object_keys"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	d, err := h.deps.Fulfillment.RecordQC(c.Request.Context(), c.Param("id"), actor(c), fulfillment.QCInput{
		Result: body.Result, ReworkReason: body.ReworkReason, ReportObjectKeys: body.ReportObjectKeys,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, h.snapshotView(c, d))
}

// Shipment 订舱登记。
// @Summary 出运订舱
// @Tags orders
// @Accept json
// @Produce json
// @Param id path string true "订单 ID"
// @Param body body object true "vessel_name/voyage_no/container_no/etd/remark"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/shipment [post]
func (h *Handlers) Shipment(c *gin.Context) {
	var body struct {
		VesselName  string    `json:"vessel_name"`
		VoyageNo    string    `json:"voyage_no"`
		ContainerNo string    `json:"container_no"`
		Etd         time.Time `json:"etd"`
		Remark      *string   `json:"remark"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	view, err := h.deps.Fulfillment.BookShipment(c.Request.Context(), c.Param("id"), actor(c), fulfillment.ShipmentInput{
		VesselName: body.VesselName, VoyageNo: body.VoyageNo, ContainerNo: body.ContainerNo, Etd: body.Etd, Remark: body.Remark,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, view)
}

// ShipmentBL 提单落库。
// @Summary 提单 PDF 落库（推进 SHIPPED）
// @Tags orders
// @Accept json
// @Produce json
// @Param id path string true "订单 ID"
// @Param body body object true "object_key"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/shipment/bl [post]
func (h *Handlers) ShipmentBL(c *gin.Context) {
	var body struct {
		ObjectKey string `json:"object_key"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.ObjectKey == "" {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	view, err := h.deps.Fulfillment.SubmitBL(c.Request.Context(), c.Param("id"), actor(c), body.ObjectKey)
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, view)
}

// Presign 媒体预签名。
// @Summary 媒体预签名 PUT
// @Tags orders
// @Accept json
// @Produce json
// @Param id path string true "订单 ID"
// @Param body body object true "purpose/content_type"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/media/presign [post]
func (h *Handlers) Presign(c *gin.Context) {
	var body struct {
		Purpose     string `json:"purpose"`
		ContentType string `json:"content_type"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		respondError(c, apperr.ErrInvalidParam)
		return
	}
	res, err := h.deps.Media.Presign(c.Request.Context(), c.Param("id"), actor(c), body.Purpose, body.ContentType)
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, res)
}

// Download 媒体下载（object_key 必填，不猜默认值）。
// @Summary 媒体预签名 GET（1h）
// @Tags orders
// @Produce json
// @Param id path string true "订单 ID"
// @Param object_key query string true "对象键"
// @Success 200 {object} object
// @Router /api/v1/orders/{id}/media/download [get]
func (h *Handlers) Download(c *gin.Context) {
	noStore(c) // 响应是 1h 签名 URL，与同文件其余带敏感内容的 GET 一致不留缓存。
	key := c.Query("object_key")
	if key == "" {
		respondError(c, apperr.ErrInvalidParam.WithMessage("object_key is required"))
		return
	}
	res, err := h.deps.Media.Download(c.Request.Context(), c.Param("id"), key, actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, res)
}

// SagaList Saga 补偿列表。
// @Summary Saga 补偿列表
// @Tags ops
// @Produce json
// @Param page query int false "页码"
// @Param page_size query int false "页大小"
// @Param status query string false "状态筛选"
// @Success 200 {object} object
// @Router /api/v1/admin/ops/saga-compensations [get]
func (h *Handlers) SagaList(c *gin.Context) {
	page, pageSize, ok := paging(c)
	if !ok {
		return
	}
	items, total, err := h.deps.Ops.ListSagaOps(c.Request.Context(), page, pageSize, c.DefaultQuery("status", string(model.SagaFailed)))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, pageEnvelope(sagaOpsRows(items), total, page, pageSize))
}

// SagaReplay Saga 人工重放。
// @Summary Saga 重放
// @Tags ops
// @Produce json
// @Param id path string true "Saga 行 ID"
// @Success 200 {object} object
// @Router /api/v1/admin/ops/saga-compensations/{id}/replay [post]
func (h *Handlers) SagaReplay(c *gin.Context) {
	id := c.Param("id")
	if err := h.deps.Ops.ReplaySaga(c.Request.Context(), id, actor(c).UserID); err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, gin.H{"replayed": true, "id": id})
}

// ReopenExhaustedList 支付重开超限列表。
// @Summary 支付重开超限列表
// @Tags ops
// @Produce json
// @Param page query int false "页码"
// @Param page_size query int false "页大小"
// @Success 200 {object} object
// @Router /api/v1/admin/ops/payment-reopen-exhausted [get]
func (h *Handlers) ReopenExhaustedList(c *gin.Context) {
	page, pageSize, ok := paging(c)
	if !ok {
		return
	}
	items, total, err := h.deps.Ops.ListReopenExhausted(c.Request.Context(), page, pageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, pageEnvelope(reopenExhaustedRows(items), total, page, pageSize))
}

// StuckList 卡单列表。
// @Summary 卡单滞留列表
// @Tags ops
// @Produce json
// @Param page query int false "页码"
// @Param page_size query int false "页大小"
// @Success 200 {object} object
// @Router /api/v1/admin/ops/stuck-orders [get]
func (h *Handlers) StuckList(c *gin.Context) {
	page, pageSize, ok := paging(c)
	if !ok {
		return
	}
	items, total, err := h.deps.Ops.ListStuckOrders(c.Request.Context(), page, pageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, pageEnvelope(stuckOrderRows(items), total, page, pageSize))
}

// StuckFinish 人工标记完结。
// @Summary 人工标记完结（仅 SHIPPED 滞留）
// @Tags ops
// @Produce json
// @Param id path string true "订单 ID"
// @Success 200 {object} object
// @Router /api/v1/admin/ops/stuck-orders/{id}/finish [post]
func (h *Handlers) StuckFinish(c *gin.Context) {
	res, err := h.deps.Payments.ManualFinish(c.Request.Context(), c.Param("id"), actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, res)
}

// DeadLetterList 双死信合并列表。
// @Summary 死信列表（按 service 分发；publish+consume 归一）
// @Tags ops
// @Produce json
// @Param service path string true "order-svc / user-svc / sourcing-svc / product-svc / notify-svc"
// @Param page query int false "页码（四个 MySQL 服务）"
// @Param page_size query int false "页大小（四个 MySQL 服务）"
// @Param consumer_group query string false "消费组筛选（notify-svc）"
// @Param cursor query string false "不透明游标（notify-svc）"
// @Param limit query int false "每页条数（notify-svc）"
// @Success 200 {object} object
// @Router /api/v1/admin/ops/{service}/dead-letters [get]
func (h *Handlers) DeadLetterList(c *gin.Context) {
	if c.Param("service") != "order-svc" {
		respondError(c, apperr.ErrInvalidParam.WithMessage("service must be order-svc"))
		return
	}
	page, pageSize, ok := paging(c)
	if !ok {
		return
	}
	items, total, err := h.deps.Ops.ListDeadLetters(c.Request.Context(), page, pageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	views := make([]gin.H, 0, len(items))
	for _, dl := range items {
		movedAt := ""
		if dl.MovedAt != nil {
			movedAt = dl.MovedAt.Format(time.RFC3339Nano)
		}
		views = append(views, gin.H{
			"id": dl.ID, "source": dl.Source, "event_id": dl.EventID, "event_type": dl.EventType,
			"topic": dl.Topic, "consumer_group": dl.ConsumerGroup, "payload": dl.Payload,
			"error_message": dl.ErrorMessage, "delivery_attempts": dl.DeliveryAttempts,
			"trace_context": dl.TraceContext, "created_at": dl.CreatedAt, "moved_at": movedAt,
			"replayable": dl.Replayable,
		})
	}
	respondOK(c, pageEnvelope(views, total, page, pageSize))
}

// DeadLetterReplay 死信人工重放。
// @Summary 死信重放（按 service 分发；双表消歧）
// @Tags ops
// @Produce json
// @Param service path string true "order-svc / user-svc / sourcing-svc / product-svc / notify-svc"
// @Param id path string true "死信行 ID"
// @Success 200 {object} object
// @Router /api/v1/admin/ops/{service}/dead-letters/{id}/replay [post]
func (h *Handlers) DeadLetterReplay(c *gin.Context) {
	res, err := h.deps.Ops.ReplayDeadLetter(c.Request.Context(), c.Param("service"), c.Param("id"), actor(c))
	if err != nil {
		respondError(c, err)
		return
	}
	respondOK(c, res)
}

// resolveClientIP 只让受信 gateway 使用单 IP XFF；非受信直连忽略转发头。
// 受信对端却给出缺失、多段或非法 XFF 时 fail-closed，避免把 gateway IP 写入签章证据。
func resolveClientIP(r *http.Request, trusted []netip.Prefix) (string, error) {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return "", apperr.ErrInvalidParam
	}
	peerIP := peer.Addr().Unmap()
	trustedPeer := false
	for _, prefix := range trusted {
		if prefix.Contains(peerIP) {
			trustedPeer = true
			break
		}
	}
	if !trustedPeer {
		return peerIP.String(), nil
	}
	raw := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	if raw == "" || strings.Contains(raw, ",") {
		return "", apperr.ErrInvalidParam
	}
	clientIP, err := netip.ParseAddr(raw)
	if err != nil {
		return "", apperr.ErrInvalidParam
	}
	return clientIP.Unmap().String(), nil
}
