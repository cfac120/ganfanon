package outbox_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// =============================================================================
// NewWorkerConfig — 默认值
// =============================================================================

func TestNewWorkerConfig_Defaults(t *testing.T) {
	wc, err := outbox.NewWorkerConfig()
	require.NoError(t, err)

	assert.Equal(t, 1*time.Second, wc.PollInterval)
	assert.Equal(t, 100, wc.BatchSize)
	assert.Equal(t, 10, wc.MaxAttempts)
	assert.Equal(t, 1*time.Second, wc.BaseRetryDelay)
	assert.Equal(t, 30*time.Second, wc.MaxRetryDelay)
	assert.Equal(t, []string{"localhost:9094"}, wc.KafkaBrokers)
	assert.Equal(t, "4.2.0", wc.KafkaVersion)
	assert.Equal(t, "outbox", wc.TableName)
	assert.Equal(t, "outbox_dead_letter", wc.DeadLetterTableName)
}

// =============================================================================
// NewWorkerConfig — 部分覆盖
// =============================================================================

func TestNewWorkerConfig_PartialOverride(t *testing.T) {
	wc, err := outbox.NewWorkerConfig(
		outbox.WithPollInterval(5*time.Second),
		outbox.WithBatchSize(50),
		outbox.WithTableName("custom_outbox"),
	)
	require.NoError(t, err)

	// 显式设置的值
	assert.Equal(t, 5*time.Second, wc.PollInterval)
	assert.Equal(t, 50, wc.BatchSize)
	assert.Equal(t, "custom_outbox", wc.TableName)

	// 未设置的值保留默认
	assert.Equal(t, 10, wc.MaxAttempts)
	assert.Equal(t, 1*time.Second, wc.BaseRetryDelay)
	assert.Equal(t, 30*time.Second, wc.MaxRetryDelay)
	assert.Equal(t, []string{"localhost:9094"}, wc.KafkaBrokers)
	assert.Equal(t, "4.2.0", wc.KafkaVersion)
	assert.Equal(t, "outbox_dead_letter", wc.DeadLetterTableName)
}

// =============================================================================
// NewWorkerConfig — 全量覆盖
// =============================================================================

func TestNewWorkerConfig_AllOptions(t *testing.T) {
	wc, err := outbox.NewWorkerConfig(
		outbox.WithPollInterval(2*time.Second),
		outbox.WithBatchSize(200),
		outbox.WithMaxAttempts(5),
		outbox.WithBaseRetryDelay(2*time.Second),
		outbox.WithMaxRetryDelay(60*time.Second),
		outbox.WithKafkaBrokers("kafka1:9092", "kafka2:9092"),
		outbox.WithKafkaVersion("3.6.0"),
		outbox.WithTableName("my_outbox"),
		outbox.WithDeadLetterTableName("my_dlq"),
	)
	require.NoError(t, err)

	assert.Equal(t, 2*time.Second, wc.PollInterval)
	assert.Equal(t, 200, wc.BatchSize)
	assert.Equal(t, 5, wc.MaxAttempts)
	assert.Equal(t, 2*time.Second, wc.BaseRetryDelay)
	assert.Equal(t, 60*time.Second, wc.MaxRetryDelay)
	assert.Equal(t, []string{"kafka1:9092", "kafka2:9092"}, wc.KafkaBrokers)
	assert.Equal(t, "3.6.0", wc.KafkaVersion)
	assert.Equal(t, "my_outbox", wc.TableName)
	assert.Equal(t, "my_dlq", wc.DeadLetterTableName)
}

// =============================================================================
// NewWorkerConfig — 校验失败
// =============================================================================

func TestNewWorkerConfig_ValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		opts    []outbox.WorkerOption
		wantErr []string
	}{
		{
			name:    "empty KafkaBrokers",
			opts:    []outbox.WorkerOption{outbox.WithKafkaBrokers()},
			wantErr: []string{"KafkaBrokers"},
		},
		{
			name:    "empty KafkaVersion",
			opts:    []outbox.WorkerOption{outbox.WithKafkaVersion("")},
			wantErr: []string{"KafkaVersion"},
		},
		{
			name:    "empty TableName",
			opts:    []outbox.WorkerOption{outbox.WithTableName("")},
			wantErr: []string{"TableName"},
		},
		{
			name:    "empty DeadLetterTableName",
			opts:    []outbox.WorkerOption{outbox.WithDeadLetterTableName("")},
			wantErr: []string{"DeadLetterTableName"},
		},
		{
			name:    "zero BatchSize",
			opts:    []outbox.WorkerOption{outbox.WithBatchSize(0)},
			wantErr: []string{"BatchSize"},
		},
		{
			name:    "negative BatchSize",
			opts:    []outbox.WorkerOption{outbox.WithBatchSize(-1)},
			wantErr: []string{"BatchSize"},
		},
		{
			name:    "zero MaxAttempts",
			opts:    []outbox.WorkerOption{outbox.WithMaxAttempts(0)},
			wantErr: []string{"MaxAttempts"},
		},
		{
			name:    "negative MaxAttempts",
			opts:    []outbox.WorkerOption{outbox.WithMaxAttempts(-1)},
			wantErr: []string{"MaxAttempts"},
		},
		{
			name:    "zero PollInterval",
			opts:    []outbox.WorkerOption{outbox.WithPollInterval(0)},
			wantErr: []string{"PollInterval"},
		},
		{
			name:    "zero BaseRetryDelay",
			opts:    []outbox.WorkerOption{outbox.WithBaseRetryDelay(0)},
			wantErr: []string{"BaseRetryDelay"},
		},
		{
			name:    "zero MaxRetryDelay",
			opts:    []outbox.WorkerOption{outbox.WithMaxRetryDelay(0)},
			wantErr: []string{"MaxRetryDelay"},
		},
		{
			name: "BaseRetryDelay > MaxRetryDelay",
			opts: []outbox.WorkerOption{
				outbox.WithBaseRetryDelay(10 * time.Second),
				outbox.WithMaxRetryDelay(5 * time.Second),
			},
			wantErr: []string{"BaseRetryDelay must be <= MaxRetryDelay"},
		},
		{
			name: "multiple invalid fields",
			opts: []outbox.WorkerOption{
				outbox.WithKafkaBrokers(),
				outbox.WithBatchSize(-1),
			},
			wantErr: []string{"KafkaBrokers", "BatchSize"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := outbox.NewWorkerConfig(tt.opts...)
			require.Error(t, err, "expected error for %s", tt.name)
			for _, substr := range tt.wantErr {
				assert.Contains(t, err.Error(), substr,
					"error should contain %q", substr)
			}
		})
	}
}

