package consumer

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeProcess 模拟 OB7 闭环：RunTx 成功则 Commit；失败返回 error 不 Commit。
type fakeProcess struct {
	params        outbox.ProcessParams
	err           error
	deadLetterErr error
	calls         int
}

func (f *fakeProcess) Process(ctx context.Context, p outbox.ProcessParams) error {
	f.calls++
	f.params = p
	if f.err != nil {
		return f.err
	}
	if f.deadLetterErr != nil {
		if p.OnDeadLetter != nil {
			p.OnDeadLetter(f.deadLetterErr)
		}
		return nil
	}
	if err := p.RunTx(ctx, nil); err != nil {
		return err
	}
	if p.Commit != nil {
		if err := p.Commit(); err != nil {
			return err
		}
	}
	return nil
}

type fakeSession struct {
	sarama.ConsumerGroupSession
	marked int
}

func (f *fakeSession) Context() context.Context                    { return context.Background() }
func (f *fakeSession) MarkMessage(*sarama.ConsumerMessage, string) { f.marked++ }
func (f *fakeSession) Commit()                                     {}

func msgWith(eventType, payload string) *sarama.ConsumerMessage {
	return &sarama.ConsumerMessage{
		Headers: []*sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte(eventType)}},
		Value:   []byte(payload),
	}
}

// TestGroupNames — GC19：两组名精确、独立位点（不得复用他服务组）。
func TestGroupNames(t *testing.T) {
	assert.Equal(t, "order-svc-sourcing", GroupSourcing)
	assert.Equal(t, "order-svc-payment", GroupPayment)
}

// TestSourcingConsumer_Dispatch — EV1 / EV2 分派 + 未知事件忽略 + 缺 event_id 丢弃。
func TestSourcingConsumer_Dispatch(t *testing.T) {
	testutil.ObserverLogger(t)
	t.Run("review.started → handler 收到事件", func(t *testing.T) {
		fp := &fakeProcess{}
		var got model.SourcingReviewStartedEvent
		c := &SourcingConsumer{pe: fp, topic: "sourcing-events", groupID: GroupSourcing,
			handlers: SourcingHandlers{
				ReviewStarted: func(_ context.Context, _ *sql.Tx, ev model.SourcingReviewStartedEvent) error {
					got = ev
					return nil
				},
			}}
		session := &fakeSession{}
		err := c.handleMessage(context.Background(), session, msgWith("sourcing.review.started", `{"event_id":"ev1","order_id":"o1"}`))
		require.NoError(t, err)
		assert.Equal(t, "o1", got.OrderID)
		assert.Equal(t, "ev1", fp.params.EventID)
		assert.Equal(t, GroupSourcing, fp.params.ConsumerGroup)
		assert.Equal(t, 1, session.marked, "DB 终态后 commit")
	})
	t.Run("supplier.selected → 字段映射", func(t *testing.T) {
		fp := &fakeProcess{}
		var got model.SourcingSupplierSelectedEvent
		c := &SourcingConsumer{pe: fp, topic: "sourcing-events", groupID: GroupSourcing,
			handlers: SourcingHandlers{
				SupplierSelected: func(_ context.Context, _ *sql.Tx, ev model.SourcingSupplierSelectedEvent) error {
					got = ev
					return nil
				},
			}}
		err := c.handleMessage(context.Background(), &fakeSession{}, msgWith("sourcing.supplier.selected",
			`{"event_id":"ev2","order_id":"o1","supplier_id":"sup1","selected_at":"2026-11-20T16:00:00Z","quote_lead_days":15}`))
		require.NoError(t, err)
		assert.Equal(t, "sup1", got.SupplierID)
		require.NotNil(t, got.QuoteLeadDays)
		assert.Equal(t, 15, *got.QuoteLeadDays)
		assert.Equal(t, 2026, got.SelectedAt.Year())
	})
	t.Run("未知事件 → 忽略并提交不 Process", func(t *testing.T) {
		fp := &fakeProcess{}
		c := &SourcingConsumer{pe: fp, topic: "sourcing-events", groupID: GroupSourcing}
		session := &fakeSession{}
		require.NoError(t, c.handleMessage(context.Background(), session, msgWith("sourcing.published", `{"event_id":"x"}`)))
		assert.Zero(t, fp.calls)
		assert.Equal(t, 1, session.marked)
	})
	t.Run("缺 event_id → WARN+Commit 丢弃不 Process", func(t *testing.T) {
		fp := &fakeProcess{}
		c := &SourcingConsumer{pe: fp, topic: "sourcing-events", groupID: GroupSourcing}
		session := &fakeSession{}
		require.NoError(t, c.handleMessage(context.Background(), session, msgWith("sourcing.review.started", `{"order_id":"o1"}`)))
		assert.Zero(t, fp.calls)
		assert.Equal(t, 1, session.marked)
	})
	t.Run("handler 失败 → 不 Commit（框架重试 / 死信）", func(t *testing.T) {
		fp := &fakeProcess{err: errors.New("business invalid")}
		c := &SourcingConsumer{pe: fp, topic: "sourcing-events", groupID: GroupSourcing}
		session := &fakeSession{}
		err := c.handleMessage(context.Background(), session, msgWith("sourcing.review.started", `{"event_id":"ev1","order_id":"o1"}`))
		require.Error(t, err)
		assert.Zero(t, session.marked)
	})
}

