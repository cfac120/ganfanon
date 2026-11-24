package order

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStateMachine — OR1 十态单一 map（DoD 10）：主链合法出边 + SHIPPED 前可取消 +
// SOURCING 直跳（EV1）+ 绝对终态无出边；非法迁移一律 FailedPrecondition（409）。
func TestStateMachine(t *testing.T) {
	all := []model.Status{
		model.StatusPending, model.StatusConfirmed, model.StatusSourcing, model.StatusSourcingReview,
		model.StatusSupplierSelected, model.StatusInProduction, model.StatusQcPassed,
		model.StatusShipped, model.StatusCompleted, model.StatusCancelled,
	}
	legal := map[model.Status]map[model.Status]bool{
		model.StatusPending:          {model.StatusConfirmed: true, model.StatusCancelled: true},
		model.StatusConfirmed:        {model.StatusSourcing: true, model.StatusCancelled: true},
		model.StatusSourcing:         {model.StatusSourcingReview: true, model.StatusSupplierSelected: true, model.StatusCancelled: true},
		model.StatusSourcingReview:   {model.StatusSupplierSelected: true, model.StatusCancelled: true},
		model.StatusSupplierSelected: {model.StatusInProduction: true, model.StatusCancelled: true},
		model.StatusInProduction:     {model.StatusQcPassed: true, model.StatusCancelled: true},
		model.StatusQcPassed:         {model.StatusShipped: true, model.StatusCancelled: true},
		model.StatusShipped:          {model.StatusCompleted: true},
		model.StatusCompleted:        {},
		model.StatusCancelled:        {},
	}
	// map 与期望出边逐态一致（单点权威，无第二份）。
	require.Len(t, legalTransitions, len(all))
	for _, from := range all {
		assert.Len(t, legalTransitions[from], len(legal[from]), "from %s", from)
		for _, to := range legalTransitions[from] {
			assert.True(t, legal[from][to], "unexpected edge %s->%s", from, to)
		}
	}
	// 10×10 全矩阵：合法 nil / 非法 409。
	for _, from := range all {
		for _, to := range all {
			err := validateTransition(from, to)
			if legal[from][to] {
				assert.NoError(t, err, "%s->%s should be legal", from, to)
			} else {
				require.Error(t, err, "%s->%s should be illegal", from, to)
				assert.ErrorIs(t, err, apperr.ErrFailedPrecondition)
			}
		}
	}
	// 取消区间判定（OR8）与 action 映射（O1 三值）：十态逐态表驱动。
	cancelCases := map[model.Status]bool{
		model.StatusPending: true, model.StatusConfirmed: true, model.StatusSourcing: true,
		model.StatusSourcingReview: true, model.StatusSupplierSelected: true,
		model.StatusInProduction: true, model.StatusQcPassed: true,
		model.StatusShipped: false, model.StatusCompleted: false, model.StatusCancelled: false,
	}
	actionCases := map[model.Status]model.SagaAction{
		model.StatusPending:          model.SagaCancelPending,
		model.StatusConfirmed:        model.SagaCancelBeforeProduction,
		model.StatusSourcing:         model.SagaCancelBeforeProduction,
		model.StatusSourcingReview:   model.SagaCancelBeforeProduction,
		model.StatusSupplierSelected: model.SagaCancelBeforeProduction,
		model.StatusInProduction:     model.SagaCancelInProduction,
		model.StatusQcPassed:         model.SagaCancelInProduction,
		model.StatusShipped:          model.SagaCancelInProduction,
		model.StatusCompleted:        model.SagaCancelInProduction,
		model.StatusCancelled:        model.SagaCancelInProduction,
	}
	for _, st := range all {
		t.Run(string(st), func(t *testing.T) {
			assert.Equal(t, cancelCases[st], canCancel(st), "canCancel")
			assert.Equal(t, actionCases[st], cancelActionFor(st), "cancelActionFor")
		})
	}
}
