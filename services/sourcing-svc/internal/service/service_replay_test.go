package service

import (
	"encoding/json"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
)

// TestReplayDeadLetter_Publish — 发布侧重放：先查 publish；以 original_id 重插 outbox
// （不绕过 Outbox 直发）；撞原 outbox.id 唯一键（首次重放待投递 / 已投递保留期）→ 幂等成功、
// 不新增行、不再发事件；重复重放同结果（OR20 ④）。
func TestReplayDeadLetter_Publish(t *testing.T) {
	payload := json.RawMessage(`{"event_id":"evt-1","sourcing_id":"s1","target_user_ids":["u1"]}`)
	item := &model.DeadLetterItem{
		ID: "dl-1", Source: model.SourcePublish, EventID: "evt-1",
		EventType: "SourcingPublished", AggregateID: "s1", Payload: payload, CreatedAt: testNow,
	}

	t.Run("重插成功 → {replayed:true,id,publish}", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{pubDead: item}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		mock.ExpectExec(`(?s)INSERT INTO outbox .*NOW\(3\)`).
			WithArgs("evt-1", "s1", "SourcingPublished", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		got, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-1")
		require.NoError(t, err)
		require.True(t, got.Replayed)
		require.Equal(t, "dl-1", got.ID)
		require.Equal(t, model.SourcePublish, got.Source)
		require.NoError(t, mock.ExpectationsWereMet(), "重插必须复用原 event_id 与 aggregate_id")
	})

	t.Run("撞原 outbox.id 唯一键 → 幂等成功", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{pubDead: item}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		mock.ExpectExec("INSERT INTO outbox").
			WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'evt-1' for key 'PRIMARY'"})

		got, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-1")
		require.NoError(t, err, "撞唯一键 = 幂等成功，不得报错")
		require.True(t, got.Replayed)
		require.Equal(t, model.SourcePublish, got.Source)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("重复重放同结果", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{pubDead: item}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		// 每次重放都尝试重插、撞原 id 唯一键 → 幂等成功（各次独立执行）。
		mock.ExpectExec("INSERT INTO outbox").
			WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'evt-1' for key 'PRIMARY'"})
		mock.ExpectExec("INSERT INTO outbox").
			WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'evt-1' for key 'PRIMARY'"})
		got1, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-1")
		require.NoError(t, err)

		got2, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-1")
		require.NoError(t, err)
		require.Equal(t, got1, got2)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// TestReplayDeadLetter_Consume — 消费侧重放：发布侧未命中后查消费侧；按 event_type 重跑
// handler；ClaimProcessed=false → 幂等成功、不重复业务副作用；未知 event_type → 报错。
func TestReplayDeadLetter_Consume(t *testing.T) {
	payload := json.RawMessage(`{"event_id":"evt-c1","order_id":"o1"}`)
	item := &model.DeadLetterItem{
		ID: "dl-2", Source: model.SourceConsume, EventID: "evt-c1",
		EventType: "order.cancelled", Topic: "order-events", ConsumerGroup: "sourcing-svc-order",
		Payload: payload,
	}

	t.Run("ClaimProcessed=false → 幂等成功、无业务副作用", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{conDead: item}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": false}}
		svc, _, _ := newTestService(t, ms, claim, testNow)

		got, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-2")
		require.NoError(t, err)
		require.True(t, got.Replayed)
		require.Equal(t, model.SourceConsume, got.Source)
		require.Empty(t, ms.callOrder, "重复认领不得重跑业务副作用")
	})

	t.Run("首次认领（true）→ 正常重跑业务", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{conDead: item}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": true}}
		svc, _, _ := newTestService(t, ms, claim, testNow)

		got, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-2")
		require.NoError(t, err)
		require.True(t, got.Replayed)
		require.Equal(t, []string{"tombstone:o1"}, ms.callOrder, "业务副作用按原 handler 重跑")
	})

	t.Run("未知 event_type → 报错", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		bad := *item
		bad.EventType = "unknown.event"
		ms := &mockStore{conDead: &bad}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-2")
		require.Error(t, err)
	})

	t.Run("两表均未命中 → 404", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-404")
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
}
