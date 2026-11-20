//go:build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/service"
	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// startConsumers 启动两个消费组（测试作用域内运行；组件⑤ handler 全链）。
// topic 每测试唯一（共享 Kafka 容器下隔离位点竞争与消息残留）。
func startConsumers(t *testing.T, app *testApp, kafkaAddr string) (orderTopic, userTopic string) {
	t.Helper()
	orderTopic, userTopic = uniqueTopic("order-events"), uniqueTopic("user-events")
	orderC, err := consumer.NewOrderConsumer([]string{kafkaAddr}, orderTopic, app.pe, consumer.OrderHandlers{
		Confirmed: app.svc.HandleOrderConfirmed,
		Cancelled: app.svc.HandleOrderCancelled,
	})
	require.NoError(t, err)
	userC, err := consumer.NewUserConsumer([]string{kafkaAddr}, userTopic, app.pe, consumer.UserHandlers{
		SupplierChanged: app.svc.HandleSupplierChanged,
		TagChanged:      app.svc.HandleSupplierTagChanged,
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = orderC.Run(ctx) }()
	go func() { _ = userC.Run(ctx) }()
	t.Cleanup(func() { cancel(); _ = orderC.Close(); _ = userC.Close() })
	return orderTopic, userTopic
}

// TestReplicaConsumption — S5/S22 副本消费闭环：增量单行、full snapshot 替换（含空 tags）、
// 旧事件重放后最新快照自愈；重复事件不重复副作用。
func TestReplicaConsumption(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)
	kafkaAddr := Kafka(t)
	_, userTopic := startConsumers(t, app, kafkaAddr)

	t.Run("增量标签事件：单行 upsert 与删除", func(t *testing.T) {
		produce(t, kafkaAddr, userTopic, "u1", service.EventSupplierTagChanged,
			`{"event_id":"evt-t1","supplier_id":"u1","category":"porcelain","quality_standard":3}`)
		waitFor(t, "tag upserted", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM supplier_tags WHERE supplier_id = 'u1' AND category = 'porcelain' AND quality_standard = 3`) == 1
		})
		produce(t, kafkaAddr, userTopic, "u1", service.EventSupplierTagChanged,
			`{"event_id":"evt-t2","supplier_id":"u1","category":"porcelain","quality_standard":null}`)
		waitFor(t, "tag deleted", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM supplier_tags WHERE supplier_id = 'u1' AND category = 'porcelain'`) == 0
		})
	})

	t.Run("full_snapshot 替换（含空 tags）与自愈", func(t *testing.T) {
		produce(t, kafkaAddr, userTopic, "u2", service.EventSupplierChanged,
			`{"event_id":"evt-s1","supplier_id":"u2","name":"甲厂","status":"active","full_snapshot":true,"tags":[{"category":"porcelain","quality_standard":2},{"category":"glass","quality_standard":1}]}`)
		waitFor(t, "snapshot applied", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM supplier_tags WHERE supplier_id = 'u2'`) == 2
		})
		require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM suppliers WHERE supplier_id = 'u2'`))

		// 旧快照重放（仅 porcelain）→ 暂时回滚；最新快照（空 tags）→ 自愈为无标签
		produce(t, kafkaAddr, userTopic, "u2", service.EventSupplierChanged,
			`{"event_id":"evt-s-old","supplier_id":"u2","name":"甲厂","status":"active","full_snapshot":true,"tags":[{"category":"porcelain","quality_standard":2}]}`)
		waitFor(t, "old snapshot replayed", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM supplier_tags WHERE supplier_id = 'u2'`) == 1
		})
		produce(t, kafkaAddr, userTopic, "u2", service.EventSupplierChanged,
			`{"event_id":"evt-s-new","supplier_id":"u2","name":"甲厂","status":"active","full_snapshot":true,"tags":[]}`)
		waitFor(t, "self-healed", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM supplier_tags WHERE supplier_id = 'u2'`) == 0
		})
	})

	t.Run("重复事件不重复副作用（inbox 幂等）", func(t *testing.T) {
		produce(t, kafkaAddr, userTopic, "u3", service.EventSupplierTagChanged,
			`{"event_id":"evt-t3","supplier_id":"u3","category":"stoneware","quality_standard":4}`)
		waitFor(t, "first apply", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM supplier_tags WHERE supplier_id = 'u3'`) == 1
		})
		produce(t, kafkaAddr, userTopic, "u3", service.EventSupplierTagChanged,
			`{"event_id":"evt-t3","supplier_id":"u3","category":"stoneware","quality_standard":4}`)
		// 同 key 屏障确保重复事件已处理完成，避免已存在的 processed_events 行让等待提前成功。
		produce(t, kafkaAddr, userTopic, "u3", service.EventSupplierTagChanged,
			`{"event_id":"evt-t3-barrier","supplier_id":"u3-barrier","category":"stoneware","quality_standard":4}`)
		waitFor(t, "replay barrier consumed", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM processed_events WHERE event_id = 'evt-t3-barrier'`) == 1
		})
		require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM supplier_tags WHERE supplier_id = 'u3'`))
		require.EqualValues(t, 0, countRows(t, database, `SELECT COUNT(*) FROM consumer_dead_letter WHERE event_id = 'evt-t3'`))
	})
}

// TestConsumerDeadLetter — 非法事件 5 次重试耗尽 → consumer_dead_letter + kafka_dlq_total 递增；
// 后续消息仍正常处理（GC16 / OB7）。
func TestConsumerDeadLetter(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	reg := prometheus.NewRegistry()
	cm := outbox.NewConsumerMetrics(reg)
	retryCfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(5),
		outbox.WithBaseDelay(10*time.Millisecond),
		outbox.WithMaxDelay(20*time.Millisecond),
	)
	require.NoError(t, err)
	pe, err := outbox.NewProcessedEvents(database,
		outbox.WithConsumerRetryConfig(*retryCfg), outbox.WithConsumerMetrics(cm))
	require.NoError(t, err)
	app := newTestApp(t, database)
	app.pe = pe
	kafkaAddr := Kafka(t)
	orderTopic, _ := startConsumers(t, app, kafkaAddr)

	produce(t, kafkaAddr, orderTopic, "o-bad", service.EventOrderConfirmed,
		`{"event_id":"evt-bad","order_id":"o-bad","categories":["porcelain"],"quality_standard":1,"items":[{"product_name":"杯子","spec":"350ml"}]}`) // 缺 qty → 非法
	waitFor(t, "dead-lettered", func() bool {
		return countRows(t, database, `SELECT COUNT(*) FROM consumer_dead_letter WHERE event_id = 'evt-bad'`) == 1
	})
	require.EqualValues(t, 1, promtest.ToFloat64(cm.KafkaDLQTotal.WithLabelValues("sourcing-svc-order", orderTopic)),
		"kafka_dlq_total 仅在死信落库后递增")

	// 同一 topic、同一 sourcing-svc-order 消费组的后续消息必须继续处理。
	produce(t, kafkaAddr, orderTopic, "o-good", service.EventOrderConfirmed,
		confirmedBody(t, "o-good", 1, "sales-1", []string{model.MaterialPorcelain}))
	waitFor(t, "subsequent order message processed", func() bool {
		return countRows(t, database, `SELECT COUNT(*) FROM sourcing_requests WHERE order_id = 'o-good'`) == 1
	})
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM processed_events WHERE event_id = 'evt-o-good'`))
}

