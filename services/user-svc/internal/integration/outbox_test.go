//go:build integration
// +build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// kafkaMessage 是从消费回调传回主协程的最小断言载荷。
type kafkaMessage struct {
	topic   string
	key     string
	value   []byte
	headers map[string]string
}

// collectHandler 实现 sarama.ConsumerGroupHandler：把消息转发到 channel。
type collectHandler struct{ ch chan kafkaMessage }

func (h collectHandler) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (h collectHandler) Cleanup(sarama.ConsumerGroupSession) error { return nil }
func (h collectHandler) ConsumeClaim(sess sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	for msg := range claim.Messages() {
		headers := make(map[string]string, len(msg.Headers))
		for _, h := range msg.Headers {
			headers[string(h.Key)] = string(h.Value)
		}
		h2 := kafkaMessage{
			topic:   msg.Topic,
			key:     string(msg.Key),
			value:   msg.Value,
			headers: headers,
		}
		select {
		case h.ch <- h2:
		case <-sess.Context().Done():
			return nil
		}
		sess.MarkMessage(msg, "")
	}
	return nil
}

// startKafka 启动 apache/kafka 4.2 KRaft 单节点容器，返回宿主侧 broker 地址。
// 不用 testcontainers modules/kafka：其默认 confluent/local 镜像在国内镜像源不可达；
// 不用 bitnami/kafka：2025-08-28 起 Bitnami 从 Docker Hub 下架全部历史 tag（manifest
// unknown），旧镜像迁至 bitnamilegacy 且已停更。apache/kafka 为官方镜像，
// 与 docker-compose.infra.yml 的 Kafka 4.2 口径一致。advertised listener 必须指向宿主
// 映射端口（客户端从 metadata 取回），因此预先占一个宿主空闲端口并经 PortBindings 固定映射。
func startKafka(t *testing.T) []string {
	t.Helper()
	ctx := t.Context()

	// 占宿主空闲端口（释放后到容器绑定之间存在理论窗口，测试环境可接受）
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	hostPort := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())

	// 官方镜像 env 前缀为 KAFKA_（bitnami 为 KAFKA_CFG_）；单节点 KRaft 下
	// offsets/事务日志副本因子默认 1 即可，auto.create.topics 默认开启无需显式设置。
	req := testcontainers.ContainerRequest{
		Image:        "apache/kafka:4.2.0",
		ExposedPorts: []string{"9092/tcp"},
		Env: map[string]string{
			"KAFKA_NODE_ID":                                  "0",
			"KAFKA_PROCESS_ROLES":                            "broker,controller",
			"KAFKA_CONTROLLER_QUORUM_VOTERS":                 "0@localhost:9093",
			"KAFKA_LISTENERS":                                "PLAINTEXT://:9092,CONTROLLER://:9093",
			"KAFKA_ADVERTISED_LISTENERS":                     fmt.Sprintf("PLAINTEXT://localhost:%d", hostPort),
			"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":           "CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT",
			"KAFKA_CONTROLLER_LISTENER_NAMES":                "CONTROLLER",
			"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":         "1",
			"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
			"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
		},
		HostConfigModifier: func(hc *container.HostConfig) {
			hc.PortBindings = network.PortMap{
				network.MustParsePort("9092/tcp"): []network.PortBinding{{HostIP: netip.IPv4Unspecified(), HostPort: fmt.Sprintf("%d", hostPort)}},
			}
		},
		WaitingFor: wait.ForListeningPort("9092/tcp").WithStartupTimeout(120 * time.Second),
	}
	kc, err := testcontainers.GenericContainer(ctx,
		testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
	require.NoError(t, err, "start Kafka container")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = kc.Terminate(cleanupCtx)
	})

	return []string{fmt.Sprintf("localhost:%d", hostPort)}
}

