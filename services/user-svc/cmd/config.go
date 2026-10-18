package main

import (
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/spf13/viper"
)

// svcConfig user-svc 特有配置（BaseConfig 已覆盖 DB/Redis/JWT/Kafka 公共项，
// 本结构收敛服务专项——配置项集中声明，不允许多处散落 viper.GetString，
// 服务模板约定见需求文档 §八 ST8）。
type svcConfig struct {
	CASvcAddr    string // ca-svc gRPC 地址（GC43 附表规范名 CA_SVC_GRPC_ADDR，禁 CA_ADDRESS 别名）
	SMTPHost     string
	SMTPPort     string
	SMTPFrom     string
	SMTPUsername string
	SMTPPassword string
	HTTPAddr     string
	MetricsAddr  string
	DBName       string
	// KafkaTopicUser 出/入站 topic 名（GC19 / GC43：KAFKA_TOPIC_USER 注入，禁止字面量）
	KafkaTopicUser string
	// OutboxPollInterval / OutboxBatchSize：OB3 要求服务读取注入值传入 pkg/outbox，
	// 不得以框架默认值代替（GC43 登记 5s / 100）
	OutboxPollInterval time.Duration
	OutboxBatchSize    int
	// ShutdownGrace 优雅停机排空预算（GC53 ②；SHUTDOWN_GRACE 注入，默认 25s）
	ShutdownGrace time.Duration
}

// userSvcRequiredKeys 是 C8 校验清单中属于 user-svc 的子集（user-svc = 6 个持库服务
// 之一 + 8 个用 Redis 服务之一 + 6 个 Kafka 客户端之一；不持 Mongo（notify-svc 专属）、
// 不持 S3（product / order 专属））。键名口径以需求 §3.2 C8 为唯一事实源。
func userSvcRequiredKeys() []string {
	return []string{
		"mysql.host", "mysql.port", "mysql.user", "mysql.password", "mysql.name",
		"redis.addr",
		"jwt.secret",
		"kafka.brokers",
	}
}

// loadSvcConfig 读取服务专项 env：BindEnv 集中声明 + 端口缺省。
// DB 名取 BaseConfig 的 DB.Name（DB_NAME 逐服务注入，deployments.yaml 下发）。
// C8：必需键经 config.Validate 一次性校验并上抛，缺失/空串即启动失败（fail-fast）。
// 注意全部服务专项键一律走 config.BindEnv（ST8）——viper.BindEnv 只覆盖 os env，
// 「仅 .env 文件」场景（本地裸跑）取不到值。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	if err := config.Validate(userSvcRequiredKeys()); err != nil {
		return svcConfig{}, fmt.Errorf("user-svc: 必需配置校验失败: %w", err)
	}

	_ = config.BindEnv("ca.svc_addr", "CA_SVC_GRPC_ADDR")
	_ = config.BindEnv("smtp.host", "SMTP_HOST")
	_ = config.BindEnv("smtp.port", "SMTP_PORT")
	_ = config.BindEnv("smtp.username", "SMTP_USERNAME")
	_ = config.BindEnv("smtp.password", "SMTP_PASSWORD")
	_ = config.BindEnv("smtp.from", "SMTP_FROM")
	_ = config.BindEnv("http.port", "HTTP_PORT")
	_ = config.BindEnv("metrics.port", "METRICS_PORT")
	viper.SetDefault("http.port", 8081)
	viper.SetDefault("metrics.port", 9081)

	// OB3 / GC19 / GC53：走 pkg/config.BindEnv（ST8）——同时支持 os env 与 .env 文件平键，
	// 本地裸跑（仅文件）与 K8s（仅 env）两条路径都能取到值。
	_ = config.BindEnv("kafka.topic_user", "KAFKA_TOPIC_USER")
	_ = config.BindEnv("outbox.poll_interval", "OUTBOX_POLL_INTERVAL")
	_ = config.BindEnv("outbox.batch_size", "OUTBOX_BATCH_SIZE")
	_ = config.BindEnv("shutdown.grace", "SHUTDOWN_GRACE")

	dbName := base.DB.Name
	if dbName == "" {
		dbName = "user_db" // 本地裸跑回退；K8s 由 DB_NAME 逐服务注入
	}

	// 缺省值与 GC43 / GC53 登记表一致；注入值为空（未设置或 0）时回退
	pollInterval := viper.GetDuration("outbox.poll_interval")
	if pollInterval <= 0 {
		pollInterval = 5 * time.Second
	}
	batchSize := viper.GetInt("outbox.batch_size")
	if batchSize <= 0 {
		batchSize = 100
	}
	shutdownGrace := viper.GetDuration("shutdown.grace")
	if shutdownGrace <= 0 {
		shutdownGrace = 25 * time.Second
	}

	return svcConfig{
		CASvcAddr:          viper.GetString("ca.svc_addr"),
		SMTPHost:           viper.GetString("smtp.host"),
		SMTPPort:           viper.GetString("smtp.port"),
		SMTPFrom:           viper.GetString("smtp.from"),
		SMTPUsername:       viper.GetString("smtp.username"),
		SMTPPassword:       viper.GetString("smtp.password"),
		HTTPAddr:           fmt.Sprintf(":%d", viper.GetInt("http.port")),
		MetricsAddr:        fmt.Sprintf(":%d", viper.GetInt("metrics.port")),
		DBName:             dbName,
		KafkaTopicUser:     viper.GetString("kafka.topic_user"),
		OutboxPollInterval: pollInterval,
		OutboxBatchSize:    batchSize,
		ShutdownGrace:      shutdownGrace,
	}, nil
}
