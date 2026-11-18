package consumer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/service"
	"github.com/stretchr/testify/require"
)

// fakeProcess 模拟 OB7 闭环：RunTx 成功则调用 Commit；失败返回 error 不 Commit。
type fakeProcess struct {
	params outbox.ProcessParams
	err    error
	calls  int
}

func (f *fakeProcess) Process(ctx context.Context, p outbox.ProcessParams) error {
	f.calls++
	f.params = p
	if f.err != nil {
		return f.err
	}
	if err := p.RunTx(ctx, nil); err != nil {
		return err
	}
	if err := p.Commit(); err != nil {
		return err
	}
	if p.OnCommitted != nil {
		p.OnCommitted()
	}
	return nil
}

// fakeSession 记录 MarkMessage / Commit 次数。
type fakeSession struct {
	sarama.ConsumerGroupSession
	marked int
	ctx    context.Context
}

func (f *fakeSession) Context() context.Context {
	if f.ctx != nil {
		return f.ctx
	}
	return context.Background()
}
func (f *fakeSession) MarkMessage(msg *sarama.ConsumerMessage, meta string) { f.marked++ }
func (f *fakeSession) Commit()                                              {}

// fakeClaim 与真实 claim 同语义：Messages() 恒返回同一通道。
type fakeClaim struct {
	sarama.ConsumerGroupClaim
	msgs []*sarama.ConsumerMessage
	ch   chan *sarama.ConsumerMessage
}

func (f *fakeClaim) Messages() <-chan *sarama.ConsumerMessage {
	if f.ch == nil {
		f.ch = make(chan *sarama.ConsumerMessage, len(f.msgs))
		for _, m := range f.msgs {
			f.ch <- m
		}
		close(f.ch)
	}
	return f.ch
}

// runClaim 跑一轮消费循环并等待退出（超时即失败）。
func runClaim(t *testing.T, handle func(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error, sess *fakeSession, msgs ...*sarama.ConsumerMessage) {
	t.Helper()
	require.NoError(t, runClaimErr(t, handle, sess, msgs...))
}

func runClaimErr(t *testing.T, handle func(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error, sess *fakeSession, msgs ...*sarama.ConsumerMessage) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- (&groupHandler{handle: handle}).ConsumeClaim(sess, &fakeClaim{msgs: msgs})
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("ConsumeClaim timeout")
		return nil
	}
}

func msg(eventType, body string) *sarama.ConsumerMessage {
	return &sarama.ConsumerMessage{
		Topic: "order-events", Partition: 0, Offset: 0,
		Key:   []byte("k"),
		Value: []byte(body),
		Headers: []*sarama.RecordHeader{
			{Key: []byte("event_type"), Value: []byte(eventType)},
		},
	}
}

func confirmedBody(eventID string) string {
	raw, _ := json.Marshal(map[string]any{
		"event_id": eventID, "order_id": "o1", "sales_id": "sales-1",
		"categories": []string{"porcelain"}, "quality_standard": 1,
		"items": []map[string]any{{"product_name": "杯子", "spec": "350ml", "qty": 100}},
	})
	return string(raw)
}

// TestConsumerGroupIDs 消费组常量断言（GC19 附表，防误改）。
func TestConsumerGroupIDs(t *testing.T) {
	require.Equal(t, "sourcing-svc-order", GroupOrder)
	require.Equal(t, "sourcing-svc-user", GroupUser)
}

