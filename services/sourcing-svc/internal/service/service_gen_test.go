package service

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/store"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 11, 16, 3, 0, 0, 0, time.UTC)

// TestHandleOrderConfirmed_InvalidPayload — 非法 payload 按 OB7 重试/死信（不落库、不静默取零，S2）。
func TestHandleOrderConfirmed_InvalidPayload(t *testing.T) {
	cases := []struct {
		name string
		ev   model.OrderConfirmedEvent
	}{
		{name: "order_id 空", ev: func() model.OrderConfirmedEvent {
			e := confirmedEvent("", 1)
			e.OrderID = ""
			return e
		}()},
		{name: "categories 缺失", ev: func() model.OrderConfirmedEvent {
			e := confirmedEvent("o1", 1)
			e.Categories = nil
			return e
		}()},
		{name: "items 缺失", ev: func() model.OrderConfirmedEvent {
			e := confirmedEvent("o1", 1)
			e.Items = nil
			return e
		}()},
		{name: "明细缺 qty", ev: func() model.OrderConfirmedEvent {
			e := confirmedEvent("o1", 1)
			e.Items = []model.ConfirmedItem{{ProductName: "杯子", Spec: "350ml"}}
			return e
		}()},
		{name: "明细缺 product_name", ev: func() model.OrderConfirmedEvent {
			e := confirmedEvent("o1", 1)
			e.Items = []model.ConfirmedItem{{Spec: "350ml", Qty: intPtr(1)}}
			return e
		}()},
		{name: "quality_standard 缺失", ev: func() model.OrderConfirmedEvent {
			e := confirmedEvent("o1", 1)
			e.QualityStandard = nil
			return e
		}()},
		{name: "quality_standard 越界(6)", ev: func() model.OrderConfirmedEvent {
			e := confirmedEvent("o1", 6)
			return e
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			ms := &mockStore{}
			claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
			svc, mock, tx := newTestService(t, ms, claim, testNow)

			err := svc.HandleOrderConfirmed(t.Context(), tx, tc.ev)
			require.Error(t, err, "非法事件必须报错进入 OB7 重试/死信")
			require.Nil(t, ms.insertedSourcing, "非法事件不得落库")
			require.Nil(t, ms.invitationSuppliers, "非法事件不得写邀约")
			require.NoError(t, mock.ExpectationsWereMet(), "非法事件不得写 Outbox（未登记 exec 即失败）")
		})
	}
}

// TestHandleOrderConfirmed_Tombstone — 墓碑命中幂等空操作：不建单、不写邀约、不发 #7（S2）。
func TestHandleOrderConfirmed_Tombstone(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	ms := &mockStore{hasCancelled: true}
	claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
	svc, mock, tx := newTestService(t, ms, claim, testNow)

	err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1))
	require.NoError(t, err)
	require.Nil(t, ms.insertedSourcing)
	require.Nil(t, ms.invitationSuppliers)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestHandleOrderConfirmed_EmptyInvitation — 空邀约：寻源单照常落 OPEN、不写邀约行、不发 #7、WARN（S2）。
func TestHandleOrderConfirmed_EmptyInvitation(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	ms := &mockStore{caps: []model.SupplierCapability{}}
	claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
	svc, mock, tx := newTestService(t, ms, claim, testNow)

	err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1))
	require.NoError(t, err)
	require.NotNil(t, ms.insertedSourcing, "空邀约仍建单")
	require.Equal(t, model.StatusOpen, ms.insertedSourcing.Status)
	require.Empty(t, ms.invitationSuppliers, "空邀约不写行")
	require.NoError(t, mock.ExpectationsWereMet(), "空邀约不发 #7")
	require.NotZero(t, recorded.FilterMessageSnippet("empty invitation").Len(), "空邀约须 WARN")
}

