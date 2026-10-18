package health_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/IBM/sarama"
	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMySQLChecker_Healthy(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectPing()

	checker := health.NewMySQLChecker(db)
	err = checker.Check(context.Background())
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMySQLChecker_Unhealthy(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectPing().WillReturnError(errors.New("connection refused"))

	checker := health.NewMySQLChecker(db)
	err = checker.Check(context.Background())
	assert.EqualError(t, err, "connection refused")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMySQLChecker_Name(t *testing.T) {
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	checker := health.NewMySQLChecker(db)
	assert.Equal(t, "mysql", checker.Name())
}

func TestRedisChecker_Healthy(t *testing.T) {
	s := miniredis.RunT(t)

	client := redis.NewClient(&redis.Options{Addr: s.Addr()})
	defer func() { _ = client.Close() }()

	checker := health.NewRedisChecker(client)
	err := checker.Check(context.Background())
	assert.NoError(t, err)
}

func TestRedisChecker_Unhealthy(t *testing.T) {
	s := miniredis.RunT(t)
	addr := s.Addr()
	s.Close()

	client := redis.NewClient(&redis.Options{Addr: addr})
	defer func() { _ = client.Close() }()

	checker := health.NewRedisChecker(client)
	err := checker.Check(context.Background())
	assert.Error(t, err)
}

func TestRedisChecker_Name(t *testing.T) {
	s := miniredis.RunT(t)
	defer s.Close()

	client := redis.NewClient(&redis.Options{Addr: s.Addr()})
	defer func() { _ = client.Close() }()

	checker := health.NewRedisChecker(client)
	assert.Equal(t, "redis", checker.Name())
}

type mockKafkaClient struct {
	brokers []*sarama.Broker
}

func (m *mockKafkaClient) Brokers() []*sarama.Broker { return m.brokers }

func TestKafkaChecker_Healthy(t *testing.T) {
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
	checker := health.NewKafkaChecker(client)
	err = checker.Check(context.Background())
	assert.NoError(t, err)
}

func TestKafkaChecker_NoBrokers(t *testing.T) {
	client := &mockKafkaClient{brokers: nil}
	checker := health.NewKafkaChecker(client)
	err := checker.Check(context.Background())
	assert.EqualError(t, err, "kafka: no brokers")
}

// TestKafkaChecker_DisconnectedWithoutConnErr 锁定「有 broker 但 Connected() 返回
// (false, nil)」的兜底文案：sarama 的 Connected() 实现为 `return b.conn != nil, b.connErr`，
// 对**从未 Open 过**的 Broker 即返回 (false, nil)，该分支真实可达（无需时序构造）。
// 与 TestKafkaChecker_Disconnected 的带 connErr 形态区分：此时不得追加 ": %w" 后缀。
func TestKafkaChecker_DisconnectedWithoutConnErr(t *testing.T) {
	// 不调 Open()：broker 处于未连接且无 connErr 状态
	broker := sarama.NewBroker("127.0.0.1:1")
	client := &mockKafkaClient{brokers: []*sarama.Broker{broker}}

	checker := health.NewKafkaChecker(client)
	err := checker.Check(context.Background())
	assert.EqualError(t, err, "kafka: no connected brokers",
		"无 connErr 时应只返回通用文案，不追加底层原因后缀")
}

func TestKafkaChecker_Disconnected(t *testing.T) {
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
	checker := health.NewKafkaChecker(client)
	err = checker.Check(context.Background())
	require.Error(t, err)
	// 通用文案 + broker 的底层原因（sarama Broker.Connected 返回的 connErr）都要保留
	assert.Contains(t, err.Error(), "kafka: no connected brokers")
	assert.Contains(t, err.Error(), "connection refused")
}
