package outbox

import (
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/prometheus/client_golang/prometheus"
)

// WorkerConfig 定义 Outbox Worker 运行时配置。
// 通过 NewWorkerConfig() 创建，默认值内嵌，创建时自动校验。
type WorkerConfig struct {
	PollInterval        time.Duration
	BatchSize           int
	MaxAttempts         int
	BaseRetryDelay      time.Duration
	MaxRetryDelay       time.Duration
	KafkaBrokers        []string
	KafkaVersion        string
	TableName           string
	DeadLetterTableName string
	MetricsReg          prometheus.Registerer
}

// WorkerOption 是 WorkerConfig 的函数选项。
type WorkerOption func(*WorkerConfig)

// WithPollInterval 设置轮询间隔，默认 1s。
func WithPollInterval(d time.Duration) WorkerOption {
	return func(wc *WorkerConfig) { wc.PollInterval = d }
}

// WithBatchSize 设置每批处理数量，默认 100。
func WithBatchSize(n int) WorkerOption {
	return func(wc *WorkerConfig) { wc.BatchSize = n }
}

// WithMaxAttempts 设置最大重试次数，默认 10。
func WithMaxAttempts(n int) WorkerOption {
	return func(wc *WorkerConfig) { wc.MaxAttempts = n }
}

// WithBaseRetryDelay 设置基础重试延迟，默认 1s。
func WithBaseRetryDelay(d time.Duration) WorkerOption {
	return func(wc *WorkerConfig) { wc.BaseRetryDelay = d }
}

// WithMaxRetryDelay 设置最大重试延迟，默认 30s。
func WithMaxRetryDelay(d time.Duration) WorkerOption {
	return func(wc *WorkerConfig) { wc.MaxRetryDelay = d }
}

// WithKafkaBrokers 设置 Kafka broker 地址列表，默认 ["localhost:9094"]。
func WithKafkaBrokers(brokers ...string) WorkerOption {
	return func(wc *WorkerConfig) { wc.KafkaBrokers = brokers }
}

// WithKafkaVersion 设置 Kafka 版本，默认 "4.2.0"。
func WithKafkaVersion(v string) WorkerOption {
	return func(wc *WorkerConfig) { wc.KafkaVersion = v }
}

// WithTableName 设置 outbox 表名，默认 "outbox"。
func WithTableName(name string) WorkerOption {
	return func(wc *WorkerConfig) { wc.TableName = name }
}

// WithDeadLetterTableName 设置死信表名，默认 "outbox_dead_letter"。
func WithDeadLetterTableName(name string) WorkerOption {
	return func(wc *WorkerConfig) { wc.DeadLetterTableName = name }
}

// WithMetricsRegisterer 注入自定义 Prometheus registry，默认 DefaultRegisterer。
func WithMetricsRegisterer(r prometheus.Registerer) WorkerOption {
	return func(wc *WorkerConfig) { wc.MetricsReg = r }
}

// NewWorkerConfig 创建 WorkerConfig，应用选项后校验。
// 无选项调用返回默认配置。
func NewWorkerConfig(opts ...WorkerOption) (*WorkerConfig, error) {
	wc := &WorkerConfig{
		PollInterval:        1 * time.Second,
		BatchSize:           100,
		MaxAttempts:         10,
		BaseRetryDelay:      1 * time.Second,
		MaxRetryDelay:       30 * time.Second,
		KafkaBrokers:        []string{"localhost:9094"},
		KafkaVersion:        "4.2.0",
		TableName:           "outbox",
		DeadLetterTableName: "outbox_dead_letter",
		MetricsReg:          nil,
	}
	for _, opt := range opts {
		opt(wc)
	}
	if err := wc.validate(); err != nil {
		return nil, err
	}
	return wc, nil
}

