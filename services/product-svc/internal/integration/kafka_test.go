//go:build integration
// +build integration

package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"database/sql"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/event"
	"github.com/cfac120/ganfanon/services/product-svc/internal/service"
)

// kafkaFixture 起一个真实消费闭环：producer + OrderConsumer + 单一 ProcessedEvents。
type kafkaFixture struct {
	t         *testing.T
	database  *sql.DB
	pe        *outbox.ProcessedEvents
	publisher *event.EventPublisher
	consumer  *consumer.OrderConsumer
	svc       *coupon.Service
	stop      func()
}

func newKafkaFixture(t *testing.T) *kafkaFixture {
	t.Helper()
	initContainers()
	require.NoError(t, containerErr)
	testutil.ObserverLogger(t)
	database := setupDB(t)
	_ = newRedis(t)

	pe, err := outbox.NewProcessedEvents(database)
	require.NoError(t, err)
	publisher, err := event.NewPublisher(kafkaAddrs, "coupon-events-it")
	require.NoError(t, err)

	bizLoc := service.ShanghaiLocation()
	txRunner := func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, database, fn)
	}
	svc := coupon.NewService(coupon.Deps{
		Store: cpnStoreForTest(database), RDB: newRedis(t),
		Publisher: publisher, Claim: pe, Tx: txRunner, Loc: bizLoc, Now: time.Now,
	})

	c, err := consumer.NewOrderConsumer(kafkaAddrs, "product-svc-order-it", "order-events-it", pe, svc.IssueByOrderCompleted, publisher)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = c.Close()
		_ = publisher.Close()
	})

	// 等消费组加入（首轮 Consume 会 rebalance）
	time.Sleep(2 * time.Second)
	return &kafkaFixture{t: t, database: database, pe: pe, publisher: publisher, consumer: c, svc: svc, stop: cancel}
}

func (f *kafkaFixture) publish(t *testing.T, topic, eventType string, body map[string]any) {
	t.Helper()
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Producer.RequiredAcks = sarama.WaitForAll
	cfg.Producer.Return.Successes = true
	prod, err := sarama.NewSyncProducer(kafkaAddrs, cfg)
	require.NoError(t, err)
	defer func() { _ = prod.Close() }()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	_, _, err = prod.SendMessage(&sarama.ProducerMessage{
		Topic: topic, Key: sarama.StringEncoder(body["customer_id"].(string)), Value: sarama.ByteEncoder(raw),
		Headers: []sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte(eventType)}},
	})
	require.NoError(t, err)
}

func (f *kafkaFixture) countInstances(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, f.database.QueryRow("SELECT COUNT(*) FROM coupon_instances").Scan(&n))
	return n
}

// TestKafka_OrderCompletedIssueOnce 锁消费闭环：事件 → 行内认领 + 发券；同 event_id 重投不重复发放。
func TestKafka_OrderCompletedIssueOnce(t *testing.T) {
	f := newKafkaFixture(t)
	// 先落一张 trigger 模板
	_, err := f.svc.CreateTemplate(context.Background(), coupon.TemplateCreateReq{
		Name: "KVIP", DiscountRate: "0.05",
		ValidFrom: time.Now().Add(-time.Hour), ValidTo: time.Now().Add(24 * time.Hour),
		ScheduleType: "none", TriggerType: "order_completed", TargetScope: "all_customer",
		Enabled: new(true),
	})
	require.NoError(t, err)

	body := map[string]any{
		"event_id": "kafka-evt-1", "order_id": "ko-1", "customer_id": "kc-1", "region_id": 1,
		"items": []map[string]any{{"sku_id": "ks-1", "product_id": "kp-1", "category": "bone-china", "pattern": "pat", "qty": 5}},
	}
	f.publish(t, "order-events-it", "order.completed", body)
	require.Eventually(t, func() bool { return f.countInstances(t) == 1 }, 15*time.Second, 200*time.Millisecond)

	// 重投同 event_id → 不重复发放
	f.publish(t, "order-events-it", "order.completed", body)
	time.Sleep(2 * time.Second)
	require.Equal(t, 1, f.countInstances(t), "同 event_id 重投不重复发放（processed_events 幂等）")
}

// TestKafka_OtherEventIgnoredAndMissingEventID 锁非 order.completed 忽略提交；空 event_id 提交丢弃不写死信。
func TestKafka_OtherEventIgnoredAndMissingEventID(t *testing.T) {
	f := newKafkaFixture(t)
	base := f.countInstances(t)

	f.publish(t, "order-events-it", "order.confirmed", map[string]any{
		"event_id": "kafka-evt-c", "order_id": "ko-c", "customer_id": "kc-c", "region_id": 1,
		"items": []map[string]any{{"sku_id": "ks-1", "product_id": "kp-1", "category": "bone-china", "pattern": "pat", "qty": 5}},
	})
	f.publish(t, "order-events-it", "order.completed", map[string]any{
		"order_id": "ko-x", "customer_id": "kc-x", "region_id": 1, "items": []map[string]any{},
	})
	time.Sleep(3 * time.Second)
	require.Equal(t, base, f.countInstances(t), "非 order.completed 与空 event_id 均不发券")

	var dlq int
	require.NoError(t, f.database.QueryRow(
		"SELECT COUNT(*) FROM consumer_dead_letter WHERE event_id = ''").Scan(&dlq))
	require.Equal(t, 0, dlq, "空 event_id 不写死信（OB7 提交丢弃）")
}

// TestKafka_BadPayloadDeadLetters 锁坏 payload 重试耗尽 → consumer_dead_letter 落行。
func TestKafka_BadPayloadDeadLetters(t *testing.T) {
	f := newKafkaFixture(t)
	// 缺 items 的行会令 handler 恒 error（GC16 重试 5 次耗尽入死信）
	f.publish(t, "order-events-it", "order.completed", map[string]any{
		"event_id": "kafka-evt-bad", "order_id": "ko-bad", "customer_id": "kc-bad", "region_id": 1,
	})
	var dlq int
	require.Eventually(t, func() bool {
		_ = f.database.QueryRow(
			"SELECT COUNT(*) FROM consumer_dead_letter WHERE event_id = 'kafka-evt-bad'").Scan(&dlq)
		return dlq == 1
	}, 30*time.Second, 500*time.Millisecond, "坏 payload 耗尽重试入消费死信")
}
