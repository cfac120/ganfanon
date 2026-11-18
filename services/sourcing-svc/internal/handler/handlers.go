package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/gin-gonic/gin"
)

// Handlers REST 端点集合（薄壳：binding → actor → service → 视图 / respondError）。
type Handlers struct {
	sourcing SourcingService
	supplier SupplierService
	ops      OpsService
}

// NewHandlers 构造端点集合。
func NewHandlers(sourcing SourcingService, supplier SupplierService, ops OpsService) *Handlers {
	return &Handlers{sourcing: sourcing, supplier: supplier, ops: ops}
}

// --- 视图（§9.4 字段白名单的 handler 侧唯一装配点） ---

// listView 内部视角列表行（S1 17 列剔除 items / top3，§9.4）。
type listView struct {
	ID                      string     `json:"id"`
	OrderID                 string     `json:"order_id"`
	Status                  string     `json:"status"`
	Deadline                time.Time  `json:"deadline"`
	QuoteDeadlineNotifiedAt *time.Time `json:"quote_deadline_notified_at"`
	SalesID                 *string    `json:"sales_id"`
	Categories              []string   `json:"categories"`
	QualityStandard         int        `json:"quality_standard"`
	SupplierID              *string    `json:"supplier_id"`
	SelectionSource         *string    `json:"selection_source"`
	QuoteCount              int        `json:"quote_count"`
	SelectedAt              *time.Time `json:"selected_at"`
	CancelledAt             *time.Time `json:"cancelled_at"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

// supplierListView SUP 视角显式白名单 8 字段（§9.4：不返回他人报价 / top3 / 内部列）。
type supplierListView struct {
	ID              string     `json:"id"`
	Status          string     `json:"status"`
	Deadline        time.Time  `json:"deadline"`
	Categories      []string   `json:"categories"`
	QualityStandard int        `json:"quality_standard"`
	BidSubmitted    bool       `json:"bid_submitted"`
	SelectedAt      *time.Time `json:"selected_at"`
	SupplierID      *string    `json:"supplier_id"`
}

// bidView S6 报价响应五字段（POST bids 响应与 SUP 详情 bid 对象共用形状）。
type bidView struct {
	SourcingID    string     `json:"sourcing_id"`
	QuoteAmount   string     `json:"quote_amount"`
	QuoteLeadDays int        `json:"quote_lead_days"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     *time.Time `json:"updated_at"`
}

// internalBidView A/SA/S 详情与选定响应的 bids[]（S6 bids 七列）。
type internalBidView struct {
	ID            string     `json:"id"`
	SourcingID    string     `json:"sourcing_id"`
	SupplierID    string     `json:"supplier_id"`
	QuoteAmount   string     `json:"quote_amount"`
	QuoteLeadDays int        `json:"quote_lead_days"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     *time.Time `json:"updated_at"`
}

// detailView 内部详情（§9.4：列表字段 + items + bids（数值升序）+ top3）。
type detailView struct {
	listView
	Items []model.SourcingItem `json:"items"`
	Bids  []internalBidView    `json:"bids"`
	Top3  []model.RankedBid    `json:"top3"`
}

// supplierDetailView SUP 详情（§9.4 角色裁剪：status / items / categories /
// quality_standard / deadline + bid；无报价 bid=null）。
type supplierDetailView struct {
	Status          string               `json:"status"`
	Items           []model.SourcingItem `json:"items"`
	Categories      []string             `json:"categories"`
	QualityStandard int                  `json:"quality_standard"`
	Deadline        time.Time            `json:"deadline"`
	Bid             *bidView             `json:"bid"`
}

// pageEnvelope 列表响应包络（GC23：total / page / page_size）。
type pageEnvelope struct {
	Items    any   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// myBidView 我的历史报价行（S23 七字段）。
type myBidView struct {
	SourcingID    string     `json:"sourcing_id"`
	Status        string     `json:"status"`
	QuoteAmount   string     `json:"quote_amount"`
	QuoteLeadDays int        `json:"quote_lead_days"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     *time.Time `json:"updated_at"`
	Win           bool       `json:"win"`
}

// supplierNameView active 名录行（§9.4：supplier_id / supplier_name / status）。
type supplierNameView struct {
	SupplierID   string `json:"supplier_id"`
	SupplierName string `json:"supplier_name"`
	Status       string `json:"status"`
}

