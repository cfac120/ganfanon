package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/google/uuid"
)

// 表内 PascalCase 事件类型（event_type 列，§12.3 双轨制）。
// 非导出：消费方全在 service 包内（各子域 Append 调用点）；跨包装配只用 EventTypeMap。
const (
	eventUserNameChanged               = "UserNameChanged"
	eventSupplierTagChanged            = "UserSupplierTagChanged"
	eventSupplierChanged               = "UserSupplierChanged"
	eventSupplierRegistrationSubmitted = "UserSupplierRegistrationSubmitted"
	eventSupplierReviewCompleted       = "UserSupplierReviewCompleted"
)

// Kafka dot.case 事件类型（对外线上格式，§12.3 映射全清单的 user-svc 5 事件）。
const (
	kafkaEventUserNameChanged               = "user.name.changed"
	kafkaEventSupplierTagChanged            = "user.supplier_tag.changed"
	kafkaEventSupplierChanged               = "user.supplier.changed"
	kafkaEventSupplierRegistrationSubmitted = "user.supplier_registration.submitted"
	kafkaEventSupplierReviewCompleted       = "user.supplier_review.completed"
)

// EventTypeMap PascalCase → dot.case 双轨制映射表。
// 装配层传入 NewDefaultSerializer（topic 取 KAFKA_TOPIC_USER 注入值，GC19 禁止字面量）；
// 同时是 Worker 指标标签的 dot.case 映射源（types.go EventTypeMapper.MapEventType）。
var EventTypeMap = map[string]string{
	eventUserNameChanged:               kafkaEventUserNameChanged,
	eventSupplierTagChanged:            kafkaEventSupplierTagChanged,
	eventSupplierChanged:               kafkaEventSupplierChanged,
	eventSupplierRegistrationSubmitted: kafkaEventSupplierRegistrationSubmitted,
	eventSupplierReviewCompleted:       kafkaEventSupplierReviewCompleted,
}

// userNameChangedPayload U12 姓名变更事件负载（GC18：携带最新字段值，消费方不回查；
// 事件为审计账——订单冗余名称列为下单时一次性快照，order-svc 不消费本事件）。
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

// supplierRegistrationSubmittedPayload #31 事件负载（§2.2：{supplier_id, email, name, target_user_ids}）。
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

// supplierTagChangedPayload U15 事件负载（本条为载荷权威源）：
// {supplier_id, category, quality_standard}——单行增量、一事件一行；
// quality_standard 为 0-5 枚举值（upsert），删除该品类标签时携 nil（JSON null），
// 消费端据此删除副本行（S5）。不携 full_snapshot、不携 tags[]。
type supplierTagChangedPayload struct {
	EventID         string `json:"event_id"`
	SupplierID      string `json:"supplier_id"`
	Category        string `json:"category"`
	QualityStandard *int   `json:"quality_standard"`
}

// appendSupplierTagChanged 同事务写入 U15 能力标签增量变更事件
// （outbox 表，event_type=SupplierTagChanged，Kafka 侧映射为 user.supplier_tag.changed）。
// qualityStandard 非 nil = upsert 该 (supplier_id, category) 行为该等级；nil = 删除该行。
func appendSupplierTagChanged(ctx context.Context, tx *sql.Tx, supplierID, category string, qualityStandard *int) error {
	eventID := uuid.NewString()
	payload, err := json.Marshal(supplierTagChangedPayload{
		EventID:         eventID,
		SupplierID:      supplierID,
		Category:        category,
		QualityStandard: qualityStandard,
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

// supplierChangedEntry supplier.changed 载荷内的标签项（冗余信息，消费端仅当
// full_snapshot=true 时用于替换该供应商全部标签，不影响其他供应商，S22）。
type supplierChangedEntry struct {
	Category        string `json:"category"`
	QualityStandard int    `json:"quality_standard"`
}

// supplierChangedPayload U22 事件负载（方案 SE9）：{supplier_id, name, status, tags[], full_snapshot}
// → sourcing-svc 逐供应商同步；full_snapshot 仅替换当前供应商全部标签。
type supplierChangedPayload struct {
	EventID      string                 `json:"event_id"`
	SupplierID   string                 `json:"supplier_id"`
	Name         string                 `json:"name"`
	Status       string                 `json:"status"`
	Tags         []supplierChangedEntry `json:"tags"`
	FullSnapshot bool                   `json:"full_snapshot"`
}

// appendSupplierChanged 同事务写入 U22 供应商主数据同步事件（outbox 表，
// event_type=UserSupplierChanged，Kafka 侧映射为 user.supplier.changed）。
//
// 触发时机（U22）：审核通过（approve）/ 编辑 / 禁用启用 / 每日全量快照
// （fullSnapshot=true，含无标签供应商）；仅 pending_review 不发布。
// 纯写入：tags 由调用方在事务内读取后传入（快照一致性）；本函数不查 DB。
func appendSupplierChanged(ctx context.Context, tx *sql.Tx, supplierID, name, status string, tags []model.SupplierTag, fullSnapshot bool) error {
	entries := make([]supplierChangedEntry, len(tags))
	for i, t := range tags {
		entries[i] = supplierChangedEntry{Category: t.Category, QualityStandard: t.QualityStandard}
	}
	eventID := uuid.NewString()
	payload, err := json.Marshal(supplierChangedPayload{
		EventID:      eventID,
		SupplierID:   supplierID,
		Name:         name,
		Status:       status,
		Tags:         entries,
		FullSnapshot: fullSnapshot,
	})
	if err != nil {
		return fmt.Errorf("events: marshal %s payload: %w", eventSupplierChanged, err)
	}
	return outbox.InsertRecord(ctx, tx, "outbox", &outbox.OutboxRecord{
		ID:          eventID,
		AggregateID: supplierID,
		EventType:   eventSupplierChanged,
		Payload:     payload,
	})
}

// supplierReviewCompletedPayload #32 事件负载（§2.2：{supplier_id, result, target_user_ids}）。
type supplierReviewCompletedPayload struct {
	EventID       string   `json:"event_id"`
	SupplierID    string   `json:"supplier_id"`
	Result        string   `json:"result"` // approved | rejected
	TargetUserIDs []string `json:"target_user_ids"`
}

// appendSupplierReviewCompleted 同事务写入 #32 供应商审核结果事件
// （outbox 表，event_type=SupplierReviewCompleted，Kafka 侧映射为
// user.supplier_review.completed）。
//
// targetUserIDs=［供应商本人］，由调用方（supplier.go）在事务外经 requireSupplier
// 解析后传入（N18 发布方解析口径）；本函数为纯写入。
// U20 恢复路径（disabled → active 经 /status 启用）同发本事件（result=approved）。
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