// TestPaymentConsumer_Dispatch — PAY13 三类分派 + 组名。
func TestPaymentConsumer_Dispatch(t *testing.T) {
	testutil.ObserverLogger(t)
	for _, et := range []string{"payment.succeeded", "payment.closed", "payment.refunded"} {
		t.Run(et, func(t *testing.T) {
			fp := &fakeProcess{}
			var gotType string
			var got model.PaymentEvent
			c := &PaymentConsumer{pe: fp, topic: "payment-events", groupID: GroupPayment,
				handler: func(_ context.Context, ev model.PaymentEvent, eventType string) error {
					got, gotType = ev, eventType
					return nil
				}}
			session := &fakeSession{}
			require.NoError(t, c.handleMessage(context.Background(), session, msgWith(et,
				`{"event_id":"evp","order_id":"o1","biz_no":"o1-DEPOSIT-1","payment_no":"PAY-1","payment_type":"DEPOSIT","amount":"30.00","currency_code":"USD"}`)))
			assert.Equal(t, et, gotType)
			assert.Equal(t, "o1-DEPOSIT-1", got.BizNo)
			assert.Equal(t, model.PaymentDeposit, got.PaymentType)
			assert.Equal(t, GroupPayment, fp.params.ConsumerGroup)
			assert.Equal(t, 1, session.marked)
		})
	}
	t.Run("未知事件忽略", func(t *testing.T) {
		fp := &fakeProcess{}
		c := &PaymentConsumer{pe: fp, topic: "payment-events", groupID: GroupPayment}
		session := &fakeSession{}
		require.NoError(t, c.handleMessage(context.Background(), session, msgWith("coupon.issued", `{"event_id":"x"}`)))
		assert.Zero(t, fp.calls)
		assert.Equal(t, 1, session.marked)
	})
}

// TestReplayRouter — OR20④ 消费侧重放：原 event_id 经 Process 幂等重跑。
func TestReplayRouter(t *testing.T) {
	testutil.ObserverLogger(t)
	fp := &fakeProcess{}
	var called bool
	r := &ReplayRouter{PE: fp, SourcingTopic: "sourcing-events", PaymentTopic: "payment-events",
		Sourcing: SourcingHandlers{ReviewStarted: func(_ context.Context, _ *sql.Tx, _ model.SourcingReviewStartedEvent) error {
			called = true
			return nil
		}}}
	require.NoError(t, r.Replay(context.Background(), "sourcing.review.started", "orig-ev", []byte(`{"event_id":"orig-ev","order_id":"o1"}`)))
	assert.True(t, called)
	assert.Equal(t, "orig-ev", fp.params.EventID, "复用原 event_id")
	assert.Equal(t, GroupSourcing, fp.params.ConsumerGroup)
	t.Run("未知类型报错", func(t *testing.T) {
		require.Error(t, r.Replay(context.Background(), "nope", "ev", []byte(`{}`)))
	})
	t.Run("再次耗尽进入既有死信仍返回失败", func(t *testing.T) {
		boom := errors.New("still failing")
		r.PE = &fakeProcess{deadLetterErr: boom}
		err := r.Replay(context.Background(), "sourcing.review.started", "orig-ev", []byte(`{"event_id":"orig-ev","order_id":"o1"}`))
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "consumer: replay retries exhausted")
	})
}
