//go:build integration

// Kafka 共享容器，以及测试用的投递 / 消费组读取、唯一 topic 辅助。

package integration

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

var (
	kafkaOnce sync.Once
	kafkaErr  error
	kafkaAddr string
)

// Kafka 启动官方 apache/kafka:4.2.0（KRaft 单节点；advertised.listeners 静态配置
// 须与宿主映射端口一致——固定空闲端口 + 显式 PortBinding）。
func Kafka(t *testing.T) string {
	t.Helper()
	kafkaOnce.Do(func() {
		ctx := context.Background()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			kafkaErr = err
			return
		}
		hostPort := l.Addr().(*net.TCPAddr).Port
		if cerr := l.Close(); cerr != nil {
			kafkaErr = fmt.Errorf("release probe port %d: %w", hostPort, cerr)
			return
		}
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
					network.MustParsePort("9092/tcp"): []network.PortBinding{{HostIP: netip.IPv4Unspecified(), HostPort: strconv.Itoa(hostPort)}},
				}
			},
			WaitingFor: wait.ForListeningPort("9092/tcp").WithStartupTimeout(180 * time.Second),
		}
		_, err = testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: req, Started: true,
		})
		if err != nil {
			kafkaErr = fmt.Errorf("start Kafka container on host port %d (可能被占用): %w", hostPort, err)
			return
		}
		kafkaAddr = fmt.Sprintf("localhost:%d", hostPort)
	})
	require.NoError(t, kafkaErr, "start Kafka container")
	return kafkaAddr
}

// produce 同步投递一条原始消息（供消费侧场景注入 order-events / user-events 事件）。
func produce(t *testing.T, addr, topic, key, eventType, body string) {
	t.Helper()
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Producer.Return.Successes = true
	producer, err := sarama.NewSyncProducer([]string{addr}, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = producer.Close() })

	_, _, err = producer.SendMessage(&sarama.ProducerMessage{
		Topic:   topic,
		Key:     sarama.StringEncoder(key),
		Value:   sarama.StringEncoder(body),
		Headers: []sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte(eventType)}},
	})
	require.NoError(t, err)
}

// newGroupReader 为测试创建一次性消费组读取 topic（读不到时按 timeout 返回已读集合）。
func newGroupReader(t *testing.T, addr, topic string) (read func(ctx context.Context, timeout time.Duration) []*sarama.ConsumerMessage, closeFn func() error) {
	t.Helper()
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Consumer.Offsets.Initial = sarama.OffsetOldest
	group, err := sarama.NewConsumerGroup([]string{addr}, fmt.Sprintf("itest-reader-%d", time.Now().UnixNano()), cfg)
	require.NoError(t, err)

	read = func(ctx context.Context, timeout time.Duration) []*sarama.ConsumerMessage {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var mu sync.Mutex
		var got []*sarama.ConsumerMessage
		handler := groupHandlerFunc(func(msg *sarama.ConsumerMessage) {
			mu.Lock()
			got = append(got, msg)
			mu.Unlock()
		})
		done := make(chan struct{})
		go func() {
			for {
				if err := group.Consume(ctx, []string{topic}, handler); err != nil {
					break
				}
				if ctx.Err() != nil {
					break
				}
			}
			close(done)
		}()
		<-done
		mu.Lock()
		defer mu.Unlock()
		return got
	}
	return read, group.Close
}

// groupHandlerFunc 收集消息的最简 ConsumerGroupHandler（手动 mark+commit）。
type groupHandlerFunc func(msg *sarama.ConsumerMessage)

func (h groupHandlerFunc) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (h groupHandlerFunc) Cleanup(sarama.ConsumerGroupSession) error { return nil }
func (h groupHandlerFunc) ConsumeClaim(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	for msg := range claim.Messages() {
		h(msg)
		session.MarkMessage(msg, "")
	}
	session.Commit()
	return nil
}

// uniqueTopic 每测试唯一 topic（Kafka 共享容器下隔离测试间串扰：
// 同组同 topic 的位点竞争与跨测试消息残留会破坏计数断言）。
func uniqueTopic(base string) string {
	return fmt.Sprintf("%s-itest-%d", base, time.Now().UnixNano())
}
