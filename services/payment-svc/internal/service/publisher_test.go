package service

import (
	"encoding/json"
	"testing"

	"github.com/IBM/sarama"
	"github.com/IBM/sarama/mocks"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

// expectCaptured 让 mock 捕获 SendMessage 的消息供事后断言（sarama v1.50.3 mocks API）。
func expectCaptured(t *testing.T) (*mocks.SyncProducer, **sarama.ProducerMessage) {
	t.Helper()
	var got *sarama.ProducerMessage
	mp := mocks.NewSyncProducer(t, nil)
	mp.ExpectSendMessageWithMessageCheckerFunctionAndSucceed(func(msg *sarama.ProducerMessage) error {
		got = msg
		return nil
	})
	return mp, &got
}

// TestPublisher_Publish JSON 序列化 + event_type header + key=order_id；
// 已有 event_id 保留、空值兜底生成（PAY13 / §2.2）。
func TestPublisher_Publish(t *testing.T) {
	t.Run("已有 event_id 保留", func(t *testing.T) {
		mp, gotPtr := expectCaptured(t)
		pub := NewKafkaPublisher(mp, "payment-events")
		evt := newPaymentEvent(&model.Transaction{OrderID: "o1", PaymentNo: "P", Amount: "1.00", CurrencyCode: "USD"})
		evt.EventID = "fixed-id"
		require.NoError(t, pub.Publish(t.Context(), EventTypeClosed, "o1", evt))

		got := *gotPtr
		require.NotNil(t, got)
		var decoded PaymentEvent
		require.NoError(t, json.Unmarshal(mustBytes(t, got.Value), &decoded))
		assert.Equal(t, "fixed-id", decoded.EventID)
		assert.Equal(t, "o1", mustKey(t, got))
		assertHeader(t, got, "event_type", EventTypeClosed)
	})
	t.Run("空 event_id 兜底生成", func(t *testing.T) {
		mp, gotPtr := expectCaptured(t)
		pub := NewKafkaPublisher(mp, "payment-events")
		evt := PaymentEvent{OrderID: "o1", PaymentNo: "P", Amount: "1.00", CurrencyCode: "USD"}
		require.NoError(t, pub.Publish(t.Context(), EventTypeSucceeded, "o1", evt))

		got := *gotPtr
		require.NotNil(t, got)
		var decoded PaymentEvent
		require.NoError(t, json.Unmarshal(mustBytes(t, got.Value), &decoded))
		assert.NotEmpty(t, decoded.EventID, "空 event_id 应兜底生成（§2.2）")
	})
	t.Run("traceparent 头：ctx 带 span 时注入 W3C 链路头（OT4 / PAY13）", func(t *testing.T) {
		mp, gotPtr := expectCaptured(t)
		pub := NewKafkaPublisher(mp, "payment-events")
		evt := PaymentEvent{OrderID: "o1", EventID: "e1", Amount: "1.00", CurrencyCode: "USD"}
		sc := trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
			SpanID:     trace.SpanID{17, 18, 19, 20, 21, 22, 23, 24},
			TraceFlags: trace.FlagsSampled,
		})
		ctx := trace.ContextWithSpanContext(t.Context(), sc)
		require.NoError(t, pub.Publish(ctx, EventTypeClosed, "o1", evt))

		got := *gotPtr
		require.NotNil(t, got)
		assert.Regexp(t, `^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`, headerOf(t, got, "traceparent"),
			"必须复用 pkg/outbox 的 W3C 注入（不得自建 propagator）")
	})
}

func mustBytes(t *testing.T, enc sarama.Encoder) []byte {
	t.Helper()
	b, err := enc.Encode()
	require.NoError(t, err)
	return b
}

func mustKey(t *testing.T, msg *sarama.ProducerMessage) string {
	t.Helper()
	k, err := msg.Key.Encode()
	require.NoError(t, err)
	return string(k)
}

func assertHeader(t *testing.T, msg *sarama.ProducerMessage, key, want string) {
	t.Helper()
	for _, h := range msg.Headers {
		if string(h.Key) == key {
			assert.Equal(t, want, string(h.Value))
			return
		}
	}
	assert.Failf(t, "缺少 header", "key=%s", key)
}

// headerOf 返回指定 header 的值（不存在则测试失败）。
func headerOf(t *testing.T, msg *sarama.ProducerMessage, key string) string {
	t.Helper()
	for _, h := range msg.Headers {
		if string(h.Key) == key {
			return string(h.Value)
		}
	}
	assert.Failf(t, "缺少 header", "key=%s", key)
	return ""
}

// TestPublisher_SendFailure 发送失败原样返回错误（service 按 PAY13 仅 WARN）。
func TestPublisher_SendFailure(t *testing.T) {
	mp := mocks.NewSyncProducer(t, nil)
	mp.ExpectSendMessageAndFail(errBoom)
	pub := NewKafkaPublisher(mp, "payment-events")
	evt := PaymentEvent{OrderID: "o1", EventID: "e1", Amount: "1.00", CurrencyCode: "USD"}

	err := pub.Publish(t.Context(), EventTypeSucceeded, "o1", evt)
	require.Error(t, err)
	assert.ErrorIs(t, err, errBoom)
}

// TestPublisher_MarshalFailure 不可序列化 payload → 错误。
func TestPublisher_MarshalFailure(t *testing.T) {
	pub := NewKafkaPublisher(mocks.NewSyncProducer(t, nil), "payment-events")
	err := pub.Publish(t.Context(), EventTypeSucceeded, "o1", make(chan int))
	require.Error(t, err)
}