// validate 校验配置，返回 nil 表示配置有效。
func (wc *WorkerConfig) validate() error {
	var errs []string

	if len(wc.KafkaBrokers) == 0 {
		errs = append(errs, "KafkaBrokers")
	}
	if wc.KafkaVersion == "" {
		errs = append(errs, "KafkaVersion")
	}
	if wc.TableName == "" {
		errs = append(errs, "TableName")
	} else if !db.ValidTableName.MatchString(wc.TableName) {
		errs = append(errs, "TableName must match "+db.ValidTableName.String())
	}
	if wc.DeadLetterTableName == "" {
		errs = append(errs, "DeadLetterTableName")
	} else if !db.ValidTableName.MatchString(wc.DeadLetterTableName) {
		errs = append(errs, "DeadLetterTableName must match "+db.ValidTableName.String())
	}
	if wc.BatchSize <= 0 {
		errs = append(errs, "BatchSize (must be > 0)")
	}
	if wc.MaxAttempts <= 0 {
		errs = append(errs, "MaxAttempts (must be > 0)")
	}
	if wc.PollInterval <= 0 {
		errs = append(errs, "PollInterval (must be > 0)")
	}
	if wc.BaseRetryDelay <= 0 {
		errs = append(errs, "BaseRetryDelay (must be > 0)")
	}
	if wc.MaxRetryDelay <= 0 {
		errs = append(errs, "MaxRetryDelay (must be > 0)")
	}
	if wc.BaseRetryDelay > wc.MaxRetryDelay {
		errs = append(errs, "BaseRetryDelay must be <= MaxRetryDelay")
	}

	if len(errs) > 0 {
		return fmt.Errorf("invalid worker config: %v", errs)
	}
	return nil
}

// ConsumerRetryConfig 定义 Kafka 消费端重试策略配置。
type ConsumerRetryConfig struct {
	// MaxAttempts 最大尝试次数（含首次调用），默认 5。
	MaxAttempts int
	BaseDelay   time.Duration
	MaxDelay    time.Duration
}

// ConsumerRetryOption 是 ConsumerRetryConfig 的函数选项。
type ConsumerRetryOption func(*ConsumerRetryConfig)

// WithRetryMaxAttempts 设置最大尝试次数（含首次调用），默认 5。
func WithRetryMaxAttempts(n int) ConsumerRetryOption {
	return func(cc *ConsumerRetryConfig) { cc.MaxAttempts = n }
}

// WithBaseDelay 设置基础重试延迟，默认 1s。
func WithBaseDelay(d time.Duration) ConsumerRetryOption {
	return func(cc *ConsumerRetryConfig) { cc.BaseDelay = d }
}

// WithMaxDelay 设置最大重试延迟，默认 30s。
func WithMaxDelay(d time.Duration) ConsumerRetryOption {
	return func(cc *ConsumerRetryConfig) { cc.MaxDelay = d }
}

// NewConsumerRetryConfig 创建 ConsumerRetryConfig，应用选项后校验。
// 无选项调用返回默认配置。
func NewConsumerRetryConfig(opts ...ConsumerRetryOption) (*ConsumerRetryConfig, error) {
	cc := &ConsumerRetryConfig{
		MaxAttempts: 5,
		BaseDelay:   1 * time.Second,
		MaxDelay:    30 * time.Second,
	}
	for _, opt := range opts {
		opt(cc)
	}
	if err := cc.validate(); err != nil {
		return nil, err
	}
	return cc, nil
}

// validate 校验配置，返回 nil 表示配置有效。
func (cc *ConsumerRetryConfig) validate() error {
	var errs []string

	if cc.MaxAttempts <= 0 {
		errs = append(errs, "MaxAttempts (must be > 0)")
	}
	if cc.BaseDelay <= 0 {
		errs = append(errs, "BaseDelay (must be > 0)")
	}
	if cc.MaxDelay <= 0 {
		errs = append(errs, "MaxDelay (must be > 0)")
	}
	if cc.BaseDelay > cc.MaxDelay {
		errs = append(errs, "BaseDelay must be <= MaxDelay")
	}

	if len(errs) > 0 {
		return fmt.Errorf("invalid consumer retry config: %v", errs)
	}
	return nil
}