// statsEnvelope 供应商竞标统计响应（全量、不分页，GC23 例外）。
type statsEnvelope struct {
	Items []model.SupplierBidStats `json:"items"`
}

// deadLetterView 双死信归一列表行（OR20 ④ 字段清单）。
type deadLetterView struct {
	ID               string          `json:"id"`
	Source           string          `json:"source"`
	EventID          string          `json:"event_id"`
	EventType        string          `json:"event_type"`
	Topic            string          `json:"topic"`
	ConsumerGroup    string          `json:"consumer_group"`
	Payload          json.RawMessage `json:"payload"`
	ErrorMessage     string          `json:"error_message"`
	DeliveryAttempts int             `json:"delivery_attempts"`
	TraceContext     json.RawMessage `json:"trace_context"`
	CreatedAt        time.Time       `json:"created_at"`
	MovedAt          string          `json:"moved_at"` // 发布侧 = 移入死信时刻；消费侧空串（OR20 ④，同 product-svc）
	Replayable       bool            `json:"replayable"`
}

// toListView 由领域行装配内部视角列表行（§9.4 15 字段白名单）。
func toListView(sr model.SourcingRequest) listView {
	return listView{
		ID: sr.ID, OrderID: sr.OrderID, Status: sr.Status, Deadline: sr.Deadline,
		QuoteDeadlineNotifiedAt: sr.QuoteDeadlineNotifiedAt, SalesID: sr.SalesID,
		Categories: sr.Categories, QualityStandard: sr.QualityStandard,
		SupplierID: sr.SupplierID, SelectionSource: sr.SelectionSource, QuoteCount: sr.QuoteCount,
		SelectedAt: sr.SelectedAt, CancelledAt: sr.CancelledAt,
		CreatedAt: sr.CreatedAt, UpdatedAt: sr.UpdatedAt,
	}
}

// toDetailView 由详情模型装配内部视角详情（items / bids / top3）。
func toDetailView(detail *model.SourcingDetail) detailView {
	sr := detail.Request
	view := detailView{
		listView: toListView(sr),
		Items:    sr.Items,
		Bids:     make([]internalBidView, 0, len(detail.Bids)),
		Top3:     sr.Top3,
	}
	for _, b := range detail.Bids {
		view.Bids = append(view.Bids, internalBidView{
			ID: b.ID, SourcingID: b.SourcingID, SupplierID: b.SupplierID,
			QuoteAmount: b.QuoteAmount, QuoteLeadDays: b.QuoteLeadDays,
			CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt,
		})
	}
	return view
}

// --- 端点 ---

// List GET /api/v1/sourcing（§9.4 第 1 行）。
func (h *Handlers) List(c *gin.Context) {
	var q struct {
		middleware.PagingQuery
		Statuses     []string `form:"status"`
		BidSubmitted string   `form:"bid_submitted"`
		Win          string   `form:"win"`
	}
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid query parameters"))
		return
	}
	bidSubmitted, err := optionalBool(q.BidSubmitted)
	if err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid query parameters"))
		return
	}
	win, err := optionalBool(q.Win)
	if err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid query parameters"))
		return
	}

	actor := currentActor(c)
	page, err := h.sourcing.ListSourcing(c.Request.Context(), actor, model.SourcingListQuery{
		Actor:        actor,
		Statuses:     q.Statuses,
		BidSubmitted: bidSubmitted,
		Win:          win,
		Page:         q.Page,
		PageSize:     q.PageSize,
	})
	if err != nil {
		respondError(c, err)
		return
	}

	var items any
	if actor.Role == jwtx.RoleSupplier {
		views := make([]supplierListView, 0, len(page.Items))
		for _, it := range page.Items {
			views = append(views, supplierListView{
				ID: it.ID, Status: it.Status, Deadline: it.Deadline,
				Categories: it.Categories, QualityStandard: it.QualityStandard,
				BidSubmitted: it.BidSubmitted, SelectedAt: it.SelectedAt, SupplierID: it.SupplierID,
			})
		}
		items = views
	} else {
		views := make([]listView, 0, len(page.Items))
		for _, it := range page.Items {
			views = append(views, toListView(it.SourcingRequest))
		}
		items = views
	}
	c.JSON(http.StatusOK, pageEnvelope{Items: items, Total: page.Total, Page: page.Page, PageSize: page.PageSize})
}

