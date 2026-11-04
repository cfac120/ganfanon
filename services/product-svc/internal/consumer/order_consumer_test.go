package consumer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
)

// fakeClaimer 假认领（事务内首认 / 重复）。
type fakeClaimer struct {
	first bool
	err   error
}

func (f *fakeClaimer) ClaimProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) (bool, error) {
	return f.first, f.err
}

// fakeHandler 记录调用与返回值。
type fakeHandler struct {
	calls   int
	notices []coupon.IssuedNotification
	err     error
}

func (f *fakeHandler) Handle(ctx context.Context, tx *sql.Tx, ev coupon.OrderCompletedEvent) ([]coupon.IssuedNotification, error) {
	f.calls++
	return f.notices, f.err
}

// fakePublisher 记录发布。
type fakePublisher struct {
	events []string
	err    error
}

func (f *fakePublisher) Publish(ctx context.Context, eventType, key string, payload any) error {
	if f.err != nil {
		return f.err
	}
	f.events = append(f.events, eventType)
	return nil
}

// fakeSession 记录 MarkMessage/Commit 次数（含 Context 供消费循环 select）。
type fakeSession struct {
	sarama.ConsumerGroupSession
	marked int
	msg    *sarama.ConsumerMessage
	ctx    context.Context
}

func (f *fakeSession) Context() context.Context {
	if f.ctx != nil {
		return f.ctx
	}
	return context.Background()
}

func (f *fakeSession) MarkMessage(msg *sarama.ConsumerMessage, meta string) {
	f.marked++
	f.msg = msg
}
func (f *fakeSession) Commit() {}

// fakeClaim 记录 messages（与真实 claim 同语义：Messages() 恒返回同一通道）。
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

func completedMsg(eventID string, extra map[string]any) *sarama.ConsumerMessage {
	body := map[string]any{
		"event_id":    eventID,
		"order_id":    "o-1",
		"customer_id": "c-1",
		"region_id":   1,
		"items": []map[string]any{{
			"sku_id": "s-1", "product_id": "p-1", "category": "bone-china", "pattern": "pat", "qty": 5,
		}},
	}
	for k, v := range extra {
		body[k] = v
	}
	raw, _ := json.Marshal(body)
	return &sarama.ConsumerMessage{
		Topic: "order-events", Partition: 0, Offset: 0,
		Key:     []byte("c-1"),
		Value:   raw,
		Headers: []*sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte("order.completed")}},
	}
}

// fakeProcess 模拟 OB7 闭环：RunTx 成功则调用 Commit；RunTx 失败返回 error 不 Commit。
type fakeProcess struct {
	runTx  func(p outbox.ProcessParams) error
	params outbox.ProcessParams
}

func (f *fakeProcess) Process(ctx context.Context, p outbox.ProcessParams) error {
	f.params = p
	if err := p.RunTx(ctx, nil); err != nil {
		return err
	}
	return p.Commit()
}

func newConsumer(t *testing.T, pe processRunner, claim ProcessedClaimer, handler OrderCompletedHandler, publisher coupon.EventPublisher) *OrderConsumer {
	t.Helper()
	return &OrderConsumer{
		pe: pe, claim: claim, handler: handler, publisher: publisher,
		topic: "order-events", groupID: GroupID,
	}
}

func okProcess() *fakeProcess {
	return &fakeProcess{runTx: func(p outbox.ProcessParams) error { return nil }}
}

// runConsumeClaim 跑一轮消费循环并等待退出（超时即失败）。
func runConsumeClaim(t *testing.T, c *OrderConsumer, sess *fakeSession, msgs ...*sarama.ConsumerMessage) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- c.consumeClaim(context.Background(), sess, &fakeClaim{msgs: msgs})
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("consumeClaim timeout")
	}
}

// 消费组常量断言（GC19 附表，防误改）。
func TestConsumerGroupID(t *testing.T) {
	testutil.ObserverLogger(t)
	require.Equal(t, "product-svc-order", GroupID)
}

// TestConsume_ClaimAndHandlerCommitTogether 锁 OB7 行内认领：claim=true → handler 执行 →
// 提交后 #26 发布 → MarkMessage 照调。
func TestConsume_ClaimAndHandlerCommitTogether(t *testing.T) {
	testutil.ObserverLogger(t)
	claim := &fakeClaimer{first: true}
	handler := &fakeHandler{notices: []coupon.IssuedNotification{{
		EventID: "n-1", TargetUserIDs: []string{"c-1"},
		Payload: coupon.CouponIssuedPayload{EventID: "n-1", TargetUserIDs: []string{"c-1"}, CouponInstanceID: "i-1", CouponName: "VIP", DiscountRate: "0.05"},
	}}}
	pub := &fakePublisher{}
	c := newConsumer(t, okProcess(), claim, handler.Handle, pub)
	sess := &fakeSession{}
	msg := completedMsg("evt-1", nil)

	runConsumeClaim(t, c, sess, msg)
	require.Equal(t, 1, handler.calls)
	require.Equal(t, 1, sess.marked)
	require.Equal(t, []string{coupon.EventCouponIssued}, pub.events, "提交后发布 #26")
}

