// config_internal_test.go 为内部测试文件（package outbox）：WorkerConfig /
// ConsumerRetryConfig 字段已非导出，默认值与选项覆写只能通过字段直读断言，
// 故从外部测试文件 config_test.go 移入此处。校验错误类用例仍留在外部文件
// （只依赖导出 API 与错误文案）。
package outbox

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// NewWorkerConfig 默认值：OUTBOX_POLL_INTERVAL 默认 5s，框架默认与之对齐
// （服务仍须显式注入）。
func TestNewWorkerConfig_Defaults(t *testing.T) {
	wc, err := NewWorkerConfig()
	require.NoError(t, err)

	assert.Equal(t, 5*time.Second, wc.pollInterval)
	assert.Equal(t, 100, wc.batchSize)
	assert.Equal(t, 10, wc.maxAttempts)
	assert.Equal(t, 1*time.Second, wc.baseRetryDelay)
	assert.Equal(t, 30*time.Second, wc.maxRetryDelay)
	assert.Equal(t, []string{"localhost:9094"}, wc.kafkaBrokers)
	assert.Equal(t, "4.2.0", wc.kafkaVersion)
	assert.Equal(t, "outbox", wc.tableName)
	assert.Equal(t, "outbox_dead_letter", wc.deadLetterTableName)
	assert.Equal(t, 3, wc.maxConsecutiveSendFailures)
	assert.Equal(t, 1*time.Hour, wc.dlqFallbackDelay)
	assert.Equal(t, 7*24*time.Hour, wc.publishedRetention)
	assert.Equal(t, 1000, wc.cleanupBatchSize)
}

// NewWorkerConfig 部分覆盖：显式设置的值生效，未设置的值保留默认。
func TestNewWorkerConfig_PartialOverride(t *testing.T) {
	wc, err := NewWorkerConfig(
		WithPollInterval(5*time.Second),
		WithBatchSize(50),
		WithTableName("custom_outbox"),
	)
	require.NoError(t, err)

	assert.Equal(t, 5*time.Second, wc.pollInterval)
	assert.Equal(t, 50, wc.batchSize)
	assert.Equal(t, "custom_outbox", wc.tableName)

	assert.Equal(t, 10, wc.maxAttempts)
	assert.Equal(t, 1*time.Second, wc.baseRetryDelay)
	assert.Equal(t, 30*time.Second, wc.maxRetryDelay)
	assert.Equal(t, []string{"localhost:9094"}, wc.kafkaBrokers)
	assert.Equal(t, "4.2.0", wc.kafkaVersion)
	assert.Equal(t, "outbox_dead_letter", wc.deadLetterTableName)
}

// NewWorkerConfig 全量覆盖：逐个选项注入后字段逐一对应。
func TestNewWorkerConfig_AllOptions(t *testing.T) {
	wc, err := NewWorkerConfig(
		WithPollInterval(2*time.Second),
		WithBatchSize(200),
		WithMaxAttempts(5),
		WithBaseRetryDelay(2*time.Second),
		WithMaxRetryDelay(60*time.Second),
		WithKafkaBrokers("kafka1:9092", "kafka2:9092"),
		WithKafkaVersion("3.6.0"),
		WithTableName("my_outbox"),
		WithDeadLetterTableName("my_dlq"),
	)
	require.NoError(t, err)

	assert.Equal(t, 2*time.Second, wc.pollInterval)
	assert.Equal(t, 200, wc.batchSize)
	assert.Equal(t, 5, wc.maxAttempts)
	assert.Equal(t, 2*time.Second, wc.baseRetryDelay)
	assert.Equal(t, 60*time.Second, wc.maxRetryDelay)
	assert.Equal(t, []string{"kafka1:9092", "kafka2:9092"}, wc.kafkaBrokers)
	assert.Equal(t, "3.6.0", wc.kafkaVersion)
	assert.Equal(t, "my_outbox", wc.tableName)
	assert.Equal(t, "my_dlq", wc.deadLetterTableName)
}

// NewConsumerRetryConfig 默认值。
func TestNewConsumerRetryConfig_Defaults(t *testing.T) {
	cc, err := NewConsumerRetryConfig()
	require.NoError(t, err)

	assert.Equal(t, 5, cc.maxAttempts)
	assert.Equal(t, 1*time.Second, cc.baseDelay)
	assert.Equal(t, 30*time.Second, cc.maxDelay)
}

// NewConsumerRetryConfig 部分覆盖：只设 maxAttempts，其余保留默认。
func TestNewConsumerRetryConfig_PartialOverride(t *testing.T) {
	cc, err := NewConsumerRetryConfig(
		WithRetryMaxAttempts(3),
	)
	require.NoError(t, err)

	assert.Equal(t, 3, cc.maxAttempts)
	assert.Equal(t, 1*time.Second, cc.baseDelay)
	assert.Equal(t, 30*time.Second, cc.maxDelay)
}

// NewConsumerRetryConfig 全量覆盖。
func TestNewConsumerRetryConfig_AllOptions(t *testing.T) {
	cc, err := NewConsumerRetryConfig(
		WithRetryMaxAttempts(10),
		WithBaseDelay(2*time.Second),
		WithMaxDelay(60*time.Second),
	)
	require.NoError(t, err)

	assert.Equal(t, 10, cc.maxAttempts)
	assert.Equal(t, 2*time.Second, cc.baseDelay)
	assert.Equal(t, 60*time.Second, cc.maxDelay)
}
