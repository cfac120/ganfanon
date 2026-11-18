package main

import (
	"fmt"
	"strconv"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/spf13/viper"
)

// svcConfig sourcing-svc 特有配置（ST8：专项配置集中声明，禁 viper.GetString 散落 main）。
type svcConfig struct {
	// ServiceName 服务标识（SERVICE_NAME → service_name），供 tracer / 指标共用。
	ServiceName string
	// HTTPAddr REST+gRPC h2c 同端口（HTTP_PORT，缺省 8084，§4.6 口径；/metrics 同端口，无 METRICS_PORT）。
	HTTPAddr string
	// DBName 本服务库名（GC43：DB_NAME 注入；缺失或空串由 Validate 启动失败，不设代码回退）。
	DBName string
	// 三个 Kafka topic（GC19 / GC43：经注入、必须非空，不硬编码默认值）。
	KafkaTopicSourcing string
	KafkaTopicOrder    string
	KafkaTopicUser     string
	// QuoteWindow 报价窗口（SOURCING_QUOTE_WINDOW_HOURS，缺省 72；显式配置必须正整数——
	// 0 / 负数 / 非整数启动失败；与 order-svc 同键注入，EV8 ②）。
	QuoteWindow time.Duration
	// Outbox worker 参数（OB3：OUTBOX_POLL_INTERVAL / OUTBOX_BATCH_SIZE，缺省 5s / 100）。
	OutboxPollInterval time.Duration
	OutboxBatchSize    int
	// ShutdownGrace 优雅停机总预算（GC53 ②；SHUTDOWN_GRACE，缺省 25s）。
	ShutdownGrace time.Duration
}

// loadSvcConfig 读取服务专项 env（照 user-svc / product-svc cmd/config.go 模式）：
// 必需键经 config.RequiredKeys("sourcing-svc") 中央目录 + config.Validate fail-fast；
// 默认值先 SetDefault 再 BindEnv（.env 与显式 env 覆盖默认；显式空串按未设置回退默认）。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	requiredKeys, err := config.RequiredKeys("sourcing-svc")
	if err != nil {
		return svcConfig{}, fmt.Errorf("sourcing-svc: 必需配置键目录: %w", err)
	}
	if err := config.Validate(requiredKeys); err != nil {
		return svcConfig{}, fmt.Errorf("sourcing-svc: 必需配置校验失败: %w", err)
	}

	// 默认仅登记值：HTTP 8084、报价窗口 72h、Outbox 5s/100、关停 25s。
	// 三个 topic 不设默认值：必须来自注入且非空（GC19 硬编码即缺陷）。
	viper.SetDefault("http.port", "8084")
	viper.SetDefault("sourcing.quote_window_hours", "72")
	viper.SetDefault("outbox.poll_interval", "5s")
	viper.SetDefault("outbox.batch_size", 100)
	viper.SetDefault("shutdown.grace", "25s")

	_ = config.BindEnv("kafka.topic_sourcing", "KAFKA_TOPIC_SOURCING")
	_ = config.BindEnv("kafka.topic_order", "KAFKA_TOPIC_ORDER")
	_ = config.BindEnv("kafka.topic_user", "KAFKA_TOPIC_USER")
	_ = config.BindEnv("http.port", "HTTP_PORT")
	_ = config.BindEnv("service_name", "SERVICE_NAME")
	_ = config.BindEnv("sourcing.quote_window_hours", "SOURCING_QUOTE_WINDOW_HOURS")
	_ = config.BindEnv("outbox.poll_interval", "OUTBOX_POLL_INTERVAL")
	_ = config.BindEnv("outbox.batch_size", "OUTBOX_BATCH_SIZE")
	_ = config.BindEnv("shutdown.grace", "SHUTDOWN_GRACE")

	// 报价窗口用字符串 → Atoi 严格校验（0 / 负数 / 非整数启动失败；不加入 GC43-B）。
	windowRaw := viper.GetString("sourcing.quote_window_hours")
	windowHours, err := strconv.Atoi(windowRaw)
	if err != nil || windowHours <= 0 {
		return svcConfig{}, fmt.Errorf("sourcing-svc: SOURCING_QUOTE_WINDOW_HOURS=%q 非法（必须为正整数）", windowRaw)
	}
	const maxQuoteWindowHours = int64((time.Duration(1<<63 - 1)) / time.Hour)
	if int64(windowHours) > maxQuoteWindowHours {
		return svcConfig{}, fmt.Errorf("sourcing-svc: SOURCING_QUOTE_WINDOW_HOURS=%q 超出 time.Duration 可表示范围", windowRaw)
	}

	cfg := svcConfig{
		ServiceName:        viper.GetString("service_name"), // logger 首步已保证非空，不另设默认值
		HTTPAddr:           ":" + viper.GetString("http.port"),
		DBName:             base.DB.Name, // 缺失 / 空串已由 Validate 拦截，不设代码回退
		KafkaTopicSourcing: viper.GetString("kafka.topic_sourcing"),
		KafkaTopicOrder:    viper.GetString("kafka.topic_order"),
		KafkaTopicUser:     viper.GetString("kafka.topic_user"),
		QuoteWindow:        time.Duration(windowHours) * time.Hour,
		OutboxPollInterval: viper.GetDuration("outbox.poll_interval"),
		OutboxBatchSize:    viper.GetInt("outbox.batch_size"),
		ShutdownGrace:      viper.GetDuration("shutdown.grace"),
	}
	if cfg.KafkaTopicSourcing == "" || cfg.KafkaTopicOrder == "" || cfg.KafkaTopicUser == "" {
		return svcConfig{}, fmt.Errorf("sourcing-svc: kafka topic 配置为空（KAFKA_TOPIC_SOURCING / KAFKA_TOPIC_ORDER / KAFKA_TOPIC_USER 必须注入非空）")
	}
	if cfg.OutboxPollInterval <= 0 {
		return svcConfig{}, fmt.Errorf("sourcing-svc: OUTBOX_POLL_INTERVAL 非法")
	}
	if cfg.OutboxBatchSize <= 0 {
		return svcConfig{}, fmt.Errorf("sourcing-svc: OUTBOX_BATCH_SIZE 非法")
	}
	if cfg.ShutdownGrace <= 0 {
		// viper.GetDuration 对非法时长串静默返回 0，须显式拦截。
		return svcConfig{}, fmt.Errorf("sourcing-svc: SHUTDOWN_GRACE 非法")
	}
	return cfg, nil
}
