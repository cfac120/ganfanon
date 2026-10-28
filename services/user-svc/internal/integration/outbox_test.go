//go:build integration
// +build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/outbox"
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
