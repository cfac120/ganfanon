package main

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/spf13/viper"
)

// svcConfig order-svc 特有配置（ST8：专项配置集中声明，禁 viper.GetString 散落 main）。
type svcConfig struct {
	ServiceName string
	// HTTPAddr REST+gRPC h2c 同端口（HTTP_PORT 缺省 8083；/metrics 同端口，无 METRICS_PORT）。
	HTTPAddr string
	// TrustedProxyCIDRs 仅用于签章 client_ip：命中才信任 gateway 覆盖后的单 IP XFF。
	TrustedProxyCIDRs []netip.Prefix
	// DBName 本服务库名（DB_NAME 注入；缺失/空串由 Validate 启动失败，不设代码回退）。
	DBName string
	// 四下游 gRPC 地址（§2.1 编排闸门；必须非空，服务专属校验，不入中央 RequiredKeys）。
	PaymentAddr string
	CAAddr      string
	ProductAddr string
	UserAddr    string
	// 三个 Kafka topic（GC19：经注入必须非空，不硬编码）。
	KafkaTopicOrder    string
	KafkaTopicSourcing string
	KafkaTopicPayment  string
	// QuoteWindow 报价窗口（SOURCING_QUOTE_WINDOW_HOURS 缺省 72；显式必须正整数；
	// 与 sourcing-svc 同值注入，EV8 ②）。
	QuoteWindow        time.Duration
	OutboxPollInterval time.Duration
	OutboxBatchSize    int
	ShutdownGrace      time.Duration
}

// loadSvcConfig 必需键经 config.RequiredKeys("order-svc") 中央目录（GC43-B 十一项）
// + config.Validate fail-fast；专项键经 config.BindEnv；默认值先 SetDefault 再 BindEnv。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	requiredKeys, err := config.RequiredKeys("order-svc")
	if err != nil {
		return svcConfig{}, fmt.Errorf("order-svc: 必需配置键目录: %w", err)
	}
	if err := config.Validate(requiredKeys); err != nil {
		return svcConfig{}, fmt.Errorf("order-svc: 必需配置校验失败: %w", err)
	}

	viper.SetDefault("http.port", "8083")
	viper.SetDefault("trusted_proxy.cidrs", "127.0.0.1/32,::1/128")
	viper.SetDefault("sourcing.quote_window_hours", "72")
	viper.SetDefault("outbox.poll_interval", "5s")
	viper.SetDefault("outbox.batch_size", 100)
	viper.SetDefault("shutdown.grace", "25s")

	for _, b := range [][2]string{
		{"payment.svc_grpc_addr", "PAYMENT_SVC_GRPC_ADDR"},
		{"ca.svc_grpc_addr", "CA_SVC_GRPC_ADDR"},
		{"product.svc_grpc_addr", "PRODUCT_SVC_GRPC_ADDR"},
		{"user.svc_grpc_addr", "USER_SVC_GRPC_ADDR"},
		{"kafka.topic_order", "KAFKA_TOPIC_ORDER"},
		{"kafka.topic_sourcing", "KAFKA_TOPIC_SOURCING"},
		{"kafka.topic_payment", "KAFKA_TOPIC_PAYMENT"},
		{"http.port", "HTTP_PORT"},
		{"trusted_proxy.cidrs", "TRUSTED_PROXY_CIDRS"},
		{"service_name", "SERVICE_NAME"},
		{"sourcing.quote_window_hours", "SOURCING_QUOTE_WINDOW_HOURS"},
		{"outbox.poll_interval", "OUTBOX_POLL_INTERVAL"},
		{"outbox.batch_size", "OUTBOX_BATCH_SIZE"},
		{"shutdown.grace", "SHUTDOWN_GRACE"},
	} {
		if err := config.BindEnv(b[0], b[1]); err != nil {
			return svcConfig{}, fmt.Errorf("order-svc: bind %s: %w", b[0], err)
		}
	}

	windowRaw := viper.GetString("sourcing.quote_window_hours")
	windowHours, err := strconv.Atoi(windowRaw)
	if err != nil || windowHours <= 0 {
		return svcConfig{}, fmt.Errorf("order-svc: SOURCING_QUOTE_WINDOW_HOURS=%q 非法（必须为正整数）", windowRaw)
	}
	const maxQuoteWindowHours = int64((time.Duration(1<<63 - 1)) / time.Hour)
	if int64(windowHours) > maxQuoteWindowHours {
		return svcConfig{}, fmt.Errorf("order-svc: SOURCING_QUOTE_WINDOW_HOURS=%q 超出 time.Duration 可表示范围", windowRaw)
	}

	trustedRaw := viper.GetString("trusted_proxy.cidrs")
	trustedCIDRs, err := parseTrustedProxyCIDRs(trustedRaw)
	if err != nil {
		return svcConfig{}, fmt.Errorf("order-svc: TRUSTED_PROXY_CIDRS=%q 非法: %w", trustedRaw, err)
	}

	cfg := svcConfig{
		ServiceName:        viper.GetString("service_name"),
		HTTPAddr:           ":" + viper.GetString("http.port"),
		TrustedProxyCIDRs:  trustedCIDRs,
		DBName:             base.DB.Name,
		PaymentAddr:        viper.GetString("payment.svc_grpc_addr"),
		CAAddr:             viper.GetString("ca.svc_grpc_addr"),
		ProductAddr:        viper.GetString("product.svc_grpc_addr"),
		UserAddr:           viper.GetString("user.svc_grpc_addr"),
		KafkaTopicOrder:    viper.GetString("kafka.topic_order"),
		KafkaTopicSourcing: viper.GetString("kafka.topic_sourcing"),
		KafkaTopicPayment:  viper.GetString("kafka.topic_payment"),
		QuoteWindow:        time.Duration(windowHours) * time.Hour,
		OutboxPollInterval: viper.GetDuration("outbox.poll_interval"),
		OutboxBatchSize:    viper.GetInt("outbox.batch_size"),
		ShutdownGrace:      viper.GetDuration("shutdown.grace"),
	}
	if cfg.PaymentAddr == "" || cfg.CAAddr == "" || cfg.ProductAddr == "" || cfg.UserAddr == "" {
		return svcConfig{}, fmt.Errorf("order-svc: 下游 gRPC 地址为空（PAYMENT/CA/PRODUCT/USER_SVC_GRPC_ADDR 必须注入非空）")
	}
	if cfg.KafkaTopicOrder == "" || cfg.KafkaTopicSourcing == "" || cfg.KafkaTopicPayment == "" {
		return svcConfig{}, fmt.Errorf("order-svc: kafka topic 配置为空（KAFKA_TOPIC_ORDER/SOURCING/PAYMENT 必须注入非空）")
	}
	if cfg.OutboxPollInterval <= 0 {
		return svcConfig{}, fmt.Errorf("order-svc: OUTBOX_POLL_INTERVAL 非法")
	}
	if cfg.OutboxBatchSize <= 0 {
		return svcConfig{}, fmt.Errorf("order-svc: OUTBOX_BATCH_SIZE 非法")
	}
	if cfg.ShutdownGrace <= 0 {
		return svcConfig{}, fmt.Errorf("order-svc: SHUTDOWN_GRACE 非法")
	}
	if cfg.ServiceName == "" {
		return svcConfig{}, fmt.Errorf("order-svc: SERVICE_NAME 为空")
	}
	return cfg, nil
}

func parseTrustedProxyCIDRs(raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil {
			return nil, err
		}
		out = append(out, prefix)
	}
	return out, nil
}