// TestPublishDeadLetterReplay — 发布侧死信（OB5 / OR20 ④）：Kafka 不可达 → 重试耗尽移入
// outbox_dead_letter；停服期间重复 replay 均 200 幂等、不新增 outbox、不重复 Kafka；
// Kafka 恢复后 worker 投递且消费端只收到一条。
func TestPublishDeadLetterReplay(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)
	kafkaAddr := Kafka(t)

	// 失败注入：worker 构造后停 Kafka（NewWorker 构造期要求 broker 可达，
	// 投递失败只能靠构造后停容器；恢复后 KafkaStart 等元数据就绪）。

	// 以寻源生成写入一条真实 #7（直接调 service，不经 Kafka 消费）
	seedSupplier(t, database, "u1", "甲厂", "active", [2]any{model.MaterialPorcelain, 1})
	ev := model.OrderConfirmedEvent{
		EventID: "evt-dl", OrderID: "o-dl", SalesID: strP("sales-1"),
		Categories: []string{model.MaterialPorcelain}, QualityStandard: intP(1),
		Items: []model.ConfirmedItem{{ProductName: "杯子", Spec: "350ml", Qty: intP(10)}},
	}
	require.NoError(t, db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return app.svc.HandleOrderConfirmed(context.Background(), tx, ev)
	}))

	// 集成用短重试参数 worker（生产参数由组件⑨注入 NewOutboxWorker）。
	sourcingTopic := uniqueTopic("sourcing-events")
	shortWorker := newShortWorker(t, database, kafkaAddr, sourcingTopic)
	KafkaStop(t) // 构造后停 Kafka → 投递必败
	ctx, cancel := context.WithCancel(context.Background())
	shutdown := shortWorker.Start(ctx)
	t.Cleanup(func() { shutdown(5 * time.Second); cancel() })

	waitForLong(t, "publish dead-lettered", func() bool {
		return countRows(t, database, `SELECT COUNT(*) FROM outbox_dead_letter WHERE original_id IS NOT NULL`) == 1
	})

	// 停服期间重复 replay：均 200 幂等、不新增 outbox
	res1, err := app.svc.ReplayDeadLetter(context.Background(), "sa1", deadLetterID(t, database))
	require.NoError(t, err)
	res2, err := app.svc.ReplayDeadLetter(context.Background(), "sa1", deadLetterID(t, database))
	require.NoError(t, err)
	require.Equal(t, res1, res2)
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = (SELECT aggregate_id FROM outbox_dead_letter LIMIT 1)`),
		"重复重放不新增 outbox 行（撞原 id 唯一键）")

	// Kafka 恢复后 worker 投递：消费端恰好一条
	shutdown(5 * time.Second)
	cancel()
	KafkaStart(t)
	recoverWorker := newShortWorker(t, database, kafkaAddr, sourcingTopic)
	rctx, rcancel := context.WithCancel(context.Background())
	rshutdown := recoverWorker.Start(rctx)
	defer func() { rshutdown(5 * time.Second); rcancel() }()
	read, closeFn := newGroupReader(t, kafkaAddr, sourcingTopic)
	defer func() { _ = closeFn() }()
	msgs := read(context.Background(), 15*time.Second)
	require.Len(t, msgs, 1, "恢复后只投递一次（含重放幂等）")
	require.Equal(t, "sourcing.published", headerOf(msgs[0], "event_type"), "Kafka header 为 dot.case（EventTypeMap 映射）")
}

// TestPublishDeadLetterReplayUsesCurrentQueueOrder — 死信重放是新的入队尝试：
// 保留原 event_id，但使用新的 created_at；既有待投递后继不得被重放行重新堵在队尾。
func TestPublishDeadLetterReplayUsesCurrentQueueOrder(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)
	kafkaAddr := Kafka(t)
	aggregateID := "agg-replay-order"
	eventA, eventB := "evt-replay-a", "evt-replay-b"
	originalCreated := time.Date(2026, 11, 1, 0, 0, 0, 123_000_000, time.UTC)
	laterCreated := originalCreated.Add(time.Minute)

	_, err := database.ExecContext(context.Background(),
		`INSERT INTO outbox_dead_letter (id, original_id, aggregate_id, event_type, payload, delivery_attempts, original_created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"dl-replay-order", eventA, aggregateID, "SourcingPublished",
		mustJSON(t, map[string]string{"event_id": eventA, "sourcing_id": aggregateID}), 3, originalCreated)
	require.NoError(t, err)
	_, err = database.ExecContext(context.Background(),
		`INSERT INTO outbox (id, aggregate_id, event_type, payload, delivery_attempts, created_at) VALUES (?, ?, ?, ?, 0, ?)`,
		eventB, aggregateID, "SourcingQuoteDeadline",
		mustJSON(t, map[string]string{"event_id": eventB, "sourcing_id": aggregateID}), laterCreated)
	require.NoError(t, err)

	result, err := app.svc.ReplayDeadLetter(context.Background(), "sa1", "dl-replay-order")
	require.NoError(t, err)
	require.True(t, result.Replayed)
	var replayedCreated time.Time
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT created_at FROM outbox WHERE id = ?`, eventA).Scan(&replayedCreated))
	require.Greater(t, replayedCreated, laterCreated, "重放须以当前时间入队，不得恢复原始业务时序")

	sourcingTopic := uniqueTopic("sourcing-events")
	worker := newShortWorker(t, database, kafkaAddr, sourcingTopic)
	workerCtx, workerCancel := context.WithCancel(context.Background())
	shutdown := worker.Start(workerCtx)
	defer func() { shutdown(5 * time.Second); workerCancel() }()
	read, closeFn := newGroupReader(t, kafkaAddr, sourcingTopic)
	defer func() { _ = closeFn() }()
	msgs := read(context.Background(), 15*time.Second)
	require.Len(t, msgs, 2)
	require.Equal(t, eventB, eventIDOf(t, msgs[0]), "既有待投递后继先于重放行投递")
	require.Equal(t, eventA, eventIDOf(t, msgs[1]), "重放行保留原 event_id 并按新时间随后投递")
}

// TestOutboxOrdering — OB4/DoD3：同聚合多条事件按 (created_at,id) 到达；
// 前序失败期间后继不被认领；前序耗尽入死信并删除后，后继获得认领并按序投递。
func TestOutboxOrdering(t *testing.T) {
	SkipIfShort(t)
	testutil.BubbleSafeLogger(t) // worker goroutine 经 logger.L() 输出（全局 logger 必须就位）
	database := DB(t)
	kafkaAddr := Kafka(t)

	t.Run("同聚合顺序到达（两 worker 并发）", func(t *testing.T) {
		sourcingTopic := uniqueTopic("sourcing-events") // 子测试各自唯一 topic（避免读串前序子测试消息）
		insertOutboxRow(t, database, "evt-a", "agg-1", "SourcingPublished")
		insertOutboxRow(t, database, "evt-b", "agg-1", "SourcingQuoteDeadline")
		insertOutboxRow(t, database, "evt-c", "agg-1", "SourcingReviewStarted")

		w1 := newShortWorker(t, database, kafkaAddr, sourcingTopic)
		w2 := newShortWorker(t, database, kafkaAddr, sourcingTopic)
		ctx, cancel := context.WithCancel(context.Background())
		sh1, sh2 := w1.Start(ctx), w2.Start(ctx)
		defer func() { sh1(5 * time.Second); sh2(5 * time.Second); cancel() }()

		read, closeFn := newGroupReader(t, kafkaAddr, sourcingTopic)
		defer func() { _ = closeFn() }()
		msgs := read(context.Background(), 15*time.Second)
		require.Len(t, msgs, 3)
		for i, want := range []string{"evt-a", "evt-b", "evt-c"} {
			require.Equal(t, want, eventIDOf(t, msgs[i]), "同聚合按 (created_at,id) 顺序到达")
		}
	})

	t.Run("前序失败期间后继不被认领；死信删除后按序继续", func(t *testing.T) {
		sourcingTopic := uniqueTopic("sourcing-events")
		insertOutboxRow(t, database, "evt-d", "agg-2", "SourcingPublished")
		insertOutboxRow(t, database, "evt-e", "agg-2", "SourcingPublished")

		w := newShortWorker(t, database, kafkaAddr, sourcingTopic)
		KafkaStop(t) // 构造后停 Kafka：前序投递必败
		ctx, cancel := context.WithCancel(context.Background())
		shutdown := w.Start(ctx)

		waitForLong(t, "evt-d dead-lettered", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM outbox_dead_letter WHERE original_id = 'evt-d'`) == 1
		})
		require.EqualValues(t, 0, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE id = 'evt-e' AND published_at IS NOT NULL`),
			"前序未发布/未删除期间后继不得越过（聚合前序护栏）")

		// 删除前序死信行 → 后继获得认领（换真实地址 worker 投递）
		_, err := database.ExecContext(context.Background(), `DELETE FROM outbox_dead_letter WHERE original_id = 'evt-d'`)
		require.NoError(t, err)
		shutdown(5 * time.Second)
		cancel()
		KafkaStart(t)

		recoverWorker := newShortWorker(t, database, kafkaAddr, sourcingTopic)
		rctx, rcancel := context.WithCancel(context.Background())
		rshutdown := recoverWorker.Start(rctx)
		defer func() { rshutdown(5 * time.Second); rcancel() }()

		read, closeFn := newGroupReader(t, kafkaAddr, sourcingTopic)
		defer func() { _ = closeFn() }()
		msgs := read(context.Background(), 15*time.Second)
		require.Len(t, msgs, 1, "死信删除放行后仅后继投递")
		require.Equal(t, "evt-e", eventIDOf(t, msgs[0]))
	})
}

// --- 辅助 ---

// newShortWorker 短重试参数 worker（集成场景收敛用；生产参数由组件⑨注入）。
func newShortWorker(t *testing.T, database *sql.DB, kafkaAddr, topic string) *outbox.Worker {
	t.Helper()
	serializer := outbox.NewDefaultSerializer(topic, service.EventTypeMap)
	cfg, err := outbox.NewWorkerConfig(
		outbox.WithKafkaBrokers(kafkaAddr),
		outbox.WithPollInterval(100*time.Millisecond),
		outbox.WithBatchSize(5),
		outbox.WithKafkaVersion("4.2.0"),
		outbox.WithMaxAttempts(3),
		outbox.WithBaseRetryDelay(50*time.Millisecond),
		outbox.WithMaxRetryDelay(100*time.Millisecond),
		outbox.WithDLQFallbackDelay(50*time.Millisecond),
	)
	require.NoError(t, err)
	w, err := outbox.NewWorker(database, serializer, *cfg)
	require.NoError(t, err)
	return w
}

// insertOutboxRow 直插 outbox 行（顺序场景用：同毫秒 created_at + 有序 id）。
func insertOutboxRow(t *testing.T, database *sql.DB, id, aggregateID, eventType string) {
	t.Helper()
	payload := mustJSON(t, map[string]string{"event_id": id, "sourcing_id": aggregateID})
	_, err := database.ExecContext(context.Background(),
		`INSERT INTO outbox (id, aggregate_id, event_type, payload, delivery_attempts, created_at) VALUES (?, ?, ?, ?, 0, NOW(3))`,
		id, aggregateID, eventType, payload)
	require.NoError(t, err)
}

// eventIDOf 解析 payload 顶层 event_id。
func eventIDOf(t *testing.T, msg *sarama.ConsumerMessage) string {
	t.Helper()
	var meta map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(msg.Value, &meta))
	var id string
	require.NoError(t, json.Unmarshal(meta["event_id"], &id))
	return id
}

func headerOf(msg *sarama.ConsumerMessage, key string) string {
	for _, h := range msg.Headers {
		if string(h.Key) == key {
			return string(h.Value)
		}
	}
	return ""
}

func deadLetterID(t *testing.T, database *sql.DB) string {
	t.Helper()
	var id string
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT id FROM outbox_dead_letter LIMIT 1`).Scan(&id))
	return id
}