// TestOrderConsumer_Dispatch 分派与忽略：confirmed/cancelled 各入各 handler；
// 其他事件忽略提交、不触达 Process。
func TestOrderConsumer_Dispatch(t *testing.T) {
	t.Run("order.confirmed 入 Confirmed", func(t *testing.T) {
		testutil.ObserverLogger(t)
		var got model.OrderConfirmedEvent
		pe := &fakeProcess{}
		c := &OrderConsumer{pe: pe, topic: "order-events", groupID: GroupOrder, handlers: OrderHandlers{
			Confirmed: func(_ context.Context, _ *sql.Tx, ev model.OrderConfirmedEvent) error {
				got = ev
				return nil
			},
		}}
		sess := &fakeSession{}

		runClaim(t, c.handleMessage, sess, msg(service.EventOrderConfirmed, confirmedBody("evt-1")))
		require.Equal(t, "o1", got.OrderID)
		require.Equal(t, "evt-1", pe.params.EventID)
		require.Equal(t, service.EventOrderConfirmed, pe.params.EventType)
		require.Equal(t, "order-events", pe.params.Topic)
		require.Equal(t, GroupOrder, pe.params.ConsumerGroup)
		require.Equal(t, 1, sess.marked, "Commit 在 DB 终态后经框架调用")
	})

	t.Run("order.cancelled 入 Cancelled", func(t *testing.T) {
		testutil.ObserverLogger(t)
		var got model.OrderCancelledEvent
		pe := &fakeProcess{}
		c := &OrderConsumer{pe: pe, topic: "order-events", groupID: GroupOrder, handlers: OrderHandlers{
			Cancelled: func(_ context.Context, _ *sql.Tx, ev model.OrderCancelledEvent) error {
				got = ev
				return nil
			},
		}}
		sess := &fakeSession{}

		runClaim(t, c.handleMessage, sess, msg(service.EventOrderCancelled, `{"event_id":"evt-c1","order_id":"o9"}`))
		require.Equal(t, "o9", got.OrderID)
		require.Equal(t, 1, sess.marked)
	})

	t.Run("其他事件忽略提交、不触达 Process", func(t *testing.T) {
		testutil.ObserverLogger(t)
		pe := &fakeProcess{}
		c := &OrderConsumer{pe: pe, topic: "order-events", groupID: GroupOrder, handlers: OrderHandlers{}}
		sess := &fakeSession{}

		runClaim(t, c.handleMessage, sess, msg("order.completed", `{"event_id":"evt-x"}`))
		require.Equal(t, 1, sess.marked)
		require.Empty(t, pe.params.EventID, "其他事件不得进入 Process")
	})

	t.Run("缺 event_id → WARN + 提交丢弃、不写死信", func(t *testing.T) {
		recorded := testutil.ObserverLogger(t)
		pe := &fakeProcess{}
		c := &OrderConsumer{pe: pe, topic: "order-events", groupID: GroupOrder, handlers: OrderHandlers{}}
		sess := &fakeSession{}

		runClaim(t, c.handleMessage, sess, msg(service.EventOrderCancelled, `{"order_id":"o9"}`))
		require.Equal(t, 1, sess.marked)
		require.Empty(t, pe.params.EventID)
		require.NotZero(t, recorded.FilterMessageSnippet("missing event_id").Len())
	})

	t.Run("坏 payload → WARN + 提交丢弃", func(t *testing.T) {
		recorded := testutil.ObserverLogger(t)
		pe := &fakeProcess{}
		c := &OrderConsumer{pe: pe, topic: "order-events", groupID: GroupOrder, handlers: OrderHandlers{}}
		sess := &fakeSession{}

		runClaim(t, c.handleMessage, sess, msg(service.EventOrderCancelled, `{not json`))
		require.Equal(t, 1, sess.marked)
		require.Empty(t, pe.params.EventID)
		require.NotZero(t, recorded.FilterMessageSnippet("undecodable").Len())
	})

	t.Run("handler 业务错误 → 不 Commit（框架重试/死信）", func(t *testing.T) {
		testutil.ObserverLogger(t)
		pe := &fakeProcess{}
		c := &OrderConsumer{pe: pe, topic: "order-events", groupID: GroupOrder, handlers: OrderHandlers{
			Confirmed: func(_ context.Context, _ *sql.Tx, _ model.OrderConfirmedEvent) error {
				return sql.ErrConnDone
			},
		}}
		sess := &fakeSession{}

		err := runClaimErr(t, c.handleMessage, sess, msg(service.EventOrderConfirmed, confirmedBody("evt-1")))
		require.Error(t, err)
		require.Zero(t, sess.marked, "业务失败不得提交 offset（重试/死信归框架）")
	})
}

// TestUserConsumer_Dispatch 分派：supplier.changed / supplier_tag.changed 各入各 handler。
func TestUserConsumer_Dispatch(t *testing.T) {
	t.Run("user.supplier.changed 入 SupplierChanged", func(t *testing.T) {
		testutil.ObserverLogger(t)
		var got model.SupplierChangedEvent
		pe := &fakeProcess{}
		c := &UserConsumer{pe: pe, topic: "user-events", groupID: GroupUser, handlers: UserHandlers{
			SupplierChanged: func(_ context.Context, _ *sql.Tx, ev model.SupplierChangedEvent) error {
				got = ev
				return nil
			},
		}}
		sess := &fakeSession{}

		runClaim(t, c.handleMessage, sess, msg(service.EventSupplierChanged,
			`{"event_id":"evt-s1","supplier_id":"u1","name":"甲厂","status":"active","tags":[],"full_snapshot":true}`))
		require.Equal(t, "甲厂", got.Name)
		require.Equal(t, GroupUser, pe.params.ConsumerGroup)
		require.Equal(t, "user-events", pe.params.Topic)
		require.Equal(t, 1, sess.marked)
	})

	t.Run("user.supplier_tag.changed 入 TagChanged", func(t *testing.T) {
		testutil.ObserverLogger(t)
		var got model.SupplierTagChangedEvent
		pe := &fakeProcess{}
		c := &UserConsumer{pe: pe, topic: "user-events", groupID: GroupUser, handlers: UserHandlers{
			TagChanged: func(_ context.Context, _ *sql.Tx, ev model.SupplierTagChangedEvent) error {
				got = ev
				return nil
			},
		}}
		sess := &fakeSession{}

		runClaim(t, c.handleMessage, sess, msg(service.EventSupplierTagChanged,
			`{"event_id":"evt-t1","supplier_id":"u1","category":"porcelain","quality_standard":3}`))
		require.Equal(t, 3, *got.QualityStandard)
		require.Equal(t, 1, sess.marked)
	})

	t.Run("user.name.changed 忽略提交", func(t *testing.T) {
		testutil.ObserverLogger(t)
		pe := &fakeProcess{}
		c := &UserConsumer{pe: pe, topic: "user-events", groupID: GroupUser, handlers: UserHandlers{}}
		sess := &fakeSession{}

		runClaim(t, c.handleMessage, sess, msg("user.name.changed", `{"event_id":"evt-n1"}`))
		require.Equal(t, 1, sess.marked)
		require.Empty(t, pe.params.EventID)
	})
}

