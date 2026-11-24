package order

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/outbox"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func auditsOf(obs *observer.ObservedLogs, action string) []observer.LoggedEntry {
	var out []observer.LoggedEntry
	for _, e := range obs.All() {
		if e.ContextMap()["action"] == action {
			out = append(out, e)
		}
	}
	return out
}

// TestAudit_OrderActions — L18 / L19 / L20：action / user / resource / result 落点；
// 失败审计 Warn；敏感字段不入日志。
func TestAudit_OrderActions(t *testing.T) {
	t.Run("create_order + create_payment 成功", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _, obs := testDepsWithObs(t)
		setupHappy(fs)
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		created := auditsOf(obs, "create_order")
		require.Len(t, created, 1)
		assert.Equal(t, "u1", created[0].ContextMap()["user_id"])
		assert.Equal(t, "success", created[0].ContextMap()["result"])
		assert.True(t, strings.HasPrefix(created[0].ContextMap()["resource"].(string), "order:ORD-"))
		assert.Len(t, auditsOf(obs, "create_payment"), 1)
	})
	t.Run("幂等重放 create_order 审计（CR8）", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _, obs := testDepsWithObs(t)
		o := pendingOrder()
		prep := o.CreatedAt.Add(1)
		o.PreparedAt = &prep
		fs.getByKey = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		no := "PAY-OLD"
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", PaymentNo: &no, Status: model.PaymentInit}}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{PaymentNo: "PAY-OLD", PayToken: "tok", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT}
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		created := auditsOf(obs, "create_order")
		require.Len(t, created, 1, "幂等重放亦落 create_order")
		assert.Equal(t, "u1", created[0].ContextMap()["user_id"])
	})
	t.Run("readonly_reject sales_unbound（Warn）", func(t *testing.T) {
		d, fs, fu, _, _, _, _, _, _, obs := testDepsWithObs(t)
		setupHappy(fs)
		fu.resp["u1"] = &userv1.GetUserResponse{User: &userv1.User{UserId: "u1", Name: "c", Role: "customer", RegionId: 1, SalesId: ""}}
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.Error(t, err)
		rej := auditsOf(obs, "readonly_reject")
		require.Len(t, rej, 1)
		assert.Equal(t, "sales_unbound", rej[0].ContextMap()["result"])
		assert.Equal(t, zapcore.WarnLevel, rej[0].Level)
		// L20 ②：只读校验发生在落库前、无订单实体，resource 取固定占位 "-"，
		// 不得写 `order:-` 这类虚构业务 ID。
		assert.Equal(t, "-", rej[0].ContextMap()["resource"])
	})
	t.Run("cancel_order 成功", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _, obs := testDepsWithObs(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, nil)
		fs.declareCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int, _ model.SagaAction) (bool, error) {
			cr := o.CreatedAt.Add(1)
			o.CancelRequestedAt = &cr
			return true, nil
		}
		fs.finalizeCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			o.Status = model.StatusCancelled
			return true, nil
		}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Len(t, auditsOf(obs, "cancel_order"), 1)
	})
	t.Run("ops_replay 附 source/event_id/operator_id", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _, obs := testDepsWithObs(t)
		fs.getPubDL = func(_ context.Context, _ string) (*model.DeadLetterItem, error) {
			return &model.DeadLetterItem{ID: "d1", AggregateID: "o1", Source: "publish", EventID: "orig1", EventType: "OrderShipped", Payload: []byte(`{}`)}, nil
		}
		d.ReinsertOutbox = func(_ context.Context, _ *sql.Tx, _ *outbox.OutboxRecord) error { return nil }
		_, err := NewOrderService(d).ReplayDeadLetter(context.Background(), "order-svc", "d1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.NoError(t, err)
		rep := auditsOf(obs, "ops_replay")
		require.Len(t, rep, 1)
		cm := rep[0].ContextMap()
		assert.Equal(t, "publish", cm["source"])
		assert.Equal(t, "orig1", cm["event_id"])
		assert.Equal(t, "a1", cm["operator_id"])
		assert.Equal(t, "dead_letter:d1", cm["resource"])
	})
	t.Run("advance_order 系统动作 user=-", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _, obs := testDepsWithObs(t)
		o := pendingOrder()
		signed := o.CreatedAt.Add(1)
		o.ContractSignedAt = &signed
		setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		require.NoError(t, advanceDeposit(context.Background(), d, "o1", "ev-1"))
		adv := auditsOf(obs, "advance_order")
		require.Len(t, adv, 1)
		assert.Equal(t, "-", adv[0].ContextMap()["user_id"])
	})
	t.Run("敏感字段不入审计（pay_token）", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _, obs := testDepsWithObs(t)
		setupHappy(fs)
		_, err := NewOrderService(d).CreateOrder(context.Background(), validInput())
		require.NoError(t, err)
		require.NotEmpty(t, obs.All(), "被测路径须产生日志，否则泄敏断言空跑")
		for _, e := range obs.All() {
			for k, v := range e.ContextMap() {
				s, _ := v.(string)
				assert.NotContains(t, s, "token-1", "pay_token 禁入日志 field %s", k)
			}
			assert.NotContains(t, e.Message, "token-1")
		}
	})
}
