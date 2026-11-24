package order

import (
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// legalTransitions OR1 状态机唯一事实源（全服务只此一份 map[Status][]Status；
// model / store 不得有第二份）。PENDING 为入口态（无以它为目标的常规转换）；
// SOURCING 在已有选定事实时可直跳 SUPPLIER_SELECTED（EV1）；
// SHIPPED 之前任一环节可取消；COMPLETED / CANCELLED 绝对终态（无出边）。
var legalTransitions = map[model.Status][]model.Status{
	model.StatusPending:          {model.StatusConfirmed, model.StatusCancelled},
	model.StatusConfirmed:        {model.StatusSourcing, model.StatusCancelled},
	model.StatusSourcing:         {model.StatusSourcingReview, model.StatusSupplierSelected, model.StatusCancelled},
	model.StatusSourcingReview:   {model.StatusSupplierSelected, model.StatusCancelled},
	model.StatusSupplierSelected: {model.StatusInProduction, model.StatusCancelled},
	model.StatusInProduction:     {model.StatusQcPassed, model.StatusCancelled},
	model.StatusQcPassed:         {model.StatusShipped, model.StatusCancelled},
	model.StatusShipped:          {model.StatusCompleted},
	model.StatusCompleted:        {},
	model.StatusCancelled:        {},
}

// validateTransition 非法迁移统一 FailedPrecondition（409 / 40900，OR1 / GC2）。
func validateTransition(from, to model.Status) error {
	for _, s := range legalTransitions[from] {
		if s == to {
			return nil
		}
	}
	return apperr.ErrFailedPrecondition
}

// cancelActionFor 取消声明按当前状态固定 action（OR7 / O1 三值）。
// SHIPPED 及之后不可取消（OR8），调用方先行拒绝。
func cancelActionFor(s model.Status) model.SagaAction {
	switch s {
	case model.StatusPending:
		return model.SagaCancelPending
	case model.StatusConfirmed, model.StatusSourcing, model.StatusSourcingReview, model.StatusSupplierSelected:
		return model.SagaCancelBeforeProduction
	default: // IN_PRODUCTION / QC_PASSED
		return model.SagaCancelInProduction
	}
}

// canCancel 取消区间判定（OR8：SHIPPED 之前任一环节可取消）。
func canCancel(s model.Status) bool {
	return !model.IsTerminal(s) && s != model.StatusShipped
}