// TestHandleOrderConfirmed_Generated — 正常生成：单行 + 邀约快照 + #7（接收人 = 邀约全集；
// Outbox ID=payload.event_id、AggregateID=sourcing_id、PascalCase 事件名，S2–S4）。
func TestHandleOrderConfirmed_Generated(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	ms := &mockStore{caps: []model.SupplierCapability{
		{SupplierID: "u1", Tags: []model.SupplierTag{{Category: model.MaterialPorcelain, QualityStandard: 2}}},
		{SupplierID: "u2", Tags: []model.SupplierTag{{Category: model.MaterialPorcelain, QualityStandard: 1}}},
		{SupplierID: "u3", Tags: []model.SupplierTag{{Category: model.MaterialPorcelain, QualityStandard: 0}}}, // 质量不达标
	}}
	claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
	svc, mock, tx := newTestService(t, ms, claim, testNow)

	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "SourcingPublished", sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1))
	require.NoError(t, err)

	require.NotNil(t, ms.insertedSourcing)
	sr := ms.insertedSourcing
	require.Equal(t, "o1", sr.OrderID)
	require.Equal(t, model.StatusOpen, sr.Status)
	require.Equal(t, 72*time.Hour, ms.insertQuoteWindow, "绝对时间由 DB 生成，service 只传报价窗口")
	require.Equal(t, []string{"u1", "u2"}, ms.invitationSuppliers, "邀约快照 = 匹配结果（质量不达标者排除）")
	require.Equal(t, sr.ID, ms.invitationSourcing)
	require.NoError(t, mock.ExpectationsWereMet(), "#7 Outbox 必须落库（PascalCase 名）")
}

// TestHandleOrderConfirmed_Replay — 同 event 重放（claim=false）→ 无任何副作用（S2 业务幂等）。
func TestHandleOrderConfirmed_Replay(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	ms := &mockStore{}
	claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": false}}
	svc, mock, tx := newTestService(t, ms, claim, testNow)

	err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1))
	require.NoError(t, err)
	require.Nil(t, ms.insertedSourcing)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestHandleOrderConfirmed_DuplicateSemantics — UNIQUE(order_id) 兜底：不同 event 同订单——
// 语义一致幂等成功（不重写邀约不发 #7）；不一致按非法事件报错进 OB7（S2）。
func TestHandleOrderConfirmed_DuplicateSemantics(t *testing.T) {
	existing := &model.SourcingRequest{
		ID: "s-old", OrderID: "o1", Status: model.StatusOpen,
		SalesID: strPtr("sales-1"), Categories: []string{model.MaterialPorcelain},
		QualityStandard: 1,
		Items:           []model.SourcingItem{{ProductName: "杯子", Spec: "350ml", Qty: 100}},
	}
	sameSemanticsOrder := *existing
	sameSemanticsOrder.Categories = []string{model.MaterialPorcelain}

	t.Run("同语义 → 幂等成功", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{insertErr: store.ErrDuplicateOrderID, lockedSourcing: map[string]*model.SourcingRequest{"o1": &sameSemanticsOrder}}
		claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1))
		require.NoError(t, err, "语义一致必须幂等成功")
		require.Empty(t, ms.invitationSuppliers, "幂等命中不得重写邀约")
		require.NoError(t, mock.ExpectationsWereMet(), "幂等命中不得发 #7")
	})

	t.Run("快照不一致 → 报错进 OB7", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		diff := *existing
		diff.Items = []model.SourcingItem{{ProductName: "杯子", Spec: "500ml", Qty: 100}}
		ms := &mockStore{insertErr: store.ErrDuplicateOrderID, lockedSourcing: map[string]*model.SourcingRequest{"o1": &diff}}
		claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1))
		require.Error(t, err, "快照冲突不得以既有行掩盖")
		require.True(t, errors.Is(err, store.ErrDuplicateOrderID), "冲突错误须可追溯原始 1062")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("回读失败 → 根因可追溯（不得以撞键错误掩盖）", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{insertErr: store.ErrDuplicateOrderID, getByOrderErr: sql.ErrConnDone}
		claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1))
		require.Error(t, err)
		require.True(t, errors.Is(err, sql.ErrConnDone), "回读失败根因须入错误链，实际: %v", err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
