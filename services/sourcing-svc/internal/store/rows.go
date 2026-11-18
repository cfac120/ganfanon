package store

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// 持久化行结构（ScanRows 只支持导出平铺字段 + db tag）。
// JSON 列（categories / items / top3 / payload / trace_context）一律 json.RawMessage：
// NULL 扫描为 nil；行↔领域转换只做映射，不承载匹配、排序、状态机等业务规则（GC25）。

// SourcingRequestRow sourcing_requests 行（S1 17 列）。
type SourcingRequestRow struct {
	ID                      string           `db:"id"`
	OrderID                 string           `db:"order_id"`
	Status                  string           `db:"status"`
	Deadline                time.Time        `db:"deadline"`
	QuoteDeadlineNotifiedAt *time.Time       `db:"quote_deadline_notified_at"`
	SalesID                 *string          `db:"sales_id"`
	Categories              json.RawMessage  `db:"categories"`
	Items                   json.RawMessage  `db:"items"`
	QualityStandard         int              `db:"quality_standard"`
	SupplierID              *string          `db:"supplier_id"`
	SelectionSource         *string          `db:"selection_source"`
	QuoteCount              int              `db:"quote_count"`
	Top3                    *json.RawMessage `db:"top3"`
	SelectedAt              *time.Time       `db:"selected_at"`
	CancelledAt             *time.Time       `db:"cancelled_at"`
	CreatedAt               time.Time        `db:"created_at"`
	UpdatedAt               time.Time        `db:"updated_at"`
}

// sourcingListRow 列表行：17 列剔除 items / top3（§9.4 列表字段集）+ SUP 视角 bid_submitted。
// 平铺声明（ScanRows 拒绝嵌套 struct；嵌入 SourcingRequestRow 会触发 nestedBad）。
type sourcingListRow struct {
	ID                      string          `db:"id"`
	OrderID                 string          `db:"order_id"`
	Status                  string          `db:"status"`
	Deadline                time.Time       `db:"deadline"`
	QuoteDeadlineNotifiedAt *time.Time      `db:"quote_deadline_notified_at"`
	SalesID                 *string         `db:"sales_id"`
	Categories              json.RawMessage `db:"categories"`
	QualityStandard         int             `db:"quality_standard"`
	SupplierID              *string         `db:"supplier_id"`
	SelectionSource         *string         `db:"selection_source"`
	QuoteCount              int             `db:"quote_count"`
	SelectedAt              *time.Time      `db:"selected_at"`
	CancelledAt             *time.Time      `db:"cancelled_at"`
	CreatedAt               time.Time       `db:"created_at"`
	UpdatedAt               time.Time       `db:"updated_at"`
	BidSubmitted            bool            `db:"bid_submitted"`
}

// toListItem 列表行 → 领域行（列表不携带 items / top3，置空）。
func (r *sourcingListRow) toListItem() (*model.SourcingListItem, error) {
	item := &model.SourcingListItem{
		BidSubmitted: r.BidSubmitted,
		SourcingRequest: model.SourcingRequest{
			ID:                      r.ID,
			OrderID:                 r.OrderID,
			Status:                  r.Status,
			Deadline:                r.Deadline,
			QuoteDeadlineNotifiedAt: r.QuoteDeadlineNotifiedAt,
			SalesID:                 r.SalesID,
			QualityStandard:         r.QualityStandard,
			SupplierID:              r.SupplierID,
			SelectionSource:         r.SelectionSource,
			QuoteCount:              r.QuoteCount,
			SelectedAt:              r.SelectedAt,
			CancelledAt:             r.CancelledAt,
			CreatedAt:               r.CreatedAt,
			UpdatedAt:               r.UpdatedAt,
		},
	}
	if err := json.Unmarshal(r.Categories, &item.Categories); err != nil {
		return nil, fmt.Errorf("store: sourcing list %s categories: %w", r.ID, err)
	}
	return item, nil
}

func (r *SourcingRequestRow) toSourcingRequest() (*model.SourcingRequest, error) {
	sr := &model.SourcingRequest{
		ID:                      r.ID,
		OrderID:                 r.OrderID,
		Status:                  r.Status,
		Deadline:                r.Deadline,
		QuoteDeadlineNotifiedAt: r.QuoteDeadlineNotifiedAt,
		SalesID:                 r.SalesID,
		QualityStandard:         r.QualityStandard,
		SupplierID:              r.SupplierID,
		SelectionSource:         r.SelectionSource,
		QuoteCount:              r.QuoteCount,
		SelectedAt:              r.SelectedAt,
		CancelledAt:             r.CancelledAt,
		CreatedAt:               r.CreatedAt,
		UpdatedAt:               r.UpdatedAt,
	}
	if err := json.Unmarshal(r.Categories, &sr.Categories); err != nil {
		return nil, fmt.Errorf("store: sourcing %s categories: %w", r.ID, err)
	}
	if err := json.Unmarshal(r.Items, &sr.Items); err != nil {
		return nil, fmt.Errorf("store: sourcing %s items: %w", r.ID, err)
	}
	if r.Top3 != nil && len(*r.Top3) > 0 {
		if err := json.Unmarshal(*r.Top3, &sr.Top3); err != nil {
			return nil, fmt.Errorf("store: sourcing %s top3: %w", r.ID, err)
		}
	}
	return sr, nil
}

