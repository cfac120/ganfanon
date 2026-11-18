package service

import (
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/stretchr/testify/require"
)

// uuidN 测试用合法 UUID（选定入参校验要求 UUID 形态）。
func uuidN(n string) string {
	return "00000000-0000-0000-0000-00000000000" + n
}

func underReview(id string, quoteCount int, top3 []model.RankedBid) *model.SourcingRequest {
	sr := openSourcing(id)
	sr.Status = model.StatusUnderReview
	sr.QuoteCount = quoteCount
	sr.Top3 = top3
	return sr
}

// TestSelectSupplier — S11 / S12 / S14：基本输入 400 先行；≥3 只能 Top 3 内 top3 来源；
// <3 经 active 名录 manual（允许未受邀者、不回写邀约）；同目标重复选定幂等成功；
// 异目标 / 已取消 409；选定后 #10 接收人 = 中标者 + 邀约全集 − 中标者 + 非空绑定销售
// （含未报价受邀者，≠「已报价 − 中标者」，S16 / GC32）。
func TestSelectSupplier(t *testing.T) {
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	selectedAt := time.Date(2026, 11, 16, 2, 0, 0, 0, time.UTC)
	top3 := []model.RankedBid{
		{SupplierID: uuidN("1"), QuoteAmount: "10.00", QuoteLeadDays: 10, Score: 1.0},
		{SupplierID: uuidN("2"), QuoteAmount: "20.00", QuoteLeadDays: 10, Score: 0.7},
		{SupplierID: uuidN("3"), QuoteAmount: "30.00", QuoteLeadDays: 10, Score: 0.5},
	}
	selectedRow := func(sr *model.SourcingRequest) *model.SourcingRequest {
		out := *sr
		out.Status = model.StatusSupplierSelected
		out.SupplierID = strPtr(uuidN("1"))
		out.SelectionSource = strPtr(model.SelectionSourceTop3)
		out.SelectedAt = &selectedAt
		return &out
	}

	t.Run("基本输入校验先行（400）", func(t *testing.T) {
		cases := []model.SelectInput{
			{SupplierID: "not-a-uuid", SelectionSource: model.SelectionSourceTop3},
			{SupplierID: "11111111-1111-1111-1111-111111111111", SelectionSource: "nope"},
		}
		for _, in := range cases {
			testutil.BubbleSafeLogger(t)
			ms := &mockStore{}
			svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

			_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", in)
			require.True(t, errors.Is(err, apperr.ErrInvalidParam), "实际: %v", err)
		}
	})

	t.Run("≥3：top3 来源且目标在 Top 3 内 → 成功 + #10", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		pre := underReview("s1", 3, top3)
		ms := &mockStore{
			lockedSourcing:  map[string]*model.SourcingRequest{"s1": pre},
			updatedSourcing: map[string]*model.SourcingRequest{"s1": selectedRow(pre)},
			saveSelectionOK: true,
			bidsBySourcing: []model.Bid{
				{ID: "b1", SourcingID: "s1", SupplierID: uuidN("1"), QuoteAmount: "10.00", QuoteLeadDays: 10, CreatedAt: base},
				{ID: "b2", SourcingID: "s1", SupplierID: uuidN("2"), QuoteAmount: "20.00", QuoteLeadDays: 10, CreatedAt: base},
			},
			invitationSuppliers: []string{uuidN("1"), uuidN("2"), uuidN("3")}, // 3 家受邀、仅 2 家报价
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), "s1", "SourcingSupplierSelected", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		detail, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("1"), SelectionSource: model.SelectionSourceTop3,
		})
		require.NoError(t, err)
		require.Equal(t, model.StatusSupplierSelected, detail.Request.Status)
		require.NoError(t, mock.ExpectationsWereMet(), "#10 必须与选定同事务")
		// 接收人经 payload 序列化断言（组件⑤）：本处校验选择路径正确。
	})

	t.Run("≥3 但目标不在 Top 3 → 409", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			lockedSourcing: map[string]*model.SourcingRequest{"s1": underReview("s1", 3, top3)},
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("9"), SelectionSource: model.SelectionSourceTop3,
		})
		require.True(t, errors.Is(err, apperr.ErrFailedPrecondition), "实际: %v", err)
		require.NoError(t, mock.ExpectationsWereMet(), "校验失败不得写事件")
	})

	t.Run("<3：manual 来源 + active 名录（未受邀允许）→ 成功", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		pre := underReview("s1", 1, []model.RankedBid{})
		manualRow := selectedRow(pre)
		manualRow.SelectionSource = strPtr(model.SelectionSourceManual)
		ms := &mockStore{
			lockedSourcing:  map[string]*model.SourcingRequest{"s1": pre},
			updatedSourcing: map[string]*model.SourcingRequest{"s1": manualRow},
			saveSelectionOK: true,
			activeSupplier:  &model.Supplier{SupplierID: uuidN("9"), Name: "未受邀厂", Status: "active"},
			// 中标者不在邀约内（manual 未受邀）：不回写邀约
			invitationSuppliers: []string{uuidN("1")},
			bidsBySourcing: []model.Bid{
				{ID: "b1", SourcingID: "s1", SupplierID: uuidN("1"), QuoteAmount: "10.00", QuoteLeadDays: 10, CreatedAt: base},
			},
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), "s1", "SourcingSupplierSelected", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("9"), SelectionSource: model.SelectionSourceManual,
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("<3 但 manual 目标不在 active 名录 → 409", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			lockedSourcing: map[string]*model.SourcingRequest{"s1": underReview("s1", 1, []model.RankedBid{})},
			activeSupplier: nil, // 名录未命中
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("9"), SelectionSource: model.SelectionSourceManual,
		})
		require.True(t, errors.Is(err, apperr.ErrFailedPrecondition), "实际: %v", err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("已选定同目标重放 → 幂等成功（不写库不发事件）", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		already := selectedRow(underReview("s1", 3, top3))
		ms := &mockStore{
			lockedSourcing:  map[string]*model.SourcingRequest{"s1": already},
			updatedSourcing: map[string]*model.SourcingRequest{"s1": already},
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		detail, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("1"), SelectionSource: model.SelectionSourceTop3,
		})
		require.NoError(t, err)
		require.Equal(t, model.StatusSupplierSelected, detail.Request.Status)
		require.NoError(t, mock.ExpectationsWereMet(), "幂等重放不得写库（SaveSelection 未调用即无记录）")
	})

	t.Run("已选定异目标 → 409", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		already := selectedRow(underReview("s1", 3, top3))
		ms := &mockStore{lockedSourcing: map[string]*model.SourcingRequest{"s1": already}}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("2"), SelectionSource: model.SelectionSourceTop3,
		})
		require.True(t, errors.Is(err, apperr.ErrFailedPrecondition), "实际: %v", err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("已取消 → 409", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		cancelled := underReview("s1", 1, []model.RankedBid{})
		cancelled.Status = model.StatusCancelled
		ms := &mockStore{lockedSourcing: map[string]*model.SourcingRequest{"s1": cancelled}}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("1"), SelectionSource: model.SelectionSourceTop3,
		})
		require.True(t, errors.Is(err, apperr.ErrFailedPrecondition), "实际: %v", err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("非 UNDER_REVIEW（OPEN）→ 409", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1")}}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("1"), SelectionSource: model.SelectionSourceTop3,
		})
		require.True(t, errors.Is(err, apperr.ErrFailedPrecondition), "实际: %v", err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("SaveSelection affected=0（取消竞争获胜）→ 409", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			lockedSourcing:  map[string]*model.SourcingRequest{"s1": underReview("s1", 3, top3)},
			saveSelectionOK: false,
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("1"), SelectionSource: model.SelectionSourceTop3,
		})
		require.True(t, errors.Is(err, apperr.ErrFailedPrecondition), "实际: %v", err)
		require.NoError(t, mock.ExpectationsWereMet(), "竞争落败不得写事件")
	})
}

