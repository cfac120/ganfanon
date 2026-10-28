package kafkacheck_test

import (
	"context"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/health/kafkacheck"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockKafkaClient struct {
	brokers []*sarama.Broker
}

func (m *mockKafkaClient) Brokers() []*sarama.Broker { return m.brokers }

func TestChecker_Healthy(t *testing.T) {
	mockBroker := sarama.NewMockBroker(t, 0)
	defer mockBroker.Close()
	broker := sarama.NewBroker(mockBroker.Addr())
	cfg := sarama.NewConfig()
	cfg.Net.DialTimeout = 2 * time.Second
	cfg.Net.ReadTimeout = 2 * time.Second
	cfg.Net.WriteTimeout = 2 * time.Second
	err := broker.Open(cfg)
	require.NoError(t, err)
	defer func() { _ = broker.Close() }()

	client := &mockKafkaClient{brokers: []*sarama.Broker{broker}}
	checker := kafkacheck.NewChecker(client)
	err = checker.Check(context.Background())
	assert.NoError(t, err)
}

func TestChecker_NoBrokers(t *testing.T) {
	client := &mockKafkaClient{brokers: nil}
	checker := kafkacheck.NewChecker(client)
	err := checker.Check(context.Background())
	assert.EqualError(t, err, "kafka: no brokers")
}

// TestChecker_DisconnectedWithoutConnErr 锁定「有 broker 但 Connected() 返回
// (false, nil)」的兜底文案：sarama 的 Connected() 实现为 `return b.conn != nil, b.connErr`，
// 对**从未 Open 过**的 Broker 即返回 (false, nil)，该分支真实可达（无需时序构造）。
// 与 TestChecker_Disconnected 的带 connErr 形态区分：此时不得追加 ": %w" 后缀。
func TestChecker_DisconnectedWithoutConnErr(t *testing.T) {
	// 不调 Open()：broker 处于未连接且无 connErr 状态
	broker := sarama.NewBroker("127.0.0.1:1")
	client := &mockKafkaClient{brokers: []*sarama.Broker{broker}}

	checker := kafkacheck.NewChecker(client)
	err := checker.Check(context.Background())
	assert.EqualError(t, err, "kafka: no connected brokers",
		"无 connErr 时应只返回通用文案，不追加底层原因后缀")
}

func TestChecker_Disconnected(t *testing.T) {
	mockBroker := sarama.NewMockBroker(t, 0)
	addr := mockBroker.Addr()
	mockBroker.Close()

	broker := sarama.NewBroker(addr)
	cfg := sarama.NewConfig()
	cfg.Net.DialTimeout = 2 * time.Second
	cfg.Net.ReadTimeout = 2 * time.Second
	cfg.Net.WriteTimeout = 2 * time.Second
	err := broker.Open(cfg)
	require.NoError(t, err)
	defer func() { _ = broker.Close() }()

	client := &mockKafkaClient{brokers: []*sarama.Broker{broker}}
	checker := kafkacheck.NewChecker(client)
	err = checker.Check(context.Background())
	require.Error(t, err)
	// 通用文案 + broker 的底层原因（sarama Broker.Connected 返回的 connErr）都要保留
	assert.Contains(t, err.Error(), "kafka: no connected brokers")
	assert.Contains(t, err.Error(), "connection refused")
}
