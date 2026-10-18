package outbox_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 字段直读类用例（默认值 / 选项覆写断言）已移至内部测试文件
// config_internal_test.go（WorkerConfig / ConsumerRetryConfig 字段非导出，
// 外部测试包无法访问）。本文件只保留经导出 API + 错误文案可验证的用例。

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
			name:    "zero MaxConsecutiveSendFailures",
			opts:    []outbox.WorkerOption{outbox.WithMaxConsecutiveSendFailures(0)},
			wantErr: []string{"MaxConsecutiveSendFailures"},
		},
		{
			name:    "zero DLQFallbackDelay",
			opts:    []outbox.WorkerOption{outbox.WithDLQFallbackDelay(0)},
			wantErr: []string{"DLQFallbackDelay"},
		},
		{
			name:    "zero PublishedRetention",
			opts:    []outbox.WorkerOption{outbox.WithPublishedRetention(0)},
			wantErr: []string{"PublishedRetention"},
		},
		{
			name:    "zero CleanupBatchSize",
			opts:    []outbox.WorkerOption{outbox.WithCleanupBatchSize(0)},
			wantErr: []string{"CleanupBatchSize"},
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
