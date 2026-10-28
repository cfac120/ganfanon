package outbox

import (
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/prometheus/client_golang/prometheus"
)

// WorkerConfig 定义 Outbox Worker 运行时配置。
// 字段全部非导出：包外唯一构造路径是 NewWorkerConfig（默认值内嵌 + 校验），
// 逐项定制经 WorkerOption；这保证包外拿到的配置必经校验，且校验后不可被
// 外部改坏（零值 WorkerConfig{} 字面量仍合法，NewWorker 侧保留兜底校验）。
type WorkerConfig struct {
	pollInterval        time.Duration
	batchSize           int
	maxAttempts         int
	baseRetryDelay      time.Duration
	maxRetryDelay       time.Duration
	kafkaBrokers        []string
	kafkaVersion        string
	tableName           string
	deadLetterTableName string
	metricsReg          prometheus.Registerer

	// maxConsecutiveSendFailures 批内连续投递失败的熔断阈值：达到即放弃本批剩余记录，
	// 留待下一轮 poll，避免 Kafka 故障期 BatchSize × Producer.Timeout 的串行阻塞
	// 拖垮优雅关闭。
	maxConsecutiveSendFailures int

	// dlqFallbackDelay 是移入死信失败后的兜底延迟：持久化 delivery_attempts 后
	// 把 next_retry_at 推迟该时长，防止 Worker 立即重试死信移入。
	dlqFallbackDelay time.Duration

	// publishedRetention 是已发布行（published_at IS NOT NULL）的保留期，
	// 到期由 Worker 每轮顺带批量删除（与 Kafka topic 保留期对齐，默认 7 天）。
	publishedRetention time.Duration

	// cleanupBatchSize 是每轮已发布行清理的单批删除上限（LIMIT N，分批幂等）。
	cleanupBatchSize int
}

// WorkerOption 是 WorkerConfig 的函数选项。
type WorkerOption func(*WorkerConfig)

// WithPollInterval 设置轮询间隔，默认 5s。
func WithPollInterval(d time.Duration) WorkerOption {
	return func(wc *WorkerConfig) { wc.pollInterval = d }
}

// WithBatchSize 设置每批处理数量，默认 100。
func WithBatchSize(n int) WorkerOption {
	return func(wc *WorkerConfig) { wc.batchSize = n }
}

// WithMaxAttempts 设置最大重试次数，默认 10。
func WithMaxAttempts(n int) WorkerOption {
	return func(wc *WorkerConfig) { wc.maxAttempts = n }
}

// WithBaseRetryDelay 设置基础重试延迟，默认 1s。
func WithBaseRetryDelay(d time.Duration) WorkerOption {
	return func(wc *WorkerConfig) { wc.baseRetryDelay = d }
}

// WithMaxRetryDelay 设置最大重试延迟，默认 30s。
func WithMaxRetryDelay(d time.Duration) WorkerOption {
	return func(wc *WorkerConfig) { wc.maxRetryDelay = d }
}

// WithKafkaBrokers 设置 Kafka broker 地址列表，默认 ["localhost:9094"]。
func WithKafkaBrokers(brokers ...string) WorkerOption {
	return func(wc *WorkerConfig) { wc.kafkaBrokers = brokers }
}

// WithKafkaVersion 设置 Kafka 版本，默认 "4.2.0"。
func WithKafkaVersion(v string) WorkerOption {
	return func(wc *WorkerConfig) { wc.kafkaVersion = v }
}

// WithTableName 设置 outbox 表名，默认 "outbox"。
func WithTableName(name string) WorkerOption {
	return func(wc *WorkerConfig) { wc.tableName = name }
}

// WithDeadLetterTableName 设置死信表名，默认 "outbox_dead_letter"。
func WithDeadLetterTableName(name string) WorkerOption {
	return func(wc *WorkerConfig) { wc.deadLetterTableName = name }
}

