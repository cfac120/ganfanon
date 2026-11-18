package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/google/uuid"
)

// 五类发布事件（PascalCase 表内名 ↔ dot.case Kafka 名，S3 / S7 / S15 / S16 / S17）。
const (
	eventSourcingPublished        = "SourcingPublished"
	eventSourcingQuoteDeadline    = "SourcingQuoteDeadline"
	eventSourcingReviewStarted    = "SourcingReviewStarted"
	eventSourcingSupplierSelected = "SourcingSupplierSelected"
	eventSourcingCancelled        = "SourcingCancelled"

	kafkaSourcingPublished        = "sourcing.published"
	kafkaSourcingQuoteDeadline    = "sourcing.quote.deadline"
	kafkaSourcingReviewStarted    = "sourcing.review.started"
	kafkaSourcingSupplierSelected = "sourcing.supplier.selected"
	kafkaSourcingCancelled        = "sourcing.cancelled"

	// timeRFC3339Milli ISO 8601 UTC（毫秒精度，FE11 / GC2）。
	timeRFC3339Milli = "2006-01-02T15:04:05.000Z"
)

// EventTypeMap PascalCase → dot.case 精确映射（组件⑤ Worker 使用；
// 五个事件一一映射，不得依赖 serializer 对漏配事件的 fallback）。
var EventTypeMap = map[string]string{
	eventSourcingPublished:        kafkaSourcingPublished,
	eventSourcingQuoteDeadline:    kafkaSourcingQuoteDeadline,
	eventSourcingReviewStarted:    kafkaSourcingReviewStarted,
	eventSourcingSupplierSelected: kafkaSourcingSupplierSelected,
	eventSourcingCancelled:        kafkaSourcingCancelled,
}

// 消费侧事件名（processed_events.event_type 与 consumer_dead_letter.event_type 的 dot.case 值）。
const (
	EventOrderConfirmed     = "order.confirmed"
	EventOrderCancelled     = "order.cancelled"
	EventSupplierChanged    = "user.supplier.changed"
	EventSupplierTagChanged = "user.supplier_tag.changed"
)

// 通知 payload 公共契约（§2.2）：event_id 顶层 + target 字段双轨制 + sourcing_id 回链键。
// 五个通知事件的 inbox 回链键一律 sourcing_id（N32）。
type notifyPayload struct {
	EventID       string   `json:"event_id"`
	SourcingID    string   `json:"sourcing_id"`
	TargetUserIDs []string `json:"target_user_ids"`
	TargetRoles   []string `json:"target_roles,omitempty"`
}

type reviewStartedPayload struct {
	EventID     string            `json:"event_id"`
	SourcingID  string            `json:"sourcing_id"`
	OrderID     string            `json:"order_id"`
	QuoteCount  int               `json:"quote_count"`
	Top3        []model.RankedBid `json:"top3"`
	TargetRoles []string          `json:"target_roles"`
}

type supplierSelectedPayload struct {
	EventID       string   `json:"event_id"`
	SourcingID    string   `json:"sourcing_id"`
	OrderID       string   `json:"order_id"`
	SupplierID    string   `json:"supplier_id"`
	SelectedAt    string   `json:"selected_at"`
	QuoteLeadDays *int     `json:"quote_lead_days"`
	TargetUserIDs []string `json:"target_user_ids,omitempty"`
}

// appendOutbox 写 Outbox 行（ID=payload.event_id、AggregateID=sourcing_id、key=sourcing_id——
// 聚合前序护栏与 W3C 头复用 pkg/outbox 框架）。event_id 预生成，经 fill 同值写入
// record.ID 与 payload 顶层（§2.2：event_id = outbox 行 id，processed_events / inbox 幂等键取值源）。
func appendOutbox(ctx context.Context, tx *sql.Tx, sourcingID, eventType string, fill func(eventID string) any) (string, error) {
	eventID := uuid.NewString()
	raw, err := json.Marshal(fill(eventID))
	if err != nil {
		return "", fmt.Errorf("events: marshal %s payload: %w", eventType, err)
	}
	if err := outbox.InsertRecord(ctx, tx, "outbox", &outbox.OutboxRecord{
		ID:          eventID,
		AggregateID: sourcingID,
		EventType:   eventType,
		Payload:     raw,
	}); err != nil {
		return "", fmt.Errorf("events: insert %s: %w", eventType, err)
	}
	return eventID, nil
}