// TestIntegration_OutboxWorker_PublishesEvents 验证 Outbox Worker 端到端投递：
// 改名事件经 service 同事务落 outbox（含 W3C trace context）→ Worker 轮询
// → 真实 Kafka 收到消息（topic user-events、event_type 双轨制映射为
// user.name.changed、traceparent 头注入）→ outbox 行 published_at 落时间。
func TestIntegration_OutboxWorker_PublishesEvents(t *testing.T) {
	skipIfShort(t)
	ctx := t.Context()

	// --- Kafka 容器（apache/kafka 4.2 KRaft 单节点，见 startKafka 选型说明）---
	brokers := startKafka(t)

	// --- 真实 MySQL：用户种子 + 改名事件经 service 同事务落 outbox ---
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	txFunc := newTxFunc(database)

	cust := baseUser(jwtx.RoleCustomer, "rename@example.com")
	userID := seedUserWithPassword(t, database, st, cust, "CustPass1")

	// 真实 span context：outbox.InsertRecord 经 TraceContextFromCtx 提取，
	// serializer 注入 traceparent 头（无 span 则 trace_context NULL、无头）
	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = tp.Shutdown(cleanupCtx)
	})
	otel.SetTracerProvider(tp)
	spanCtx, span := otel.Tracer("it").Start(ctx, "rename")
	defer span.End()

	customerSvc := service.NewCustomerService(st, txFunc)
	newName, err := customerSvc.UpdateUserName(spanCtx, userID, "Renamed Customer")
	require.NoError(t, err)
	assert.Equal(t, "Renamed Customer", newName)

	// outbox 行落库且待投递（published_at NULL）
	rows := queryOutbox(t, database, "UserNameChanged")
	require.Len(t, rows, 1)
	assert.Equal(t, userID, rows[0].AggregateID)

	// --- sarama 消费组：新组 + OffsetOldest，先订阅再等投递 ---
	saraCfg := sarama.NewConfig()
	saraCfg.Version = sarama.V3_6_0_0
	saraCfg.Consumer.Offsets.Initial = sarama.OffsetOldest
	group, err := sarama.NewConsumerGroup(brokers, "it-user-svc-test", saraCfg)
	require.NoError(t, err, "create sarama consumer group")
	t.Cleanup(func() { _ = group.Close() })

	msgCh := make(chan kafkaMessage, 4)
	consumeErr := make(chan error, 1)
	go func() {
		for ctx.Err() == nil {
			if err := group.Consume(ctx, []string{"user-events"}, collectHandler{ch: msgCh}); err != nil {
				if ctx.Err() == nil {
					consumeErr <- err
				}
				return
			}
		}
	}()

	// --- 启动 Worker：200ms 轮询，快速投递 ---
	serializer := outbox.NewDefaultSerializer("user-events", service.EventTypeMap)
	serializer.SetTraceInjector(outbox.InjectTraceHeader)
	workerCfg, err := outbox.NewWorkerConfig(
		outbox.WithKafkaBrokers(brokers...),
		// 默认 KafkaVersion "4.2.0" 与 apache/kafka:4.2.0 broker 对齐，无需显式设置；
		// sarama 协议协商向下兼容，低版本客户端连高版本 broker 亦安全。
		outbox.WithTableName("outbox"),
		outbox.WithPollInterval(200*time.Millisecond),
	)
	require.NoError(t, err)
	worker, err := outbox.NewWorker(database, serializer, *workerCfg)
	require.NoError(t, err)
	workerShutdown := worker.Start(ctx)
	t.Cleanup(func() { workerShutdown(10 * time.Second) })

	// --- 断言消息：双轨制 event_type + traceparent + payload ---
	var msg kafkaMessage
	select {
	case msg = <-msgCh:
	case err := <-consumeErr:
		t.Fatalf("consume user-events: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("timeout: 30s 内未消费到 user.name.changed 事件")
	}

	assert.Equal(t, "user-events", msg.topic)
	assert.Equal(t, userID, msg.key, "消息 key = aggregate_id")
	assert.Equal(t, "user.name.changed", msg.headers["event_type"],
		"PascalCase 必须映射为 dot.case 对外格式")
	assert.NotEmpty(t, msg.headers["traceparent"], "trace context 必须注入 W3C 头")

	var payload struct {
		UserID  string `json:"user_id"`
		NewName string `json:"new_name"`
	}
	require.NoError(t, json.Unmarshal(msg.value, &payload))
	assert.Equal(t, userID, payload.UserID)
	assert.Equal(t, "Renamed Customer", payload.NewName)

	// --- 断言投递落痕：published_at 由 Worker 回填 ---
	require.Eventually(t, func() bool {
		var publishedAt *time.Time
		err := database.QueryRowContext(ctx,
			"SELECT published_at FROM outbox WHERE id = ?", rows[0].ID).Scan(&publishedAt)
		return err == nil && publishedAt != nil
	}, 10*time.Second, 200*time.Millisecond, "outbox 行 published_at 必须回填")
}

// startMockKafka 用 sarama.MockBroker 承接 Worker 的元数据与投递请求，
// 使并发回归用例不依赖真实 Kafka 容器。
func startMockKafka(t *testing.T, topic string) []string {
	t.Helper()
	broker := sarama.NewMockBroker(t, 0)
	broker.SetHandlerByMap(map[string]sarama.MockResponse{
		"ApiVersionsRequest": sarama.NewMockApiVersionsResponse(t),
		"MetadataRequest": sarama.NewMockMetadataResponse(t).
			SetBroker(broker.Addr(), broker.BrokerID()).
			SetLeader(topic, 0, broker.BrokerID()),
		"InitProducerIDRequest": sarama.NewMockInitProducerIDResponse(t).
			SetProducerID(1).SetProducerEpoch(0).SetError(sarama.ErrNoError),
		"ProduceRequest": sarama.NewMockProduceResponse(t).
			SetError(topic, 0, sarama.ErrNoError),
	})
	t.Cleanup(func() { broker.Close() })
	return []string{broker.Addr()}
}