func TestConsumeClaim_DrainsBufferedMessagesOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sess := &fakeSession{ctx: ctx}
	handled := 0
	handle := func(ctx context.Context, session sarama.ConsumerGroupSession, msg *sarama.ConsumerMessage) error {
		require.NoError(t, ctx.Err(), "排空处理不得继承已取消 context")
		handled++
		session.MarkMessage(msg, "")
		session.Commit()
		return nil
	}

	runClaim(t, handle, sess,
		msg(service.EventOrderCancelled, `{"event_id":"evt-drain-1","order_id":"o1"}`),
		msg(service.EventOrderCancelled, `{"event_id":"evt-drain-2","order_id":"o2"}`))
	require.Equal(t, 2, handled)
	require.Equal(t, 2, sess.marked)
}

// TestConsumeClaim_ProcessErrorStopsBeforeNextMessage 终态未落盘时不得继续处理并提交后续位点。
func TestConsumeClaim_ProcessErrorStopsBeforeNextMessage(t *testing.T) {
	cases := []struct {
		name      string
		newHandle func(*fakeProcess) func(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error
		first     *sarama.ConsumerMessage
		second    *sarama.ConsumerMessage
	}{
		{
			name: "order consumer",
			newHandle: func(pe *fakeProcess) func(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error {
				return (&OrderConsumer{pe: pe, topic: "order-events", groupID: GroupOrder}).handleMessage
			},
			first:  msg(service.EventOrderConfirmed, confirmedBody("evt-1")),
			second: msg(service.EventOrderConfirmed, confirmedBody("evt-2")),
		},
		{
			name: "user consumer",
			newHandle: func(pe *fakeProcess) func(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error {
				return (&UserConsumer{pe: pe, topic: "user-events", groupID: GroupUser}).handleMessage
			},
			first: msg(service.EventSupplierChanged,
				`{"event_id":"evt-s1","supplier_id":"u1","name":"甲厂","status":"active","tags":[],"full_snapshot":true}`),
			second: msg(service.EventSupplierChanged,
				`{"event_id":"evt-s2","supplier_id":"u2","name":"乙厂","status":"active","tags":[],"full_snapshot":true}`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testutil.ObserverLogger(t)
			pe := &fakeProcess{err: errors.New("dlq write failed")}
			sess := &fakeSession{}

			err := runClaimErr(t, tc.newHandle(pe), sess, tc.first, tc.second)
			require.ErrorContains(t, err, "dlq write failed")
			require.Equal(t, 1, pe.calls, "失败消息之后的第二条消息不得进入 Process")
			require.Zero(t, sess.marked, "终态未落盘不得提交任何位点")
		})
	}
}

// TestConsumer_Cleanup — 7 天保留清理：真实 PE 时执行 DELETE；失败只 WARN 不影响主循环。
func TestConsumer_Cleanup(t *testing.T) {
	t.Run("真实 PE → 执行清理", func(t *testing.T) {
		testutil.ObserverLogger(t)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		pe, err := outbox.NewProcessedEvents(db)
		require.NoError(t, err)

		mock.ExpectExec(`DELETE FROM processed_events WHERE processed_at < DATE_SUB\(NOW\(3\), INTERVAL \? MICROSECOND\) LIMIT 1000`).
			WithArgs(int64((7 * 24 * time.Hour).Microseconds())).
			WillReturnResult(sqlmock.NewResult(0, 0))

		c := &OrderConsumer{pe: pe, topic: "order-events", groupID: GroupOrder}
		c.Cleanup(context.Background())
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("清理失败只 WARN", func(t *testing.T) {
		recorded := testutil.ObserverLogger(t)
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		pe, err := outbox.NewProcessedEvents(db)
		require.NoError(t, err)

		mock.ExpectExec(`DELETE FROM processed_events`).WillReturnError(sql.ErrConnDone)

		c := &OrderConsumer{pe: pe, topic: "order-events", groupID: GroupOrder}
		c.Cleanup(context.Background())
		require.NotZero(t, recorded.FilterMessageSnippet("cleanup processed events failed").Len())
	})
}