// appendSourcingPublished #7 采购需求已发布（S3）：接收人 = 邀约快照全集。
func appendSourcingPublished(ctx context.Context, tx *sql.Tx, sourcingID string, targetUserIDs []string) error {
	_, err := appendOutbox(ctx, tx, sourcingID, eventSourcingPublished, func(eventID string) any {
		return notifyPayload{EventID: eventID, SourcingID: sourcingID, TargetUserIDs: targetUserIDs}
	})
	return err
}

// appendSourcingQuoteDeadline #8 报价即将截止（S7）：接收人 = 邀约快照 − 已报价者。
func appendSourcingQuoteDeadline(ctx context.Context, tx *sql.Tx, sourcingID string, targetUserIDs []string) error {
	_, err := appendOutbox(ctx, tx, sourcingID, eventSourcingQuoteDeadline, func(eventID string) any {
		return notifyPayload{EventID: eventID, SourcingID: sourcingID, TargetUserIDs: targetUserIDs}
	})
	return err
}

// appendSourcingReviewStarted #22 待选定供应商（S15）：target_roles=["senior_admin"]（GC18 ②），
// 必携 order_id（EV1 状态推进映射）与 quote_count / top3（两种报价数量分支都发布，S13）。
func appendSourcingReviewStarted(ctx context.Context, tx *sql.Tx, sr *model.SourcingRequest, quoteCount int, top3 []model.RankedBid) error {
	_, err := appendOutbox(ctx, tx, sr.ID, eventSourcingReviewStarted, func(eventID string) any {
		return reviewStartedPayload{
			EventID: eventID, SourcingID: sr.ID, OrderID: sr.OrderID,
			QuoteCount: quoteCount, Top3: top3, TargetRoles: []string{jwtx.RoleSeniorAdmin},
		}
	})
	return err
}

// supplierSelectedInput #10 事件装配入参：选定结果同源字段收敛为结构体，
// 避免长位置参数列表错序。
type supplierSelectedInput struct {
	sr            *model.SourcingRequest
	supplierID    string
	leadDays      *int
	targetUserIDs []string
}

// appendSourcingSupplierSelected #10 供应商已选定（S16）：必携 order_id（EV2 映射）与
// selected_at / quote_lead_days（manual 无报价为 NULL）；接收人 = 中标者 + 邀约全集 − 中标者
// + 非空绑定销售（GC18 ① / N18；未中标集合口径 S16）。
func appendSourcingSupplierSelected(ctx context.Context, tx *sql.Tx, in supplierSelectedInput) error {
	selectedAt := ""
	if in.sr.SelectedAt != nil {
		selectedAt = in.sr.SelectedAt.UTC().Format(timeRFC3339Milli)
	}
	_, err := appendOutbox(ctx, tx, in.sr.ID, eventSourcingSupplierSelected, func(eventID string) any {
		return supplierSelectedPayload{
			EventID: eventID, SourcingID: in.sr.ID, OrderID: in.sr.OrderID,
			SupplierID: in.supplierID, SelectedAt: selectedAt,
			QuoteLeadDays: in.leadDays, TargetUserIDs: in.targetUserIDs,
		}
	})
	return err
}

// appendSourcingCancelled #33 竞价中止（S17）：OPEN/UNDER_REVIEW 段 = 全部报价者去重；
// SUPPLIER_SELECTED 段 = 中标方；两段均不含绑定销售。
func appendSourcingCancelled(ctx context.Context, tx *sql.Tx, sourcingID string, targetUserIDs []string) error {
	_, err := appendOutbox(ctx, tx, sourcingID, eventSourcingCancelled, func(eventID string) any {
		return notifyPayload{EventID: eventID, SourcingID: sourcingID, TargetUserIDs: targetUserIDs}
	})
	return err
}