// Detail GET /api/v1/sourcing/:id（§9.4 第 2 行：内部含 bids/top3；SUP 裁剪 + bid=null）。
func (h *Handlers) Detail(c *gin.Context) {
	actor := currentActor(c)
	detail, err := h.sourcing.GetSourcingDetail(c.Request.Context(), actor, c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	if actor.Role == jwtx.RoleSupplier {
		view := supplierDetailView{
			Status:          detail.Request.Status,
			Items:           detail.Request.Items,
			Categories:      detail.Request.Categories,
			QualityStandard: detail.Request.QualityStandard,
			Deadline:        detail.Request.Deadline,
		}
		if detail.OwnBid != nil {
			view.Bid = &bidView{
				SourcingID: detail.OwnBid.SourcingID, QuoteAmount: detail.OwnBid.QuoteAmount,
				QuoteLeadDays: detail.OwnBid.QuoteLeadDays,
				CreatedAt:     detail.OwnBid.CreatedAt, UpdatedAt: detail.OwnBid.UpdatedAt,
			}
		}
		c.JSON(http.StatusOK, view)
		return
	}
	c.JSON(http.StatusOK, toDetailView(detail))
}

// SubmitBid POST /api/v1/sourcing/:id/bids（§9.4 第 3 行：入参两字段；200 响应五字段）。
func (h *Handlers) SubmitBid(c *gin.Context) {
	var body struct {
		QuoteAmount   string `json:"quote_amount" binding:"required"`
		QuoteLeadDays int    `json:"quote_lead_days" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid request body"))
		return
	}
	actor := currentActor(c)
	bid, err := h.sourcing.SubmitBid(c.Request.Context(), actor.UserID, c.Param("id"), model.BidInput{
		QuoteAmount:   body.QuoteAmount,
		QuoteLeadDays: body.QuoteLeadDays,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, bidView{
		SourcingID: bid.SourcingID, QuoteAmount: bid.QuoteAmount, QuoteLeadDays: bid.QuoteLeadDays,
		CreatedAt: bid.CreatedAt, UpdatedAt: bid.UpdatedAt,
	})
}

// MyBids GET /api/v1/sourcing/bids（§9.4 第 4 行 / S23：仅本人；win 可选；七字段）。
func (h *Handlers) MyBids(c *gin.Context) {
	var q struct {
		middleware.PagingQuery
		Win string `form:"win"`
	}
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid query parameters"))
		return
	}
	win, err := optionalBool(q.Win)
	if err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid query parameters"))
		return
	}
	actor := currentActor(c)
	page, err := h.supplier.ListMyBids(c.Request.Context(), actor.UserID, model.MyBidsQuery{
		Win: win, Page: q.Page, PageSize: q.PageSize,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	views := make([]myBidView, 0, len(page.Items))
	for _, b := range page.Items {
		views = append(views, myBidView{
			SourcingID: b.SourcingID, Status: b.Status, QuoteAmount: b.QuoteAmount,
			QuoteLeadDays: b.QuoteLeadDays, CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt, Win: b.Win,
		})
	}
	c.JSON(http.StatusOK, pageEnvelope{Items: views, Total: page.Total, Page: page.Page, PageSize: page.PageSize})
}

// SelectSupplier POST /api/v1/sourcing/:id/select（§9.4 第 5 行 / §九 ⑦：
// 成功 200 返回变更后内部详情快照）。
func (h *Handlers) SelectSupplier(c *gin.Context) {
	var body struct {
		SupplierID      string `json:"supplier_id"`
		SelectionSource string `json:"selection_source"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid request body"))
		return
	}
	actor := currentActor(c)
	detail, err := h.sourcing.SelectSupplier(c.Request.Context(), actor.UserID, c.Param("id"), model.SelectInput{
		SupplierID: body.SupplierID, SelectionSource: body.SelectionSource,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, toDetailView(detail))
}

// ActiveSuppliers GET /api/v1/sourcing/suppliers（§9.4 第 6 行：本地 active 名录、分页 GC23）。
func (h *Handlers) ActiveSuppliers(c *gin.Context) {
	var q middleware.PagingQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid query parameters"))
		return
	}
	page, err := h.supplier.ListActiveSuppliers(c.Request.Context(), q.Page, q.PageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	views := make([]supplierNameView, 0, len(page.Items))
	for _, s := range page.Items {
		views = append(views, supplierNameView{SupplierID: s.SupplierID, SupplierName: s.Name, Status: s.Status})
	}
	c.JSON(http.StatusOK, pageEnvelope{Items: views, Total: page.Total, Page: page.Page, PageSize: page.PageSize})
}

// SupplierStats GET /api/v1/sourcing/suppliers/stats（§9.4 第 7 行 / S21：全量不分页）。
func (h *Handlers) SupplierStats(c *gin.Context) {
	supplierID := c.Query("supplier_id")
	var sid *string
	if supplierID != "" {
		sid = &supplierID
	}
	timeFrom, err := optionalTime(c.Query("time_from"))
	if err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid query parameters"))
		return
	}
	timeTo, err := optionalTime(c.Query("time_to"))
	if err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid query parameters"))
		return
	}
	page, err := h.supplier.GetSupplierBidStats(c.Request.Context(), model.SupplierStatsQuery{
		SupplierID: sid, TimeFrom: timeFrom, TimeTo: timeTo,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, statsEnvelope{Items: page.Items})
}

// DeadLetterList GET /api/v1/admin/ops/:service/dead-letters（§9.4 第 8 行 / OR20 ④）。
func (h *Handlers) DeadLetterList(c *gin.Context) {
	if err := checkOpsService(c.Param("service")); err != nil {
		respondError(c, err)
		return
	}
	var q middleware.PagingQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid query parameters"))
		return
	}
	page, err := h.ops.ListDeadLetters(c.Request.Context(), q.Page, q.PageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	views := make([]deadLetterView, 0, len(page.Items))
	for _, d := range page.Items {
		movedAt := "" // 消费侧空串、字段不省略（OR20 ④）；发布侧渲染 UTC RFC3339Nano
		if d.MovedAt != nil {
			movedAt = d.MovedAt.UTC().Format(time.RFC3339Nano)
		}
		views = append(views, deadLetterView{
			ID: d.ID, Source: d.Source, EventID: d.EventID, EventType: d.EventType,
			Topic: d.Topic, ConsumerGroup: d.ConsumerGroup, Payload: d.Payload,
			ErrorMessage: d.ErrorMessage, DeliveryAttempts: d.DeliveryAttempts,
			TraceContext: d.TraceContext, CreatedAt: d.CreatedAt, MovedAt: movedAt, Replayable: d.Replayable,
		})
	}
	c.JSON(http.StatusOK, pageEnvelope{Items: views, Total: page.Total, Page: page.Page, PageSize: page.PageSize})
}

// DeadLetterReplay POST /api/v1/admin/ops/:service/dead-letters/:id/replay
// （§9.4 第 9 行 / OR20 ④：{replayed:true,id,source}）。
func (h *Handlers) DeadLetterReplay(c *gin.Context) {
	if err := checkOpsService(c.Param("service")); err != nil {
		respondError(c, err)
		return
	}
	actor := currentActor(c)
	result, err := h.ops.ReplayDeadLetter(c.Request.Context(), actor.UserID, c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

// --- 辅助 ---

// currentActor 从认证上下文构造 Actor（user_id / role 由 JWTAuthWithRevocation 注入）。
func currentActor(c *gin.Context) model.Actor {
	return model.Actor{UserID: middleware.CtxUserID(c), Role: middleware.CtxUserRole(c)}
}

// optionalBool 解析可选 bool（空 = nil；非法 → error）。
func optionalBool(s string) (*bool, error) {
	if s == "" {
		return nil, nil
	}
	v, err := strconv.ParseBool(s)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// optionalTime 解析可选 ISO 8601 UTC 时间（FE11；空 = nil；非法 → error）。
func optionalTime(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, err
	}
	_, offset := t.Zone()
	if offset != 0 {
		return nil, errors.New("time must be UTC")
	}
	return &t, nil
}

// checkOpsService §9.4 死信两行 {service} 白名单：本服务只受理 sourcing-svc（非法 400）。
func checkOpsService(service string) error {
	if service != "sourcing-svc" {
		return apperr.ErrInvalidParam.WithMessage("unknown service")
	}
	return nil
}

// respondError 统一 FW10 错误响应（{"code","message","trace_id"}），同 user-svc 口径。
func respondError(c *gin.Context, err error) {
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
	c.JSON(appErr.HTTPStatus, apperr.NewErrorResponse(&appErr, apperr.TraceIDFromCtx(c.Request.Context())))
}
