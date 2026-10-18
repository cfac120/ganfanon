package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/google/uuid"
)

// 表内 PascalCase 事件类型（event_type 列，§12.3 双轨制）。
// 非导出：消费方全在 service 包内（各子域 Append 调用点）；跨包装配只用 EventTypeMap。
const (
	eventUserNameChanged               = "UserNameChanged"
	eventSupplierTagChanged            = "SupplierTagChanged"
	eventSupplierRegistrationSubmitted = "SupplierRegistrationSubmitted"
	eventSupplierReviewCompleted       = "SupplierReviewCompleted"
)

// Kafka dot.case 事件类型（对外线上格式，§12.3）。
const (
	kafkaEventUserNameChanged               = "user.name.changed"
	kafkaEventSupplierTagChanged            = "user.supplier_tag.changed"
	kafkaEventSupplierRegistrationSubmitted = "user.supplier_registration.submitted"
	kafkaEventSupplierReviewCompleted       = "user.supplier_review.completed"
)

// EventTypeMap PascalCase → dot.case 双轨制映射表。
// 装配层传入 NewDefaultSerializer("user-events", EventTypeMap)；
// 同时是 Worker 指标标签的 dot.case 映射源（types.go EventTypeMapper.MapEventType）。
var EventTypeMap = map[string]string{
	eventUserNameChanged:               kafkaEventUserNameChanged,
	eventSupplierTagChanged:            kafkaEventSupplierTagChanged,
	eventSupplierRegistrationSubmitted: kafkaEventSupplierRegistrationSubmitted,
	eventSupplierReviewCompleted:       kafkaEventSupplierReviewCompleted,
}

// userNameChangedPayload U12 姓名变更事件负载（GC18：携带最新字段值，消费方不回查；
// 事件为审计账——订单冗余名称列为下单时一次性快照，order-svc 不消费本事件，
// ganfanon.md S4/S5 快照口径）。
type userNameChangedPayload struct {
	EventID string `json:"event_id"`
	UserID  string `json:"user_id"`
	NewName string `json:"new_name"`
}

// appendUserNameChanged 同事务写入 U12 姓名变更事件（outbox 表，
// event_type=UserNameChanged，Kafka 侧映射为 user.name.changed）。
//
// 纯写入：不持有事务、不做业务判断、不查 DB；由调用方（customer.go 本人改名 /
// staff.go 员工编辑）在姓名落库后同事务调用（"谁持有事务谁 Append"约定）。
// event_id 预生成并同值写入 record.ID 与 payload 顶层（§2.2 全项目唯一口径：
// event_id = outbox 行 id，消费端 processed_events / N32 inbox 幂等键取值源）。
func appendUserNameChanged(ctx context.Context, tx *sql.Tx, userID, newName string) error {
	eventID := uuid.NewString()
	payload, err := json.Marshal(userNameChangedPayload{EventID: eventID, UserID: userID, NewName: newName})
	if err != nil {
		return fmt.Errorf("events: marshal %s payload: %w", eventUserNameChanged, err)
	}
	return outbox.InsertRecord(ctx, tx, "outbox", &outbox.OutboxRecord{
		ID:          eventID,
		AggregateID: userID,
		EventType:   eventUserNameChanged,
		Payload:     payload,
	})
}

// supplierRegistrationSubmittedPayload #31 事件负载（GC18：携带最新字段值，消费方不回查）。
type supplierRegistrationSubmittedPayload struct {
	EventID       string   `json:"event_id"`
	SupplierID    string   `json:"supplier_id"`
	Email         string   `json:"email"`
	Name          string   `json:"name"`
	TargetUserIDs []string `json:"target_user_ids"`
}

// appendSupplierRegistrationSubmitted 同事务写入 #31 供应商注册待审核事件
// （outbox 表，event_type=SupplierRegistrationSubmitted，Kafka 侧映射为
// user.supplier_registration.submitted）。
//
// 非导出：消费方全在 service 包内（"谁持有事务谁 Append"约定）。
// targetUserIDs 由调用方（register.go）在事务外经 store.GetUserIDsByRoles 解析后传入
// （N18 发布方解析口径）；本函数为纯写入，不持有事务、不做业务判断、不查 DB。
// event_id 预生成并同值写入 record.ID 与 payload 顶层（§2.2 口径）。
func appendSupplierRegistrationSubmitted(ctx context.Context, tx *sql.Tx, supplierID, email, name string, targetUserIDs ...string) error {
	eventID := uuid.NewString()
	payload, err := json.Marshal(supplierRegistrationSubmittedPayload{
		EventID:       eventID,
		SupplierID:    supplierID,
		Email:         email,
		Name:          name,
		TargetUserIDs: targetUserIDs,
	})
	if err != nil {
		return fmt.Errorf("events: marshal %s payload: %w", eventSupplierRegistrationSubmitted, err)
	}
	return outbox.InsertRecord(ctx, tx, "outbox", &outbox.OutboxRecord{
		ID:          eventID,
		AggregateID: supplierID,
		EventType:   eventSupplierRegistrationSubmitted,
		Payload:     payload,
	})
}