// TestIntegration_SupplierReview_ConcurrentWithOutboxClaim 锁定 E2E-DEF-004：
// Worker 对跨聚合待发布行的认领扫描，与审核事务同事务连续插入两条 Outbox 事件
// 并发执行时不得触发 MySQL 1213 死锁（本回归为真实 MySQL + 真实 Worker）。
func TestIntegration_SupplierReview_ConcurrentWithOutboxClaim(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	txFunc := newTxFunc(database)
	ctx := t.Context()

	// 迁移必须建成认领前序检查覆盖索引
	var idxCount int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.statistics
		 WHERE table_schema = DATABASE() AND table_name = 'outbox' AND index_name = 'idx_aggregate_pending'`).Scan(&idxCount))
	require.Positive(t, idxCount, "outbox 必须存在 idx_aggregate_pending 覆盖索引")

	// 预置大量跨聚合待发布行，给 Worker claim 制造跨聚合扫描压力
	for i := 0; i < 80; i++ {
		_, err := database.ExecContext(ctx,
			`INSERT INTO outbox (id, aggregate_id, event_type, payload, delivery_attempts, trace_context, created_at)
			 VALUES (?, ?, 'BacklogEvent', JSON_OBJECT('event_id', ?), 0,
			         JSON_OBJECT('traceparent', '00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01'), NOW(3))`,
			mustUUID(t), mustUUID(t), mustUUID(t))
		require.NoError(t, err)
	}

	// 预置待审核供应商，并发走 Review approve（同一事务插入 #32 + supplier.changed）
	const supplierCount = 16
	supplierIDs := make([]string, supplierCount)
	for i := range supplierIDs {
		u := baseUser(jwtx.RoleSupplier, fmt.Sprintf("review-race-%d@example.com", i))
		u.Status = model.UserStatusPendingReview
		supplierIDs[i] = seedUserWithPassword(t, database, st, u, "SupPass123")
	}

	brokers := startMockKafka(t, "user-events")
	serializer := outbox.NewDefaultSerializer("user-events", service.EventTypeMap)
	workerCfg, err := outbox.NewWorkerConfig(
		outbox.WithKafkaBrokers(brokers...),
		outbox.WithTableName("outbox"),
		outbox.WithPollInterval(time.Millisecond),
		outbox.WithBatchSize(40),
	)
	require.NoError(t, err)
	worker, err := outbox.NewWorker(database, serializer, *workerCfg)
	require.NoError(t, err)
	workerCtx, cancelWorker := context.WithCancel(ctx)
	shutdown := worker.Start(workerCtx)
	t.Cleanup(func() {
		cancelWorker()
		shutdown(5 * time.Second)
	})

	// 确认 Worker 已实际开始认领/投递积压行，再并发发起审核事务以形成锁竞争窗口
	require.Eventually(t, func() bool {
		var published int
		err := database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM outbox WHERE event_type = 'BacklogEvent' AND published_at IS NOT NULL`).Scan(&published)
		return err == nil && published > 0
	}, 5*time.Second, 5*time.Millisecond, "Worker 应已开始处理积压待发布行")

	supplierSvc := service.NewSupplierService(st, nil, txFunc)
	errs := make(chan error, supplierCount)
	var wg sync.WaitGroup
	for _, id := range supplierIDs {
		wg.Add(1)
		go func(supplierID string) {
			defer wg.Done()
			errs <- supplierSvc.Review(ctx, supplierID, "approve", "", "admin-1")
		}(id)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err, "Worker 认领与审核事务并发时不得返回锁竞争错误")
	}

	for _, id := range supplierIDs {
		var n int
		require.NoError(t, database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM outbox
			 WHERE aggregate_id = ? AND event_type IN ('UserSupplierReviewCompleted', 'UserSupplierChanged')`,
			id).Scan(&n))
		require.Equal(t, 2, n, "审核事务必须完整落库两条事件")
	}
	require.Eventually(t, func() bool {
		var pending int
		err := database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM outbox WHERE published_at IS NULL`).Scan(&pending)
		return err == nil && pending == 0
	}, 5*time.Second, 5*time.Millisecond, "待发布行应由 Worker 处理完毕")
}
