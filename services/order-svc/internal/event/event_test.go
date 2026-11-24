package event

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEventTypeMap — OB4：恰 11 项精确映射，无漏配（fallback 不得掩盖）。
func TestEventTypeMap(t *testing.T) {
	want := map[string]string{
		"OrderConfirmed":         "order.confirmed",
		"OrderCompleted":         "order.completed",
		"OrderCancelled":         "order.cancelled",
		"OrderCancelledNotified": "order.cancelled.notified",
		"OrderQcRecorded":        "order.qc.recorded",
		"OrderDepositPaid":       "order.deposit.paid",
		"ContractSigned":         "contract.signed",
		"OrderProductionStarted": "order.production.started",
		"OrderProgressUpdated":   "order.progress.updated",
		"OrderBlGenerated":       "order.bl.generated",
		"OrderShipped":           "order.shipped",
	}
	require.Len(t, EventTypeMap, 11)
	for k, v := range want {
		assert.Equal(t, v, EventTypeMap[k], "mapping %s", k)
	}
	// 序列化逐项断言 dot.case（DefaultSerializer 经 map 转换，漏配会 fallback 原值）。
	s := outbox.NewDefaultSerializer("order-events", EventTypeMap)
	for pascal, dot := range want {
		msg, err := s.Serialize(&outbox.OutboxRecord{
			ID: "id-" + pascal, AggregateID: "o1", EventType: pascal,
			Payload: json.RawMessage(`{"event_id":"id-` + pascal + `","order_id":"o1"}`),
		})
		require.NoError(t, err)
		assert.Equal(t, "order-events", msg.Topic)
		key, err := msg.Key.Encode()
		require.NoError(t, err)
		assert.Equal(t, "o1", string(key), "分区键 = order_id")
		var et string
		for _, h := range msg.Headers {
			if string(h.Key) == "event_type" {
				et = string(h.Value)
			}
		}
		assert.Equal(t, dot, et, "event_type header for %s", pascal)
	}
}

// TestInsertTx_EventID — GC18 / §2.2：OutboxRecord.ID == payload 顶层 event_id
// （预生成 UUID 同值注入），AggregateID = order_id，event_type = PascalCase。
func TestInsertTx_EventID(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)

	var gotID, gotAggregate, gotType string
	var gotPayload []byte
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(capture{&gotID}, capture{&gotAggregate}, capture{&gotType}, captureBytes{&gotPayload}, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	require.NoError(t, InsertTx(context.Background(), tx, "o1", TypeOrderShipped, map[string]any{"order_id": "o1"}))
	require.NoError(t, mock.ExpectationsWereMet())
	assert.Equal(t, "o1", gotAggregate)
	assert.Equal(t, TypeOrderShipped, gotType)
	_, err = uuid.Parse(gotID)
	require.NoError(t, err, "ID 为应用层 UUID")
	var p map[string]any
	require.NoError(t, json.Unmarshal(gotPayload, &p))
	assert.Equal(t, gotID, p["event_id"], "OutboxRecord.ID == payload.event_id")
	assert.Equal(t, "o1", p["order_id"])
}

// TestInsertTx_SingleMarshalDTO — GR103：结构体 DTO 预置 EventID 单次序列化，
// event_id 与 OutboxRecord.ID 同值且其余字段保留。
func TestInsertTx_SingleMarshalDTO(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)

	var gotID string
	var gotPayload []byte
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(capture{&gotID}, sqlmock.AnyArg(), sqlmock.AnyArg(), captureBytes{&gotPayload}, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	ev := &model.OrderShippedEvent{OrderID: "o1", TargetUserIDs: []string{"u1"}}
	require.NoError(t, InsertTx(context.Background(), tx, "o1", TypeOrderShipped, ev))
	require.NoError(t, mock.ExpectationsWereMet())
	assert.Equal(t, gotID, ev.EventID, "DTO EventID 预置为 outbox id")
	var p map[string]any
	require.NoError(t, json.Unmarshal(gotPayload, &p))
	assert.Equal(t, gotID, p["event_id"], "OutboxRecord.ID == payload.event_id")
	assert.Equal(t, "o1", p["order_id"])
	assert.Equal(t, []any{"u1"}, p["target_user_ids"])
}

type nullPayload struct{}

func (nullPayload) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

func TestMarshalPayloadWithEventIDRejectsNull(t *testing.T) {
	var typedNil *model.OrderShippedEvent
	for name, payload := range map[string]any{
		"nil":         nil,
		"typed nil":   typedNil,
		"nil map":     map[string]any(nil),
		"custom null": nullPayload{},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := marshalPayloadWithEventID(payload, "evt-1")
			require.ErrorContains(t, err, "payload must be a non-nil JSON object")
			assert.Nil(t, raw)
		})
	}
}

// capture / captureBytes sqlmock 参数捕获匹配器。
type capture struct{ dst *string }

func (c capture) Match(v driver.Value) bool {
	if s, ok := v.(string); ok {
		*c.dst = s
	}
	return true
}

type captureBytes struct{ dst *[]byte }

func (c captureBytes) Match(v driver.Value) bool {
	if b, ok := v.([]byte); ok {
		*c.dst = b
	}
	return true
}
