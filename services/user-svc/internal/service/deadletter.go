package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// auditActionOpsReplay 死信人工重放审计 action（L18 user-svc 组）。
const auditActionOpsReplay = "ops_replay"

// DeadLetterService OR20 ④「待人工处理」死信列表 + 人工重放（user-svc 为纯发布方，
// 仅覆盖发布侧 outbox_dead_letter，无 Kafka 消费 / consumer_dead_letter，U1 / §9.3 补充）。
type DeadLetterService struct {
	store  store.Store
	withTx TxFunc
	// topic 展示用发布 topic（OR20 ④ 死信行字段：发布侧为该事件的发布 topic；
	// KAFKA_TOPIC_USER 注入值，禁止硬编码字面量，GC19）。
	topic string
}

func NewDeadLetterService(store store.Store, withTx TxFunc, topic string) *DeadLetterService {
	return &DeadLetterService{store: store, withTx: withTx, topic: topic}
}

// DeadLetterItem 死信列表行（OR20 ④ 归一字段清单——本服务恒为发布侧：
// source=publish、consumer_group 空串、replayable=true、created_at=original_created_at）。
type DeadLetterItem struct {
	ID               string          `json:"id"`
	Source           string          `json:"source"`
	EventID          string          `json:"event_id"` // 发布侧 = original_id（OR20 ④）
	EventType        string          `json:"event_type"`
	Topic            string          `json:"topic"`
	ConsumerGroup    string          `json:"consumer_group"`
	Payload          json.RawMessage `json:"payload"`
	ErrorMessage     string          `json:"error_message"`
	DeliveryAttempts int             `json:"delivery_attempts"`
	TraceContext     json.RawMessage `json:"trace_context"`
	CreatedAt        time.Time       `json:"created_at"`
	MovedAt          time.Time       `json:"moved_at"`
	Replayable       bool            `json:"replayable"`
}

// DeadLetterListResponse 死信分页列表响应（GC23）。
type DeadLetterListResponse struct {
	Items    []DeadLetterItem `json:"items"`
	Total    int64            `json:"total"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
}

// List 分页查询死信（OR20 ④：列表端点分页遵守 GC23，按 moved_at 倒序）。
func (s *DeadLetterService) List(ctx context.Context, page, pageSize int) (*DeadLetterListResponse, error) {
	pageNorm, pageSizeNorm, err := normalizeListPaging(page, pageSize)
	if err != nil {
		return nil, err
	}
	rows, total, err := s.store.ListDeadLetters(ctx, pageNorm, pageSizeNorm)
	if err != nil {
		return nil, fmt.Errorf("deadletter: list: %w", err)
	}
	items := make([]DeadLetterItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, s.itemFromRow(r))
	}
	return &DeadLetterListResponse{Items: items, Total: total, Page: pageNorm, PageSize: pageSizeNorm}, nil
}

// Replay 人工重放（OR20 ④ 权威口径）：发布侧以原 original_id 作为 outbox.id 重新
// 插入本服务 outbox 表、由 Outbox Worker 正常投递（不得绕过 Outbox 直发 Kafka）；
// outbox_dead_letter 行保留不删（OB9）；复用原 event_id（= original_id）保证幂等。
// 审计 action=ops_replay result=success。
func (s *DeadLetterService) Replay(ctx context.Context, id, operatorID string) error {
	l := logger.LFromContext(ctx)
	row, err := s.store.GetDeadLetter(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrDeadLetterNotFound) {
			return apperr.ErrNotFound.WithMessage("dead letter not found")
		}
		return fmt.Errorf("deadletter: replay: get: %w", err)
	}

	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		return outbox.InsertRecord(ctx, tx, "outbox", &outbox.OutboxRecord{
			ID:           row.OriginalID, // 复用原 event_id（= original_id，OR20 ④）
			AggregateID:  row.AggregateID,
			EventType:    row.EventType,
			Payload:      row.Payload,
			TraceContext: row.TraceContext,
		})
	}); err != nil {
		// 原 outbox 行已存在（首次重放待投递 / 已投递但保留期内）即幂等命中：
		// 原 ID 就是唯一幂等键，重复重放返回成功，不新增行、不再发事件。
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			logger.AuditWithFields(l, operatorID, auditActionOpsReplay, "dead_letter:"+id, "success",
				zap.String("operator_id", operatorID), zap.String("event_id", row.OriginalID))
			return nil
		}
		l.Error("deadletter: replay insert failed",
			zap.String("id", id), zap.String("original_id", row.OriginalID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to replay dead letter, please try again later")
	}

	logger.AuditWithFields(l, operatorID, auditActionOpsReplay, "dead_letter:"+id, "success",
		zap.String("operator_id", operatorID), zap.String("event_id", row.OriginalID))
	return nil
}

func (s *DeadLetterService) itemFromRow(r store.DeadLetterRow) DeadLetterItem {
	return DeadLetterItem{
		ID:               r.ID,
		Source:           "publish",
		EventID:          r.OriginalID,
		EventType:        r.EventType,
		Topic:            s.topic,
		ConsumerGroup:    "",
		Payload:          r.Payload,
		ErrorMessage:     r.ErrorMessage,
		DeliveryAttempts: r.DeliveryAttempts,
		TraceContext:     r.TraceContext,
		CreatedAt:        r.OriginalCreatedAt,
		MovedAt:          r.MovedAt,
		Replayable:       true,
	}
}
