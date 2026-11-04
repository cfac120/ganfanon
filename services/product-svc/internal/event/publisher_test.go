package event

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"

	"github.com/IBM/sarama"
	"github.com/IBM/sarama/mocks"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
)

// spanCtx 注入合法 W3C span context（traceparent 头断言前提）。
func spanCtx() context.Context {
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef},
		SpanID:     trace.SpanID{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef},
		TraceFlags: trace.FlagsSampled,
	})
	return trace.ContextWithSpanContext(context.Background(), sc)
}

type capturedMsg struct {
	topic   string
	key     string
	headers []sarama.RecordHeader
	value   []byte
}

func newTestPublisher(t *testing.T, topic string, expect int) (*EventPublisher, *[]capturedMsg) {
	t.Helper()
	cfg := sarama.NewConfig()
	cfg.Producer.Return.Successes = true
	sp := mocks.NewSyncProducer(t, cfg)
	var captured []capturedMsg
	checker := func(m *sarama.ProducerMessage) error {
		key := ""
		if m.Key != nil {
			if b, err := m.Key.Encode(); err == nil {
				key = string(b)
			}
		}
		var val []byte
		if m.Value != nil {
			val, _ = m.Value.Encode()
		}
		captured = append(captured, capturedMsg{topic: m.Topic, key: key, headers: m.Headers, value: val})
		return nil
	}
	for range expect {
		sp.ExpectSendMessageWithMessageCheckerFunctionAndSucceed(checker)
	}
	return &EventPublisher{prod: sp, topic: topic}, &captured
}

// TestPublish_AddsEventIDAndHeaders 锁直发契约：topic=注入值、key=customer_id、
// header 含 event_type 与 traceparent、payload 顶层 event_id 非空且两次发布不同。
func TestPublish_AddsEventIDAndHeaders(t *testing.T) {
	p, sp := newTestPublisher(t, "coupon-events", 2)
	payload := coupon.CouponIssuedPayload{
		TargetUserIDs:    []string{"c-1"},
		CouponInstanceID: "i-1",
		CouponName:       "VIP",
		DiscountRate:     "0.05",
	}

	ctx := spanCtx()
	require.NoError(t, p.Publish(ctx, coupon.EventCouponIssued, "c-1", payload))
	require.NoError(t, p.Publish(ctx, coupon.EventCouponIssued, "c-1", payload))

	require.Len(t, *sp, 2)
	m1, m2 := (*sp)[0], (*sp)[1]
	require.Equal(t, "coupon-events", m1.topic)
	require.Equal(t, "c-1", m1.key)

	var hdrType, hdrTrace bool
	for _, h := range m1.headers {
		if string(h.Key) == "event_type" && string(h.Value) == coupon.EventCouponIssued {
			hdrType = true
		}
		if string(h.Key) == "traceparent" {
			hdrTrace = true
		}
	}
	require.True(t, hdrType, "event_type header")
	require.True(t, hdrTrace, "traceparent header")

	var body map[string]any
	require.NoError(t, json.Unmarshal(m1.value, &body))
	id1, ok := body["event_id"].(string)
	require.True(t, ok)
	require.NotEmpty(t, id1)

	var body2 map[string]any
	require.NoError(t, json.Unmarshal(m2.value, &body2))
	id2 := body2["event_id"].(string)
	require.NotEqual(t, id1, id2, "两次发布 event_id 不同")
}

// TestPublish_PreservesExistingEventID 锁 §2.2：payload 已带顶层 event_id 原样保留
// （#25 复用持久化 expiry_event_id 的前提，PR10）。
func TestPublish_PreservesExistingEventID(t *testing.T) {
	p, sp := newTestPublisher(t, "coupon-events", 2)
	payload := coupon.CouponExpiringPayload{
		EventID:          "persisted-evt-1",
		TargetUserIDs:    []string{"c-1"},
		CouponInstanceID: "i-1",
		CouponName:       "VIP",
		DiscountRate:     "0.05",
	}
	require.NoError(t, p.Publish(t.Context(), coupon.EventCouponExpiring, "c-1", payload))

	var body map[string]any
	require.NoError(t, json.Unmarshal((*sp)[0].value, &body))
	require.Equal(t, "persisted-evt-1", body["event_id"], "已有 event_id 原样保留")
}

// TestPublish_MapPayloadEventIDInjected 锁 map payload 同样满足顶层 event_id 契约。
func TestPublish_MapPayloadEventIDInjected(t *testing.T) {
	p, sp := newTestPublisher(t, "coupon-events", 1)
	payload := map[string]any{"target_user_ids": []string{"c-1"}}
	require.NoError(t, p.Publish(spanCtx(), coupon.EventCouponIssued, "c-1", payload))

	var body map[string]any
	require.NoError(t, json.Unmarshal((*sp)[0].value, &body))
	require.NotEmpty(t, body["event_id"])
}

// TestPublish_SendError 锁发送失败透传（#26 WARN 不阻断、#25 不回写的调用方依据）。
func TestPublish_SendError(t *testing.T) {
	cfg := sarama.NewConfig()
	cfg.Producer.Return.Successes = true
	sp := mocks.NewSyncProducer(t, cfg)
	sp.ExpectSendMessageAndFail(errors.New("kafka down"))
	p := &EventPublisher{prod: sp, topic: "coupon-events"}

	err := p.Publish(spanCtx(), coupon.EventCouponIssued, "c-1", map[string]any{})
	require.ErrorContains(t, err, "kafka down")
}

// TestPublish_MarshalError 锁不可序列化 payload 报错（不 panic）。
func TestPublish_MarshalError(t *testing.T) {
	p, _ := newTestPublisher(t, "coupon-events", 0)
	err := p.Publish(spanCtx(), coupon.EventCouponIssued, "c-1", map[string]any{"ch": make(chan int)})
	require.ErrorContains(t, err, "marshal")
}

// TestPublisher_Close 锁关闭透传。
func TestPublisher_Close(t *testing.T) {
	cfg := sarama.NewConfig()
	sp := mocks.NewSyncProducer(t, cfg)
	p := &EventPublisher{prod: sp, topic: "t"}
	require.NoError(t, p.Close())
}

// TestNewPublisher_BrokerRejects 锁构造失败透传（本地监听拒绝连接，快速失败）。
func TestNewPublisher_BrokerRejects(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	_, err = NewPublisher([]string{ln.Addr().String()}, "coupon-events")
	require.Error(t, err)
}