// TestConsume_ClaimDuplicateSkipsHandler 锁重复认领：claim=false → handler 与 #26 均不执行、Commit 照调。
func TestConsume_ClaimDuplicateSkipsHandler(t *testing.T) {
	testutil.ObserverLogger(t)
	claim := &fakeClaimer{first: false}
	handler := &fakeHandler{}
	pub := &fakePublisher{}
	c := newConsumer(t, okProcess(), claim, handler.Handle, pub)
	sess := &fakeSession{}

	runConsumeClaim(t, c, sess, completedMsg("evt-1", nil))
	require.Equal(t, 0, handler.calls)
	require.Equal(t, 1, sess.marked)
	require.Empty(t, pub.events)
}

// TestConsume_RollbackDoesNotClaimOrPublish 锁 handler 失败：无 #26、Commit 照调（框架按重试退避）。
func TestConsume_RollbackDoesNotClaimOrPublish(t *testing.T) {
	testutil.ObserverLogger(t)
	claim := &fakeClaimer{first: true}
	handler := &fakeHandler{err: errors.New("validation failed")}
	pub := &fakePublisher{}
	c := newConsumer(t, okProcess(), claim, handler.Handle, pub)
	sess := &fakeSession{}

	runConsumeClaim(t, c, sess, completedMsg("evt-1", nil))
	require.Empty(t, pub.events, "handler 失败不发布")
	require.Equal(t, 0, sess.marked, "失败不提交（重试由 OB7 闭环承担）")
}

// TestConsume_OtherOrderEventIgnored 锁非 order.completed 事件：claim/handler 不执行、仍 Commit。
func TestConsume_OtherOrderEventIgnored(t *testing.T) {
	testutil.ObserverLogger(t)
	claim := &fakeClaimer{first: true}
	handler := &fakeHandler{}
	pub := &fakePublisher{}
	c := newConsumer(t, okProcess(), claim, handler.Handle, pub)
	sess := &fakeSession{}
	msg := completedMsg("evt-1", nil)
	msg.Headers = []*sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte("order.confirmed")}}

	runConsumeClaim(t, c, sess, msg)
	require.Equal(t, 0, handler.calls)
	require.Equal(t, 1, sess.marked)
}

// TestConsume_MissingEventIDCommitsWithoutDLQ 锁 OB7 权威口径：空 event_id → WARN + 提交丢弃，
// 不入 Process、不写死信。
func TestConsume_MissingEventIDCommitsWithoutDLQ(t *testing.T) {
	testutil.ObserverLogger(t)
	claim := &fakeClaimer{first: true}
	handler := &fakeHandler{}
	pub := &fakePublisher{}
	c := newConsumer(t, okProcess(), claim, handler.Handle, pub)
	sess := &fakeSession{}
	msg := completedMsg("evt-1", nil)
	body := map[string]any{"order_id": "o-1", "customer_id": "c-1", "items": []map[string]any{}}
	raw, _ := json.Marshal(body)
	msg.Value = raw // 顶层无 event_id

	runConsumeClaim(t, c, sess, msg)
	require.Equal(t, 0, handler.calls)
	require.Equal(t, 1, sess.marked)
}

// TestConsume_MissingItemsHandlerError 锁缺字段：handler 返回 error（GC16 重试→死信，不得降级）。
func TestConsume_MissingItemsHandlerError(t *testing.T) {
	testutil.ObserverLogger(t)
	claim := &fakeClaimer{first: true}
	handler := &fakeHandler{err: errors.New("missing items")}
	c := newConsumer(t, okProcess(), claim, handler.Handle, &fakePublisher{})
	sess := &fakeSession{}

	runConsumeClaim(t, c, sess, completedMsg("evt-1", nil))
	require.Equal(t, 1, handler.calls)
	require.Equal(t, 0, sess.marked, "handler 失败不提交（OB7 重试）")
}

// --- 装配与辅助路径 ---

type fakeGroup struct {
	sarama.ConsumerGroup
	err error
}

func (f *fakeGroup) Consume(ctx context.Context, topics []string, handler sarama.ConsumerGroupHandler) error {
	return f.err
}
func (f *fakeGroup) Close() error { return nil }