// marshalJSON 把领域切片序列化为 JSON 列值（接口 nil → SQL NULL；空切片 → "[]"）。
func marshalJSON(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("store: marshal json: %w", err)
	}
	return b, nil
}

// BidRow bids 行（S6 7 列）。
type BidRow struct {
	ID            string     `db:"id"`
	SourcingID    string     `db:"sourcing_id"`
	SupplierID    string     `db:"supplier_id"`
	QuoteAmount   string     `db:"quote_amount"`
	QuoteLeadDays int        `db:"quote_lead_days"`
	UpdatedAt     *time.Time `db:"updated_at"`
	CreatedAt     time.Time  `db:"created_at"`
}

func (r *BidRow) toBid() *model.Bid {
	return &model.Bid{
		ID:            r.ID,
		SourcingID:    r.SourcingID,
		SupplierID:    r.SupplierID,
		QuoteAmount:   r.QuoteAmount,
		QuoteLeadDays: r.QuoteLeadDays,
		UpdatedAt:     r.UpdatedAt,
		CreatedAt:     r.CreatedAt,
	}
}

// SupplierRow suppliers 行（S1 4 列）。
type SupplierRow struct {
	SupplierID string    `db:"supplier_id"`
	Name       string    `db:"name"`
	Status     string    `db:"status"`
	UpdatedAt  time.Time `db:"updated_at"`
}

func (r *SupplierRow) toSupplier() *model.Supplier {
	return &model.Supplier{
		SupplierID: r.SupplierID,
		Name:       r.Name,
		Status:     r.Status,
		UpdatedAt:  r.UpdatedAt,
	}
}

// SupplierTagRow supplier_tags 行（S1 4 列）。
type SupplierTagRow struct {
	SupplierID      string    `db:"supplier_id"`
	Category        string    `db:"category"`
	QualityStandard int       `db:"quality_standard"`
	UpdatedAt       time.Time `db:"updated_at"`
}

func (r *SupplierTagRow) toTag() *model.SupplierTag {
	return &model.SupplierTag{
		SupplierID:      r.SupplierID,
		Category:        r.Category,
		QualityStandard: r.QualityStandard,
		UpdatedAt:       r.UpdatedAt,
	}
}

// InvitationRow sourcing_invitations 行（S1 3 列）。
type InvitationRow struct {
	SourcingID string    `db:"sourcing_id"`
	SupplierID string    `db:"supplier_id"`
	InvitedAt  time.Time `db:"invited_at"`
}

// CancelledOrderRow cancelled_orders 行（S1 2 列）。
type CancelledOrderRow struct {
	OrderID     string    `db:"order_id"`
	CancelledAt time.Time `db:"cancelled_at"`
}

// supplierBidRow S23 历史报价行（bids JOIN sourcing_requests 的 win/status 派生列）。
type supplierBidRow struct {
	SourcingID    string     `db:"sourcing_id"`
	Status        string     `db:"status"`
	QuoteAmount   string     `db:"quote_amount"`
	QuoteLeadDays int        `db:"quote_lead_days"`
	CreatedAt     time.Time  `db:"created_at"`
	UpdatedAt     *time.Time `db:"updated_at"`
	Win           bool       `db:"win"`
}

func (r *supplierBidRow) toSupplierBid() *model.SupplierBid {
	return &model.SupplierBid{
		SourcingID:    r.SourcingID,
		Status:        r.Status,
		QuoteAmount:   r.QuoteAmount,
		QuoteLeadDays: r.QuoteLeadDays,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
		Win:           r.Win,
	}
}

// dashboardRow ① ② 的聚合行（SUM 均经 COALESCE，空表不产生 NULL）。
type dashboardRow struct {
	Active    int64 `db:"active"`
	Awaiting  int64 `db:"awaiting"`
	Completed int64 `db:"completed"`
	Selected  int64 `db:"selected"`
	Total     int64 `db:"total"`
}

// distributionRow ④ 供应商材质分布行。
type distributionRow struct {
	Category string `db:"category"`
	Count    int64  `db:"cnt"`
}

// supplierBidStatsRow S21 行（LEFT JOIN 的 COUNT 永不为 NULL）。
type supplierBidStatsRow struct {
	SupplierID   string `db:"supplier_id"`
	SupplierName string `db:"name"`
	TotalBids    int64  `db:"total_bids"`
	Wins         int64  `db:"wins"`
}