// WithMetricsRegisterer 注入自定义 Prometheus registry，默认 DefaultRegisterer。
func WithMetricsRegisterer(r prometheus.Registerer) WorkerOption {
	return func(wc *WorkerConfig) { wc.metricsReg = r }
}

// WithMaxConsecutiveSendFailures 设置批内连续投递失败的熔断阈值，默认 3。
func WithMaxConsecutiveSendFailures(n int) WorkerOption {
	return func(wc *WorkerConfig) { wc.maxConsecutiveSendFailures = n }
}

// WithDLQFallbackDelay 设置死信移入失败后的兜底延迟，默认 1h。
func WithDLQFallbackDelay(d time.Duration) WorkerOption {
	return func(wc *WorkerConfig) { wc.dlqFallbackDelay = d }
}

// WithPublishedRetention 设置已发布行保留期，默认 7 天（与 Kafka 保留期对齐）。
func WithPublishedRetention(d time.Duration) WorkerOption {
	return func(wc *WorkerConfig) { wc.publishedRetention = d }
}

// WithCleanupBatchSize 设置已发布行每轮清理的单批删除上限，默认 1000。
func WithCleanupBatchSize(n int) WorkerOption {
	return func(wc *WorkerConfig) { wc.cleanupBatchSize = n }
}

// NewWorkerConfig 创建 WorkerConfig，应用选项后校验。
// 无选项调用返回默认配置。字段非导出，这是包外的唯一构造路径。
func NewWorkerConfig(opts ...WorkerOption) (*WorkerConfig, error) {
	wc := &WorkerConfig{
		pollInterval:               5 * time.Second,
		batchSize:                  100,
		maxAttempts:                10,
		baseRetryDelay:             1 * time.Second,
		maxRetryDelay:              30 * time.Second,
		kafkaBrokers:               []string{"localhost:9094"},
		kafkaVersion:               "4.2.0",
		tableName:                  "outbox",
		deadLetterTableName:        "outbox_dead_letter",
		metricsReg:                 nil,
		maxConsecutiveSendFailures: 3,
		dlqFallbackDelay:           1 * time.Hour,
		publishedRetention:         7 * 24 * time.Hour,
		cleanupBatchSize:           1000,
	}
	for _, opt := range opts {
		opt(wc)
	}
	if err := wc.validate(); err != nil {
		return nil, fmt.Errorf("outbox: %w", err)
	}
	return wc, nil
}