// TestHandleOrderCancelled — S17：墓碑先写且幂等；各前态 #33 接收人；CANCELLED 重复中止
// 幂等；无寻源单幂等忽略；保留 supplier_id（取消 CAS 不含 supplier_id 已在 store 测试锚定）。
func TestHandleOrderCancelled(t *testing.T) {
	cancelEvent := model.OrderCancelledEvent{EventID: "evt-c1", OrderID: "o1"}

	t.Run("无对应寻源单 → 写墓碑后幂等忽略", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": true}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderCancelled(t.Context(), tx, cancelEvent)
		require.NoError(t, err)
		require.Equal(t, []string{"tombstone:o1"}, ms.callOrder, "墓碑必须先写")
		require.NoError(t, mock.ExpectationsWereMet(), "无单不告警、不发事件")
	})

	t.Run("OPEN → CANCELLED：#33 接收人 = 全部报价者去重（不含销售）", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			lockedSourcing: map[string]*model.SourcingRequest{"o1": openSourcing("s1")},
			bidsBySourcing: []model.Bid{
				{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10},
				{ID: "b2", SourcingID: "s1", SupplierID: "u2", QuoteAmount: "20.00", QuoteLeadDays: 10},
				{ID: "b3", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "9.00", QuoteLeadDays: 12}, // 重复报价者去重
			},
			saveCancelOK: true,
		}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": true}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)

		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), "s1", "SourcingCancelled", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := svc.HandleOrderCancelled(t.Context(), tx, cancelEvent)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("SUPPLIER_SELECTED → CANCELLED：#33 仅中标者、保留 supplier_id", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		selected := openSourcing("s1")
		selected.Status = model.StatusSupplierSelected
		selected.SupplierID = strPtr("u1")
		ms := &mockStore{
			lockedSourcing: map[string]*model.SourcingRequest{"o1": selected},
			saveCancelOK:   true,
		}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": true}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)

		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), "s1", "SourcingCancelled", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := svc.HandleOrderCancelled(t.Context(), tx, cancelEvent)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("已 CANCELLED 重复中止 → 幂等（不写库不发事件）", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		cancelled := openSourcing("s1")
		cancelled.Status = model.StatusCancelled
		ms := &mockStore{lockedSourcing: map[string]*model.SourcingRequest{"o1": cancelled}}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": true}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderCancelled(t.Context(), tx, cancelEvent)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("同事件重放（claim=false）→ 空操作（墓碑也不重写）", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": false}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderCancelled(t.Context(), tx, cancelEvent)
		require.NoError(t, err)
		require.Empty(t, ms.callOrder)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("order_id 空 → 非法事件报错", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": true}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderCancelled(t.Context(), tx, model.OrderCancelledEvent{EventID: "evt-c1"})
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
