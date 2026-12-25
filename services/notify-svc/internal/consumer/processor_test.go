package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	"go.uber.org/zap/zapcore"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// procStore 是消费端所需持久化面的替身（内嵌接口，未覆写即 panic）。
type procStore struct {
	store.Store
	processed     map[string]bool
	markCalls     []string
	insertDLFn    func(context.Context, *model.DeadLetter) (bool, error)
	deadLetters   []model.DeadLetter
	isProcessedFn func(context.Context, string) (bool, error)
}

func (s *procStore) IsProcessed(ctx context.Context, id string) (bool, error) {
	if s.isProcessedFn != nil {
		return s.isProcessedFn(ctx, id)
	}
	return s.processed[id], nil
}

func (s *procStore) MarkProcessed(_ context.Context, id, _ string) (bool, error) {
	s.markCalls = append(s.markCalls, id)
	if s.processed == nil {
		s.processed = map[string]bool{}
	}
	first := !s.processed[id]
	s.processed[id] = true
	return first, nil
}

func (s *procStore) InsertDeadLetter(ctx context.Context, d *model.DeadLetter) (bool, error) {
	s.deadLetters = append(s.deadLetters, *d)
	if s.insertDLFn != nil {
		return s.insertDLFn(ctx, d)
	}
	return false, nil
}

// recordingHandler 记录调用序列与收到的 Event。
type recordingHandler struct {
	calls    []service.Event
	failN    int // 前 N 次失败
	failErr  error
	degraded bool
}

func (h *recordingHandler) HandleEvent(_ context.Context, ev service.Event) (bool, error) {
	h.calls = append(h.calls, ev)
	if len(h.calls) <= h.failN {
		if h.failErr != nil {
			return false, h.failErr
		}
		return false, errors.New("handler failed")
	}
	return h.degraded, nil
}

// commitRecorder 记录 commit 与其他动作的先后顺序。
type commitRecorder struct{ seq []string }

func (c *commitRecorder) add(s string) { c.seq = append(c.seq, s) }

func newProcessor(t *testing.T, st store.Store, h Handler, sleeps *[]time.Duration) (*Processor, *outbox.ConsumerMetrics) {
	t.Helper()
	cm := outbox.NewConsumerMetrics(prometheus.NewRegistry())
	opts := []Option{
		WithGroupEvents(map[string]map[string]bool{
			GroupOrder: {"order.deposit.paid": true, "order.bl.generated": true},
		}),
		WithNow(func() time.Time { return time.UnixMilli(1764115200000).UTC() }),
		WithRand(func() float64 { return 0.1 }),
	}
	if sleeps != nil {
		opts = append(opts, WithSleep(func(_ context.Context, d time.Duration) bool {
			*sleeps = append(*sleeps, d)
			return true
		}))
	} else {
		opts = append(opts, WithSleep(func(context.Context, time.Duration) bool { return true }))
	}
	return NewProcessor(st, h, cm, opts...), cm
}

func msgWith(eventType, eventID string) Message {
	payload, _ := json.Marshal(map[string]any{"event_id": eventID, "target_user_ids": []string{"u1"}})
	m := Message{Topic: "t-order", Value: payload}
	if eventType != "" {
		m.Headers = []sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte(eventType)}}
	}
	return m
}

// TestProcessor_CommitWithoutHandling — OB7：非目标事件 / 缺头 / 缺 event_id /
// 已处理一律 commit 且 handler 0 次（坏消息不得阻塞位点）。
func TestProcessor_CommitWithoutHandling(t *testing.T) {
	cases := []struct {
		name     string
		msg      Message
		group    string
		seed     map[string]bool
		wantWarn bool
	}{
		{"not_in_group_set", msgWith("order.shipped", "e1"), GroupOrder, nil, false},
		{"missing_event_type", msgWith("", "e1"), GroupOrder, nil, true},
		{"missing_event_id", Message{Topic: "t-order", Value: []byte(`{"target_user_ids":[]}`),
			Headers: []sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte("order.deposit.paid")}}}, GroupOrder, nil, true},
		{"undecodable_payload", Message{Topic: "t-order", Value: []byte(`not json`),
			Headers: []sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte("order.deposit.paid")}}}, GroupOrder, nil, true},
		{"already_processed", msgWith("order.deposit.paid", "e1"), GroupOrder, map[string]bool{"e1": true}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			st := &procStore{processed: c.seed}
			h := &recordingHandler{}
			p, _ := newProcessor(t, st, h, nil)
			rec := &commitRecorder{}
			err := p.Process(context.Background(), c.msg, c.group, func() error { rec.add("commit"); return nil })
			require.NoError(t, err)
			require.Equal(t, []string{"commit"}, rec.seq, "须 commit 推进位点")
			require.Empty(t, h.calls, "handler 不得被调用")
			require.Empty(t, st.markCalls)
			require.Empty(t, st.deadLetters)
			if c.wantWarn {
				require.NotEmpty(t, obs.FilterLevelExact(zapcore.WarnLevel).All())
			}
		})
	}
}

