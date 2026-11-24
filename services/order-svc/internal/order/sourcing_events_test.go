package order

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHandleSourcingReview — EV1：SOURCING 写 sourcing_review_at；已有选定事实
// 直跳 SUPPLIER_SELECTED；非 SOURCING / 取消声明幂等忽略。
func TestHandleSourcingReview(t *testing.T) {
	ev := model.SourcingReviewStartedEvent{EventID: "ev-r", OrderID: "o1"}
	t.Run("SOURCING 无选定 → SOURCING_REVIEW", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusSourcing
		setupAdvance(t, &d, fs, o, nil)
		require.NoError(t, NewOrderService(d).HandleSourcingReviewStarted(context.Background(), nil, ev))
		assert.Contains(t, log.names(), "AdvanceOrderTx:sourcing_review_at")
	})
	t.Run("已有选定事实 → 直跳 SUPPLIER_SELECTED", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusSourcing
		sel := o.CreatedAt.Add(time.Minute)
		o.SupplierSelectedAt = &sel
		setupAdvance(t, &d, fs, o, nil)
		require.NoError(t, NewOrderService(d).HandleSourcingReviewStarted(context.Background(), nil, ev))
		assert.Contains(t, log.names(), "AdvanceSourcingToSelectedTx")
		assert.NotContains(t, log.names(), "AdvanceOrderTx:sourcing_review_at")
	})
	t.Run("CANCELLED / 非 SOURCING → 幂等忽略", func(t *testing.T) {
		for _, st := range []model.Status{model.StatusCancelled, model.StatusConfirmed, model.StatusSourcingReview} {
			d, fs, _, _, _, _, _, _, log := testDeps(t)
			o := pendingOrder()
			o.Status = st
			setupAdvance(t, &d, fs, o, nil)
			require.NoError(t, NewOrderService(d).HandleSourcingReviewStarted(context.Background(), nil, ev))
			assert.NotContains(t, log.names(), "AdvanceOrderTx:sourcing_review_at")
			assert.NotContains(t, log.names(), "AdvanceSourcingToSelectedTx")
		}
	})
}

// TestHandleSourcingSelected — EV2 四分支：三列只在 supplier_selected_at IS NULL
// 时写；selected_at 取事件原值；quote_lead_days 缺省 NULL；CANCELLED 仅补历史。
func TestHandleSourcingSelected(t *testing.T) {
	selAt := time.Date(2026, 11, 20, 16, 0, 0, 0, time.UTC)
	lead := 15
	ev := model.SourcingSupplierSelectedEvent{EventID: "ev-s", OrderID: "o1", SupplierID: "sup1", SelectedAt: selAt, QuoteLeadDays: &lead}
	t.Run("SOURCING_REVIEW → 推进 + 三列", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusSourcingReview
		setupAdvance(t, &d, fs, o, nil)
		var gotSupplier string
		var gotLead *int
		var gotAt time.Time
		fs.saveSelection = func(_ context.Context, _ *sql.Tx, _ string, _ int, supplierID string, leadDays *int, selectedAt time.Time) (bool, error) {
			gotSupplier, gotLead, gotAt = supplierID, leadDays, selectedAt
			return true, nil
		}
		require.NoError(t, NewOrderService(d).HandleSourcingSupplierSelected(context.Background(), nil, ev))
		assert.Equal(t, "sup1", gotSupplier)
		require.NotNil(t, gotLead)
		assert.Equal(t, 15, *gotLead)
		assert.True(t, gotAt.Equal(selAt), "selected_at 取事件原值")
	})
	t.Run("SOURCING → 先落选定事实", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusSourcing
		setupAdvance(t, &d, fs, o, nil)
		require.NoError(t, NewOrderService(d).HandleSourcingSupplierSelected(context.Background(), nil, ev))
		assert.Contains(t, log.names(), "PersistSelectionFactsTx:SOURCING")
	})
	t.Run("CANCELLED → 仅补历史", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusCancelled
		setupAdvance(t, &d, fs, o, nil)
		require.NoError(t, NewOrderService(d).HandleSourcingSupplierSelected(context.Background(), nil, ev))
		assert.Contains(t, log.names(), "PersistSelectionFactsTx:CANCELLED")
		assert.NotContains(t, log.names(), "SaveSupplierSelectionTx")
	})
	t.Run("manual 缺省交期 NULL", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusSourcingReview
		setupAdvance(t, &d, fs, o, nil)
		var gotLead *int
		fs.saveSelection = func(_ context.Context, _ *sql.Tx, _ string, _ int, _ string, leadDays *int, _ time.Time) (bool, error) {
			gotLead = leadDays
			return true, nil
		}
		ev2 := ev
		ev2.QuoteLeadDays = nil
		require.NoError(t, NewOrderService(d).HandleSourcingSupplierSelected(context.Background(), nil, ev2))
		assert.Nil(t, gotLead)
	})
	t.Run("必填字段缺失 → InvalidArgument 且不写库", func(t *testing.T) {
		for _, mutate := range []func(*model.SourcingSupplierSelectedEvent){
			func(ev *model.SourcingSupplierSelectedEvent) { ev.SupplierID = "" },
			func(ev *model.SourcingSupplierSelectedEvent) { ev.SelectedAt = time.Time{} },
		} {
			d, fs, _, _, _, _, _, _, log := testDeps(t)
			o := pendingOrder()
			o.Status = model.StatusSourcingReview
			setupAdvance(t, &d, fs, o, nil)
			invalid := ev
			mutate(&invalid)
			err := NewOrderService(d).HandleSourcingSupplierSelected(context.Background(), nil, invalid)
			require.ErrorIs(t, err, apperr.ErrInvalidParam)
			assert.NotContains(t, log.names(), "SaveSupplierSelectionTx")
			assert.NotContains(t, log.names(), "PersistSelectionFactsTx:SOURCING_REVIEW")
		}
	})
	t.Run("其他状态 → 幂等忽略", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusShipped
		setupAdvance(t, &d, fs, o, nil)
		require.NoError(t, NewOrderService(d).HandleSourcingSupplierSelected(context.Background(), nil, ev))
		assert.NotContains(t, log.names(), "SaveSupplierSelectionTx")
		assert.NotContains(t, log.names(), "PersistSelectionFactsTx:SOURCING")
	})
}