// supplierTagChangedPayload #15 事件负载（GC18：变更后全量标签，sourcing-svc 直接覆盖本地副本）。
type supplierTagChangedPayload struct {
	EventID    string                    `json:"event_id"`
	SupplierID string                    `json:"supplier_id"`
	Tags       []supplierTagChangedEntry `json:"tags"`
	ChangedAt  time.Time                 `json:"changed_at"`
}

// supplierTagChangedEntry 标签项（仅品类 + 质量等级，sourcing-svc 副本表列口径）。
type supplierTagChangedEntry struct {
	Category        string `json:"category"`
	QualityStandard int    `json:"quality_standard"`
}

// supplierReviewCompletedPayload #32 事件负载（通知矩阵：target_user_ids 路由推送）。
type supplierReviewCompletedPayload struct {
	EventID       string   `json:"event_id"`
	SupplierID    string   `json:"supplier_id"`
	Result        string   `json:"result"` // approved | rejected
	TargetUserIDs []string `json:"target_user_ids"`
}

// appendSupplierTagChanged 同事务写入 #15 供应商能力标签变更事件
// （outbox 表，event_type=SupplierTagChanged，Kafka 侧映射为 user.supplier_tag.changed）。
//
// tags 为变更后全量标签，由调用方（supplier.go）在事务内经 store.GetSupplierTagsTx
// 读取后传入（事务外读会因 REPEATABLE READ 看不到未提交变更）；本函数为纯写入，
// 不持有事务、不做业务判断、不查 DB。
func appendSupplierTagChanged(ctx context.Context, tx *sql.Tx, supplierID string, tags []model.SupplierTag) error {
	entries := make([]supplierTagChangedEntry, len(tags))
	for i, tag := range tags {
		entries[i] = supplierTagChangedEntry{Category: tag.Category, QualityStandard: tag.QualityStandard}
	}
	eventID := uuid.NewString()
	payload, err := json.Marshal(supplierTagChangedPayload{
		EventID:    eventID,
		SupplierID: supplierID,
		Tags:       entries,
		ChangedAt:  time.Now(),
	})
	if err != nil {
		return fmt.Errorf("events: marshal %s payload: %w", eventSupplierTagChanged, err)
	}
	return outbox.InsertRecord(ctx, tx, "outbox", &outbox.OutboxRecord{
		ID:          eventID,
		AggregateID: supplierID,
		EventType:   eventSupplierTagChanged,
		Payload:     payload,
	})
}

// appendSupplierReviewCompleted 同事务写入 #32 供应商审核结果事件
// （outbox 表，event_type=SupplierReviewCompleted，Kafka 侧映射为
// user.supplier_review.completed）。
//
// targetUserIDs=［供应商本人］，由调用方（supplier.go）在事务外经 store.GetUserByID
// 取得后传入（N18 发布方解析口径）；本函数为纯写入，不持有事务、不做业务判断、不查 DB。
func appendSupplierReviewCompleted(ctx context.Context, tx *sql.Tx, supplierID, result string, targetUserIDs ...string) error {
	eventID := uuid.NewString()
	payload, err := json.Marshal(supplierReviewCompletedPayload{
		EventID:       eventID,
		SupplierID:    supplierID,
		Result:        result,
		TargetUserIDs: targetUserIDs,
	})
	if err != nil {
		return fmt.Errorf("events: marshal %s payload: %w", eventSupplierReviewCompleted, err)
	}
	return outbox.InsertRecord(ctx, tx, "outbox", &outbox.OutboxRecord{
		ID:          eventID,
		AggregateID: supplierID,
		EventType:   eventSupplierReviewCompleted,
		Payload:     payload,
	})
}