// TestProcessor_SuccessOrder — OB7：成功 → MarkProcessed → commit（顺序不可颠倒）。
func TestProcessor_SuccessOrder(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &procStore{}
	h := &recordingHandler{}
	p, _ := newProcessor(t, st, h, nil)
	rec := &commitRecorder{}
	st.markCalls = nil
	err := p.Process(context.Background(), msgWith("order.deposit.paid", "e1"), GroupOrder,
		func() error { rec.add("commit"); return nil })
	require.NoError(t, err)
	require.Len(t, h.calls, 1)
	require.False(t, h.calls[0].Replay, "首次消费必须 Replay=false（N20 分流判据）")
	require.Equal(t, "e1", h.calls[0].ID)
	require.Equal(t, "order.deposit.paid", h.calls[0].Type)
	require.Equal(t, "t-order", h.calls[0].Topic)
	require.Equal(t, GroupOrder, h.calls[0].Group)
	require.Equal(t, []string{"e1"}, st.markCalls)
	require.Equal(t, []string{"commit"}, rec.seq)
	require.Empty(t, st.deadLetters)
}

// TestProcessor_RetryThenSuccess — OB7：两次失败后成功 → handler 3 次、Sleep 2 次、
// 退避递增且先抖动后 clamp（终值 ≤30s）。
func TestProcessor_RetryThenSuccess(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &procStore{}
	h := &recordingHandler{failN: 2}
	var sleeps []time.Duration
	p, _ := newProcessor(t, st, h, &sleeps)
	err := p.Process(context.Background(), msgWith("order.deposit.paid", "e1"), GroupOrder,
		func() error { return nil })
	require.NoError(t, err)
	require.Len(t, h.calls, 3, "首调 + 2 重试")
	require.Len(t, sleeps, 2)
	require.GreaterOrEqual(t, sleeps[1], sleeps[0], "退避递增")
	// 抖动因子 = 1 + 0.2×rand；rand 固定 0.1 → ×1.02：1s→1.02s、2s→2.04s
	require.Equal(t, 1020*time.Millisecond, sleeps[0])
	require.Equal(t, 2040*time.Millisecond, sleeps[1])
	require.Empty(t, st.deadLetters)
}

// TestProcessor_BackoffClamp — 先抖动后 clamp：任何 attempt 的终值 ≤30s。
func TestProcessor_BackoffClamp(t *testing.T) {
	for attempt := 1; attempt <= 10; attempt++ {
		for _, r := range []float64{0, 0.1, 0.2} {
			got := backoff(attempt, func() float64 { return r })
			require.LessOrEqual(t, got, 30*time.Second, "attempt=%d rand=%v", attempt, r)
			require.Greater(t, got, time.Duration(0))
		}
	}
	require.Equal(t, 30*time.Second, backoff(6, func() float64 { return 0.2 }), "1s<<5=32s ×1.2 → clamp 30s")
	require.Equal(t, 1*time.Second, backoff(1, func() float64 { return 0 }))
}

// TestProcessor_ExhaustedDeadLetter — OB7 / GC52：5 次耗尽 → 死信落盘 → 指标 +1 →
// 审计 dead_letter（user_id=-）→ commit（终态落盘后才 commit）。
func TestProcessor_ExhaustedDeadLetter(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	st := &procStore{}
	h := &recordingHandler{failN: 100}
	var sleeps []time.Duration
	p, cm := newProcessor(t, st, h, &sleeps)
	rec := &commitRecorder{}
	err := p.Process(context.Background(), msgWith("order.deposit.paid", "e1"), GroupOrder,
		func() error { rec.add("commit"); return nil })
	require.NoError(t, err, "耗尽后仍须 commit，不阻塞后续消费")
	require.Len(t, h.calls, 5, "恰 5 次尝试")
	require.Len(t, sleeps, 4)
	require.Len(t, st.deadLetters, 1)
	dl := st.deadLetters[0]
	require.Equal(t, "e1", dl.EventID)
	require.Equal(t, "order.deposit.paid", dl.EventType)
	require.Equal(t, "t-order", dl.Topic)
	require.Equal(t, GroupOrder, dl.ConsumerGroup)
	require.Equal(t, 5, dl.RetryCount)
	require.NotEmpty(t, dl.ID, "应用层 UUID v4 主键（GC27）")
	require.NotNil(t, dl.ErrorMessage)
	require.Equal(t, float64(1), promtest.ToFloat64(cm.KafkaDLQTotal.WithLabelValues(GroupOrder, "t-order")))
	require.Equal(t, []string{"commit"}, rec.seq)
	require.Empty(t, st.markCalls, "失败不得标记已处理")

	audits := obs.FilterMessage("audit_failure").All()
	var found bool
	for _, a := range audits {
		if a.ContextMap()["action"] == "dead_letter" {
			found = true
			require.Equal(t, "-", a.ContextMap()["user_id"])
			require.Equal(t, "dead_letter:"+dl.ID, a.ContextMap()["resource"])
			require.Equal(t, "failed", a.ContextMap()["result"])
		}
	}
	require.True(t, found, "须落 dead_letter 审计")
}