func (r *supplierBidStatsRow) toStats() *model.SupplierBidStats {
	stats := &model.SupplierBidStats{
		SupplierID:   r.SupplierID,
		SupplierName: r.SupplierName,
		TotalBids:    int(r.TotalBids),
		Wins:         int(r.Wins),
	}
	if r.TotalBids > 0 {
		stats.WinRate = float64(r.Wins) / float64(r.TotalBids)
	}
	return stats
}

// deadLetterRow 双死信 UNION ALL 归一行（OR20 ④；发布侧 topic / consumer_group 以空串占位，
// topic 由 service 以注入的 SourcingTopic 回填；消费侧 moved_at 为 NULL）。
// Payload / TraceContext 可空（消费侧两列均 NULL 可；发布侧仅 trace_context）——
// database/sql 不支持 NULL → *[]byte 直接扫描，二级指针承载 NULL。
type deadLetterRow struct {
	ID               string           `db:"id"`
	Source           string           `db:"source"`
	EventID          string           `db:"event_id"`
	EventType        string           `db:"event_type"`
	Topic            string           `db:"topic"`
	ConsumerGroup    string           `db:"consumer_group"`
	Payload          *json.RawMessage `db:"payload"`
	ErrorMessage     string           `db:"error_message"`
	DeliveryAttempts int              `db:"delivery_attempts"`
	TraceContext     *json.RawMessage `db:"trace_context"`
	CreatedAt        time.Time        `db:"created_at"`
	MovedAt          *time.Time       `db:"moved_at"`
}

func (r *deadLetterRow) toDeadLetterItem() *model.DeadLetterItem {
	item := &model.DeadLetterItem{
		ID:               r.ID,
		Source:           r.Source,
		EventID:          r.EventID,
		EventType:        r.EventType,
		Topic:            r.Topic,
		ConsumerGroup:    r.ConsumerGroup,
		ErrorMessage:     r.ErrorMessage,
		DeliveryAttempts: r.DeliveryAttempts,
		CreatedAt:        r.CreatedAt,
		MovedAt:          r.MovedAt,
		Replayable:       true,
	}
	if r.Payload != nil {
		item.Payload = *r.Payload
	}
	if r.TraceContext != nil {
		item.TraceContext = *r.TraceContext
	}
	return item
}

// publishDeadLetterRow 发布侧死信整行（重放重插 outbox 需 aggregate_id / payload / trace_context）。
type publishDeadLetterRow struct {
	ID               string           `db:"id"`
	OriginalID       string           `db:"original_id"`
	AggregateID      string           `db:"aggregate_id"`
	EventType        string           `db:"event_type"`
	Payload          json.RawMessage  `db:"payload"`
	DeliveryAttempts int              `db:"delivery_attempts"`
	TraceContext     *json.RawMessage `db:"trace_context"`
	ErrorMessage     string           `db:"error_message"`
	OriginalCreated  time.Time        `db:"original_created_at"`
	MovedAt          *time.Time       `db:"moved_at"`
}

func (r *publishDeadLetterRow) toDeadLetterItem() *model.DeadLetterItem {
	item := &model.DeadLetterItem{
		ID:               r.ID,
		Source:           model.SourcePublish,
		EventID:          r.OriginalID,
		EventType:        r.EventType,
		Payload:          r.Payload,
		DeliveryAttempts: r.DeliveryAttempts,
		ErrorMessage:     r.ErrorMessage,
		CreatedAt:        r.OriginalCreated,
		MovedAt:          r.MovedAt,
		Replayable:       true,
		AggregateID:      r.AggregateID,
	}
	if r.TraceContext != nil {
		item.TraceContext = *r.TraceContext
	}
	return item
}

// consumeDeadLetterRow 消费侧死信整行（重放按 event_type 重跑 handler）。
type consumeDeadLetterRow struct {
	ID            string           `db:"id"`
	EventID       string           `db:"event_id"`
	EventType     string           `db:"event_type"`
	Topic         string           `db:"topic"`
	ConsumerGroup string           `db:"consumer_group"`
	Payload       *json.RawMessage `db:"payload"`
	ErrorMessage  string           `db:"error_message"`
	RetryCount    int              `db:"retry_count"`
	TraceContext  *json.RawMessage `db:"trace_context"`
	CreatedAt     time.Time        `db:"created_at"`
}

func (r *consumeDeadLetterRow) toDeadLetterItem() *model.DeadLetterItem {
	item := &model.DeadLetterItem{
		ID:               r.ID,
		Source:           model.SourceConsume,
		EventID:          r.EventID,
		EventType:        r.EventType,
		Topic:            r.Topic,
		ConsumerGroup:    r.ConsumerGroup,
		ErrorMessage:     r.ErrorMessage,
		DeliveryAttempts: r.RetryCount,
		CreatedAt:        r.CreatedAt,
		Replayable:       true,
	}
	if r.Payload != nil {
		item.Payload = *r.Payload
	}
	if r.TraceContext != nil {
		item.TraceContext = *r.TraceContext
	}
	return item
}
