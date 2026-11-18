package service

import (
	"encoding/json"
	"testing"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/stretchr/testify/require"
)

// TestEventTypeMap_Serialization — 五类事件的 dot.case / key / payload 契约（组件⑤骨架 1）：
// EventTypeMap 恰五条精确映射（漏配不得被 fallback 掩盖——fallback 会产出 PascalCase
// header，本测试以 dot.case 断言拦下）；key=sourcing_id；payload 顶层 event_id 与
// Outbox ID 一致（§2.2 唯一口径：event_id = outbox 行 id）。
func TestEventTypeMap_Serialization(t *testing.T) {
	cases := []struct {
		pascal string
		dot    string
		build  func(eventID string) (string, json.RawMessage)
	}{
		{
			pascal: eventSourcingPublished, dot: kafkaSourcingPublished,
			build: func(eventID string) (string, json.RawMessage) {
				raw, err := json.Marshal(notifyPayload{EventID: eventID, SourcingID: "s1", TargetUserIDs: []string{"u1"}})
				require.NoError(t, err)
				return "s1", raw
			},
		},
		{
			pascal: eventSourcingQuoteDeadline, dot: kafkaSourcingQuoteDeadline,
			build: func(eventID string) (string, json.RawMessage) {
				raw, err := json.Marshal(notifyPayload{EventID: eventID, SourcingID: "s1", TargetUserIDs: []string{"u1"}})
				require.NoError(t, err)
				return "s1", raw
			},
		},
		{
			pascal: eventSourcingReviewStarted, dot: kafkaSourcingReviewStarted,
			build: func(eventID string) (string, json.RawMessage) {
				raw, err := json.Marshal(reviewStartedPayload{
					EventID: eventID, SourcingID: "s1", OrderID: "o1", QuoteCount: 3,
					Top3:        []model.RankedBid{{SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10, Score: 1}},
					TargetRoles: []string{"senior_admin"},
				})
				require.NoError(t, err)
				return "s1", raw
			},
		},
		{
			pascal: eventSourcingSupplierSelected, dot: kafkaSourcingSupplierSelected,
			build: func(eventID string) (string, json.RawMessage) {
				ld := 10
				raw, err := json.Marshal(supplierSelectedPayload{
					EventID: eventID, SourcingID: "s1", OrderID: "o1", SupplierID: "u1",
					SelectedAt: "2026-11-16T03:00:00.000Z", QuoteLeadDays: &ld,
					TargetUserIDs: []string{"u1", "u2", "sales-1"},
				})
				require.NoError(t, err)
				return "s1", raw
			},
		},
		{
			pascal: eventSourcingCancelled, dot: kafkaSourcingCancelled,
			build: func(eventID string) (string, json.RawMessage) {
				raw, err := json.Marshal(notifyPayload{EventID: eventID, SourcingID: "s1", TargetUserIDs: []string{"u1", "u2"}})
				require.NoError(t, err)
				return "s1", raw
			},
		},
	}

	require.Len(t, EventTypeMap, 5, "恰五条精确映射")
	ser := outbox.NewDefaultSerializer("sourcing-events", EventTypeMap)

	for _, tc := range cases {
		t.Run(tc.dot, func(t *testing.T) {
			aggregateID, payload := tc.build("evt-1")
			msg, err := ser.Serialize(&outbox.OutboxRecord{
				ID: "evt-1", AggregateID: aggregateID, EventType: tc.pascal, Payload: payload,
			})
			require.NoError(t, err)
			key, err := msg.Key.Encode()
			require.NoError(t, err)
			require.Equal(t, aggregateID, string(key), "key = sourcing_id 分区键")
			var gotType string
			for _, h := range msg.Headers {
				if string(h.Key) == "event_type" {
					gotType = string(h.Value)
				}
			}
			require.Equal(t, tc.dot, gotType, "header 必须为 dot.case（漏配 fallback 会产出 PascalCase）")

			var meta map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(payload, &meta))
			var eventID string
			require.NoError(t, json.Unmarshal(meta["event_id"], &eventID))
			require.Equal(t, "evt-1", eventID, "payload 顶层 event_id = outbox 行 id")
		})
	}
}