// TestProcessor_DeadLetterPersistFailure — 死信落盘自身失败 → 返回 error 且**不 commit**
// （重投后再落，终态未落盘不得推进位点）。
func TestProcessor_DeadLetterPersistFailure(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &procStore{insertDLFn: func(context.Context, *model.DeadLetter) (bool, error) { return false, errBoom }}
	h := &recordingHandler{failN: 100}
	p, cm := newProcessor(t, st, h, nil)
	rec := &commitRecorder{}
	err := p.Process(context.Background(), msgWith("order.deposit.paid", "e1"), GroupOrder,
		func() error { rec.add("commit"); return nil })
	require.Error(t, err)
	require.Empty(t, rec.seq, "死信未落盘不得 commit")
	require.Equal(t, float64(0), promtest.ToFloat64(cm.KafkaDLQTotal.WithLabelValues(GroupOrder, "t-order")))
}

// TestProcessor_DuplicateDeadLetterTolerated — OB7：重投按 event_id 幂等，
// dup 容忍后仍计指标并 commit（不新增行）。
func TestProcessor_DuplicateDeadLetterTolerated(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &procStore{insertDLFn: func(context.Context, *model.DeadLetter) (bool, error) { return true, nil }}
	h := &recordingHandler{failN: 100}
	p, cm := newProcessor(t, st, h, nil)
	rec := &commitRecorder{}
	err := p.Process(context.Background(), msgWith("order.deposit.paid", "e1"), GroupOrder,
		func() error { rec.add("commit"); return nil })
	require.NoError(t, err)
	require.Equal(t, []string{"commit"}, rec.seq)
	require.Equal(t, float64(1), promtest.ToFloat64(cm.KafkaDLQTotal.WithLabelValues(GroupOrder, "t-order")))
}

// TestProcessor_MarkProcessedDuplicateTolerated — 重复键容忍：崩溃窗口重投不得报错。
func TestProcessor_MarkProcessedDuplicateTolerated(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &procStore{processed: map[string]bool{}}
	h := &recordingHandler{}
	p, _ := newProcessor(t, st, h, nil)
	require.NoError(t, p.Process(context.Background(), msgWith("order.deposit.paid", "e1"), GroupOrder, func() error { return nil }))
	// 第二次：IsProcessed 命中 → 不再执行 handler。
	require.NoError(t, p.Process(context.Background(), msgWith("order.deposit.paid", "e1"), GroupOrder, func() error { return nil }))
	require.Len(t, h.calls, 1)
}

// TestProcessor_NoPayloadOrURLInLogs — N19：重试 / 耗尽的 WARN 与死信 ErrorMessage
// 不得含 payload 原文与 bl_download_url。
func TestProcessor_NoPayloadOrURLInLogs(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	payload := `{"event_id":"e-bl","bl_download_url":"http://rustfs:9000/bl.pdf?X-Amz-Signature=supersecret"}`
	m := Message{Topic: "t-order", Value: []byte(payload),
		Headers: []sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte("order.bl.generated")}}}
	st := &procStore{}
	h := &recordingHandler{failN: 100, failErr: errors.New("attachment: HTTP 403")}
	p, _ := newProcessor(t, st, h, nil)
	require.NoError(t, p.Process(context.Background(), m, GroupOrder, func() error { return nil }))
	require.Len(t, st.deadLetters, 1)
	require.NotNil(t, st.deadLetters[0].ErrorMessage)
	require.NotContains(t, *st.deadLetters[0].ErrorMessage, "supersecret")
	for _, e := range obs.All() {
		require.NotContains(t, e.Message, "supersecret")
		for _, v := range e.ContextMap() {
			if s, ok := v.(string); ok {
				require.NotContains(t, s, "supersecret")
				require.NotContains(t, s, "bl.pdf")
			}
		}
	}
}

// TestProcessor_TraceHeaders — OT4：入口先经 outbox.ContextFromTraceHeaders 恢复 parent span。
func TestProcessor_TraceHeaders(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &procStore{}
	h := &recordingHandler{}
	p, _ := newProcessor(t, st, h, nil)
	m := msgWith("order.deposit.paid", "e1")
	m.Headers = append(m.Headers, sarama.RecordHeader{
		Key: []byte("traceparent"), Value: []byte("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"),
	})
	require.NoError(t, p.Process(context.Background(), m, GroupOrder, func() error { return nil }))
	require.Len(t, h.calls, 1)
}