// TestRun_ClosedGroup 锁消费组关闭 → 正常退出（GC53 ③ 口径）。
func TestRun_ClosedGroup(t *testing.T) {
	testutil.ObserverLogger(t)
	c := &OrderConsumer{group: &fakeGroup{err: sarama.ErrClosedConsumerGroup}, topic: "order-events"}
	require.NoError(t, c.Run(context.Background()))
}

// TestRun_ConsumeError 锁消费错误包装透传。
func TestRun_ConsumeError(t *testing.T) {
	testutil.ObserverLogger(t)
	c := &OrderConsumer{group: &fakeGroup{err: errors.New("broker down")}, topic: "order-events"}
	require.ErrorContains(t, c.Run(context.Background()), "broker down")
}

// TestCleanup_FakeRunnerNoop 锁假 processRunner 时清理为空操作（不 panic）。
func TestCleanup_FakeRunnerNoop(t *testing.T) {
	testutil.ObserverLogger(t)
	h := &fakeHandler{}
	c := newConsumer(t, okProcess(), &fakeClaimer{first: true}, h.Handle, &fakePublisher{})
	require.NotPanics(t, func() { c.Cleanup(context.Background()) })
}

// TestHandleMessage_UndecodablePayload 锁损坏 payload：WARN + 提交丢弃。
func TestHandleMessage_UndecodablePayload(t *testing.T) {
	testutil.ObserverLogger(t)
	h := &fakeHandler{}
	c := newConsumer(t, okProcess(), &fakeClaimer{first: true}, h.Handle, &fakePublisher{})
	sess := &fakeSession{}
	msg := &sarama.ConsumerMessage{Topic: "order-events", Value: []byte("{broken"),
		Headers: []*sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte("order.completed")}}}

	c.handleMessage(context.Background(), sess, msg)
	require.Equal(t, 1, sess.marked)
}

// TestDecodeEvent_Fields 锁事件还原（缺字段由 handler 判 error）。
func TestDecodeEvent_Fields(t *testing.T) {
	raw := []byte(`{"order_id":"o-1","customer_id":"c-1","region_id":3,"items":[{"sku_id":"s-1","product_id":"p-1","category":"bone-china","pattern":"pat","qty":7}]}`)
	var meta map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &meta))
	ev := decodeEvent(meta)
	require.Equal(t, "o-1", ev.OrderID)
	require.Equal(t, uint32(3), ev.RegionID)
	require.Len(t, ev.Items, 1)
	require.Equal(t, uint32(7), ev.Items[0].Qty)
}

// TestGroupHandler_SetupCleanup 锁 handler 接口装配（Setup/Cleanup 为空操作）。
func TestGroupHandler_SetupCleanup(t *testing.T) {
	h := &groupHandler{c: &OrderConsumer{}}
	require.NoError(t, h.Setup(&fakeSession{}))
	require.NoError(t, h.Cleanup(&fakeSession{}))
}

// TestConsumeClaim_SessionDone 锁会话取消 → 消费循环退出。
func TestConsumeClaim_SessionDone(t *testing.T) {
	h := &fakeHandler{}
	c := newConsumer(t, okProcess(), &fakeClaimer{first: true}, h.Handle, &fakePublisher{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sess := &fakeSession{ctx: ctx}

	require.NoError(t, c.consumeClaim(ctx, sess, &fakeClaim{msgs: []*sarama.ConsumerMessage{}}))
}

// TestConsumeClaim_HandlerPath 锁 groupHandler.ConsumeClaim 装配（经 handler 直通消费循环）。
func TestConsumeClaim_HandlerPath(t *testing.T) {
	testutil.ObserverLogger(t)
	h := &fakeHandler{}
	c := newConsumer(t, okProcess(), &fakeClaimer{first: true}, h.Handle, &fakePublisher{})
	gh := &groupHandler{c: c}
	require.NoError(t, gh.ConsumeClaim(&fakeSession{}, &fakeClaim{msgs: []*sarama.ConsumerMessage{completedMsg("evt-1", nil)}}))
	require.Equal(t, 1, h.calls)
}

// TestClose 锁关闭透传。
func TestClose(t *testing.T) {
	c := &OrderConsumer{group: &fakeGroup{}}
	require.NoError(t, c.Close())
}

func TestHandleMessage_UsesActualConsumerGroup(t *testing.T) {
	pe := okProcess()
	c := newConsumer(t, pe, &fakeClaimer{first: true}, (&fakeHandler{}).Handle, &fakePublisher{})
	c.groupID = "product-svc-order-it"

	c.handleMessage(t.Context(), &fakeSession{}, completedMsg("evt-group", nil))
	require.Equal(t, "product-svc-order-it", pe.params.ConsumerGroup)
}