func TestNewWorkerConfig_AllInvalid(t *testing.T) {
	// 空选项但手动设所有字段为无效——NewWorkerConfig 入口保证默认值有效，
	// 这里验证：传入多个零值选项会累积报出所有问题
	_, err := outbox.NewWorkerConfig(
		outbox.WithKafkaBrokers(),
		outbox.WithKafkaVersion(""),
		outbox.WithTableName(""),
		outbox.WithBatchSize(0),
		outbox.WithMaxAttempts(0),
	)
	require.Error(t, err)

	errMsg := err.Error()
	required := []string{"KafkaBrokers", "KafkaVersion", "TableName", "BatchSize", "MaxAttempts"}
	found := 0
	for _, field := range required {
		if strings.Contains(errMsg, field) {
			found++
		}
	}
	assert.GreaterOrEqual(t, found, 3, "multiple missing fields should be reported, got: %s", errMsg)
}

// =============================================================================
// NewConsumerRetryConfig — 默认值
// =============================================================================

func TestNewConsumerRetryConfig_Defaults(t *testing.T) {
	cc, err := outbox.NewConsumerRetryConfig()
	require.NoError(t, err)

	assert.Equal(t, 5, cc.MaxAttempts)
	assert.Equal(t, 1*time.Second, cc.BaseDelay)
	assert.Equal(t, 30*time.Second, cc.MaxDelay)
}

// =============================================================================
// NewConsumerRetryConfig — 部分覆盖
// =============================================================================

func TestNewConsumerRetryConfig_PartialOverride(t *testing.T) {
	cc, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(3),
	)
	require.NoError(t, err)

	assert.Equal(t, 3, cc.MaxAttempts)
	assert.Equal(t, 1*time.Second, cc.BaseDelay)
	assert.Equal(t, 30*time.Second, cc.MaxDelay)
}

// =============================================================================
// NewConsumerRetryConfig — 全量覆盖
// =============================================================================

func TestNewConsumerRetryConfig_AllOptions(t *testing.T) {
	cc, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(10),
		outbox.WithBaseDelay(2*time.Second),
		outbox.WithMaxDelay(60*time.Second),
	)
	require.NoError(t, err)

	assert.Equal(t, 10, cc.MaxAttempts)
	assert.Equal(t, 2*time.Second, cc.BaseDelay)
	assert.Equal(t, 60*time.Second, cc.MaxDelay)
}

// =============================================================================
// NewConsumerRetryConfig — 校验失败
// =============================================================================

func TestNewConsumerRetryConfig_ValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		opts    []outbox.ConsumerRetryOption
		wantErr []string
	}{
		{
			name:    "zero MaxRetries",
			opts:    []outbox.ConsumerRetryOption{outbox.WithRetryMaxAttempts(0)},
			wantErr: []string{"MaxAttempts"},
		},
		{
			name:    "negative MaxRetries",
			opts:    []outbox.ConsumerRetryOption{outbox.WithRetryMaxAttempts(-1)},
			wantErr: []string{"MaxAttempts"},
		},
		{
			name:    "zero BaseDelay",
			opts:    []outbox.ConsumerRetryOption{outbox.WithBaseDelay(0)},
			wantErr: []string{"BaseDelay"},
		},
		{
			name:    "zero MaxDelay",
			opts:    []outbox.ConsumerRetryOption{outbox.WithMaxDelay(0)},
			wantErr: []string{"MaxDelay"},
		},
		{
			name: "BaseDelay > MaxDelay",
			opts: []outbox.ConsumerRetryOption{
				outbox.WithBaseDelay(10 * time.Second),
				outbox.WithMaxDelay(5 * time.Second),
			},
			wantErr: []string{"BaseDelay must be <= MaxDelay"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := outbox.NewConsumerRetryConfig(tt.opts...)
			require.Error(t, err, "expected error for %s", tt.name)
			for _, substr := range tt.wantErr {
				assert.Contains(t, err.Error(), substr,
					"error should contain %q", substr)
			}
		})
	}
}