// TestProcessor_DeadLetterStoresDocumentAndTrace — OR20 ④ / OB7：死信行 payload 落为**子文档**
// （事件 JSON 的 MongoDB 等效形态，整数保真），trace_context 落为 W3C JSON 子文档
// （与 pkg/outbox 的 trace_context 同款）；消息无 traceparent 头时为 nil（NULL）。
func TestProcessor_DeadLetterStoresDocumentAndTrace(t *testing.T) {
	payload := `{"event_id":"e1","target_user_ids":["u1"],"qty":3,"big":9007199254740993}`
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	recorder := installProcessorSpanRecorder(t)

	run := func(t *testing.T, withTrace bool) model.DeadLetter {
		testutil.ObserverLogger(t)
		st := &procStore{}
		p, _ := newProcessor(t, st, &recordingHandler{failN: 100}, nil)
		m := msgWith("order.deposit.paid", "e1")
		m.Value = []byte(payload)
		if withTrace {
			m.Headers = append(m.Headers, sarama.RecordHeader{Key: []byte("traceparent"), Value: []byte(tp)})
		}
		require.NoError(t, p.Process(context.Background(), m, GroupOrder, func() error { return nil }))
		require.Len(t, st.deadLetters, 1)
		return st.deadLetters[0]
	}

	t.Run("with_traceparent", func(t *testing.T) {
		recorder.Reset()
		dl := run(t, true)
		// payload：子文档，经 JSON 往返与原事件逐字段相等，且整数不被浮点化。
		raw, err := json.Marshal(dl.Payload)
		require.NoError(t, err)
		require.JSONEq(t, payload, string(raw))
		require.Contains(t, string(raw), `"big":9007199254740993`)
		// trace_context：W3C JSON 对象——traceparent 同值；消息无 tracestate 头则无该键。
		tr, err := json.Marshal(dl.TraceContext)
		require.NoError(t, err)
		require.JSONEq(t, `{"traceparent":"`+tp+`"}`, string(tr))
		span := requireProcessorConsumerSpan(t, recorder, "00f067aa0ba902b7")
		require.Equal(t, codes.Error, span.Status().Code)
		require.Equal(t, "consumer retry exhausted", span.Status().Description)
	})

	t.Run("without_traceparent_is_null", func(t *testing.T) {
		recorder.Reset()
		dl := run(t, false)
		raw, err := json.Marshal(dl.Payload)
		require.NoError(t, err)
		require.JSONEq(t, payload, string(raw))
		require.Nil(t, dl.TraceContext, "无链路 → NULL，不是空串")
		require.Empty(t, recorder.Ended(), "无有效父上下文不得创建根 span")
	})
}

// TestProcessor_LogMasksEmail — GC46：handler 错误可能带 SMTP 应答回显的收件人地址（PII）。
// 应用日志（非审计 core，无自动脱敏）落盘前须掩为 a***@b.com；
// 死信行 error_message 仍存原文供运维排障（它不进日志）。
func TestProcessor_LogMasksEmail(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	st := &procStore{}
	raw := errors.New("service: send email: smtp: RCPT TO: 550 5.1.1 <alice@example.com>: Recipient address rejected")
	p, _ := newProcessor(t, st, &recordingHandler{failN: 100, failErr: raw}, nil)
	require.NoError(t, p.Process(context.Background(), msgWith("order.deposit.paid", "e1"), GroupOrder, func() error { return nil }))

	var masked int
	for _, e := range obs.FilterLevelExact(zapcore.WarnLevel).All() {
		if e.Message != "consumer: handler failed, will retry" {
			continue
		}
		masked++
		got, ok := e.ContextMap()["error"].(string)
		require.True(t, ok, "error 字段须保留（键名不变，供排障）")
		require.NotContains(t, got, "alice@example.com", "应用日志不得留原始邮箱")
		require.Equal(t, logger.MaskEmail(raw.Error()), got)
	}
	require.Equal(t, maxAttempts, masked, "每次失败一条 WARN，全部脱敏")
	require.Len(t, st.deadLetters, 1)
	require.Equal(t, raw.Error(), *st.deadLetters[0].ErrorMessage, "死信 error_message 存原文")
}

var errBoom = errors.New("boom")

func TestProcessor_RetryBackoffInterruptedByContext(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &procStore{}
	h := &recordingHandler{failN: 100}
	p, _ := newProcessor(t, st, h, nil)
	p.sleep = sleepCtx
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	commits := 0

	err := p.Process(ctx, msgWith("order.deposit.paid", "e-cancel"), GroupOrder, func() error {
		commits++
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, h.calls, 1, "取消后不得继续重试")
	require.Zero(t, commits)
	require.Empty(t, st.deadLetters)
}