// validate 校验配置，返回 nil 表示配置有效。各字段问题经 errors.Join 聚合，
// 调用方可用 errors.Is / Unwrap 逐项判定，不必解析拼接后的字符串。
// 错误文案以字段名标识（如 "invalid BatchSize"），供调用方按字段名匹配断言，
// 改名会破坏既有错误匹配。
func (wc *WorkerConfig) validate() error {
	var errs []error

	if len(wc.kafkaBrokers) == 0 {
		errs = append(errs, errors.New("invalid KafkaBrokers"))
	}
	if wc.kafkaVersion == "" {
		errs = append(errs, errors.New("invalid KafkaVersion"))
	}
	if wc.tableName == "" {
		errs = append(errs, errors.New("invalid TableName"))
	} else if !db.ValidTableName(wc.tableName) {
		errs = append(errs, fmt.Errorf("invalid TableName must match "+db.ValidTableNamePattern))
	}
	if wc.deadLetterTableName == "" {
		errs = append(errs, errors.New("invalid DeadLetterTableName"))
	} else if !db.ValidTableName(wc.deadLetterTableName) {
		errs = append(errs, fmt.Errorf("invalid DeadLetterTableName must match "+db.ValidTableNamePattern))
	}
	if wc.batchSize <= 0 {
		errs = append(errs, errors.New("invalid BatchSize (must be > 0)"))
	}
	if wc.maxAttempts <= 0 {
		errs = append(errs, errors.New("invalid MaxAttempts (must be > 0)"))
	}
	if wc.pollInterval <= 0 {
		errs = append(errs, errors.New("invalid PollInterval (must be > 0)"))
	}
	if wc.baseRetryDelay <= 0 {
		errs = append(errs, errors.New("invalid BaseRetryDelay (must be > 0)"))
	}
	if wc.maxRetryDelay <= 0 {
		errs = append(errs, errors.New("invalid MaxRetryDelay (must be > 0)"))
	}
	if wc.baseRetryDelay > wc.maxRetryDelay {
		errs = append(errs, errors.New("invalid BaseRetryDelay must be <= MaxRetryDelay"))
	}
	if wc.maxConsecutiveSendFailures <= 0 {
		errs = append(errs, errors.New("invalid MaxConsecutiveSendFailures (must be > 0)"))
	}
	if wc.dlqFallbackDelay <= 0 {
		errs = append(errs, errors.New("invalid DLQFallbackDelay (must be > 0)"))
	}
	if wc.publishedRetention <= 0 {
		errs = append(errs, errors.New("invalid PublishedRetention (must be > 0)"))
	}
	if wc.cleanupBatchSize <= 0 {
		errs = append(errs, errors.New("invalid CleanupBatchSize (must be > 0)"))
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

// ConsumerRetryConfig 定义 Kafka 消费端重试策略配置。
// 字段全部非导出：包外经 NewConsumerRetryConfig 构造（默认值 + 校验），
// 逐项定制经 ConsumerRetryOption；零值 ConsumerRetryConfig{} 允许存在，
// WithConsumerRetryConfig 对零值字段保留默认。
type ConsumerRetryConfig struct {
	maxAttempts int
	baseDelay   time.Duration
	maxDelay    time.Duration
}

// ConsumerRetryOption 是 ConsumerRetryConfig 的函数选项。
type ConsumerRetryOption func(*ConsumerRetryConfig)

// WithRetryMaxAttempts 设置最大尝试次数（含首次调用），默认 5。
func WithRetryMaxAttempts(n int) ConsumerRetryOption {
	return func(cc *ConsumerRetryConfig) { cc.maxAttempts = n }
}

// WithBaseDelay 设置基础重试延迟，默认 1s。
func WithBaseDelay(d time.Duration) ConsumerRetryOption {
	return func(cc *ConsumerRetryConfig) { cc.baseDelay = d }
}

// WithMaxDelay 设置最大重试延迟，默认 30s。
func WithMaxDelay(d time.Duration) ConsumerRetryOption {
	return func(cc *ConsumerRetryConfig) { cc.maxDelay = d }
}

// NewConsumerRetryConfig 创建 ConsumerRetryConfig，应用选项后校验。
// 无选项调用返回默认配置。
func NewConsumerRetryConfig(opts ...ConsumerRetryOption) (*ConsumerRetryConfig, error) {
	cc := &ConsumerRetryConfig{
		maxAttempts: 5,
		baseDelay:   1 * time.Second,
		maxDelay:    30 * time.Second,
	}
	for _, opt := range opts {
		opt(cc)
	}
	if err := cc.validate(); err != nil {
		return nil, fmt.Errorf("outbox: %w", err)
	}
	return cc, nil
}

// validate 校验配置，返回 nil 表示配置有效。各字段问题经 errors.Join 聚合。
// 错误文案以字段名标识（如 "invalid MaxAttempts"），供调用方按字段名匹配断言，
// 改名会破坏既有错误匹配。
func (cc *ConsumerRetryConfig) validate() error {
	var errs []error

	if cc.maxAttempts <= 0 {
		errs = append(errs, errors.New("invalid MaxAttempts (must be > 0)"))
	}
	if cc.baseDelay <= 0 {
		errs = append(errs, errors.New("invalid BaseDelay (must be > 0)"))
	}
	if cc.maxDelay <= 0 {
		errs = append(errs, errors.New("invalid MaxDelay (must be > 0)"))
	}
	if cc.baseDelay > cc.maxDelay {
		errs = append(errs, errors.New("invalid BaseDelay must be <= MaxDelay"))
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}
