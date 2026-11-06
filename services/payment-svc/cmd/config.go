package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	payment "github.com/cfac120/ganfanon/services/payment-svc/internal/service"
	"github.com/spf13/viper"
)

// svcConfig payment-svc 特有配置（BaseConfig 已覆盖 DB/Redis/Kafka/JWT 公共项）。
// 配置项集中声明（ST8），不允许多处散落 viper.GetString。
type svcConfig struct {
	HTTPAddr    string // gRPC 独占端口（helm 统一以 HTTP_PORT 键注入，纯 gRPC 服务同键，GC43）
	MetricsAddr string // /metrics 独立端口（METRICS_PORT）
	// ServiceName 服务名（SERVICE_NAME，GC43 主表「全部服务」）：logger 已要求该键才能
	// bootstrap，此处再经 config.BindEnv 取一份供 tracer 使用，不让 main 散落 os.Getenv（ST8）。
	ServiceName string
	// KafkaTopicPayment 经 KAFKA_TOPIC_PAYMENT 注入（GC19：topic 名不得硬编码）。
	KafkaTopicPayment string
	// HMACKey pay_token 的 HMAC-SHA256 密钥：env 原始字符串字节直接使用（≥32B），
	// 不作 base64 解码（PAY2 登记口径）。缺失 / 长度不足 fail-fast。
	HMACKey []byte
	// ShutdownGrace 优雅停机排空预算（GC53 ②；SHUTDOWN_GRACE 注入，缺省 25s / GC43）。
	ShutdownGrace time.Duration
}

// paymentSvcRequiredKeys 取 GC43-B 中央目录中 payment-svc 的必需键（键清单唯一承载点 =
// pkg/config.serviceRequiredKeys；含 jwt.secret——StatsAuthenticator 有验签消费点，
// 与 ca-svc「不校 jwt.secret」的口径不同）。
func paymentSvcRequiredKeys() ([]string, error) {
	return config.RequiredKeys("payment-svc")
}

// loadSvcConfig 读取服务专项 env：BindEnv 集中声明 + 端口缺省与 values.yaml 对齐
// （8085 / 9085；K8s 由 deployments.yaml 显式注入，缺省仅供本地裸跑）。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	if base == nil {
		return svcConfig{}, errors.New("payment-svc: nil BaseConfig")
	}
	requiredKeys, err := paymentSvcRequiredKeys()
	if err != nil {
		return svcConfig{}, fmt.Errorf("payment-svc: %w", err)
	}
	if err := config.Validate(requiredKeys); err != nil {
		return svcConfig{}, fmt.Errorf("payment-svc: 必需配置校验失败: %w", err)
	}

	// 防御性 fail-fast（同 ca-svc：入参均为非空字面量，本组检查不新建可触发路径的用例）。
	if err := config.BindEnv("http.port", "HTTP_PORT"); err != nil {
		return svcConfig{}, fmt.Errorf("payment-svc: %w", err)
	}
	if err := config.BindEnv("metrics.port", "METRICS_PORT"); err != nil {
		return svcConfig{}, fmt.Errorf("payment-svc: %w", err)
	}
	if err := config.BindEnv("service.name", "SERVICE_NAME"); err != nil {
		return svcConfig{}, fmt.Errorf("payment-svc: %w", err)
	}
	if err := config.BindEnv("payment.hmac_key", "PAYMENT_HMAC_KEY"); err != nil {
		return svcConfig{}, fmt.Errorf("payment-svc: %w", err)
	}
	if err := config.BindEnv("kafka.topic_payment", "KAFKA_TOPIC_PAYMENT"); err != nil {
		return svcConfig{}, fmt.Errorf("payment-svc: %w", err)
	}
	if err := config.BindEnv("shutdown.grace", "SHUTDOWN_GRACE"); err != nil {
		return svcConfig{}, fmt.Errorf("payment-svc: %w", err)
	}
	viper.SetDefault("http.port", 8085)
	viper.SetDefault("metrics.port", 9085)

	// 服务名：logger bootstrap 已强制要求，此处防御性 fail-fast（避免 tracer 拿到空 service.name）。
	serviceName := viper.GetString("service.name")
	if serviceName == "" {
		return svcConfig{}, errors.New("SERVICE_NAME 未设置（GC43 主表；logger bootstrap 已要求该键）")
	}

	// 密钥：先判空再判长度（PAY2 登记口径：原始字节直接作密钥、不作 base64 解码）。
	rawKey := viper.GetString("payment.hmac_key")
	if rawKey == "" {
		return svcConfig{}, errors.New("PAYMENT_HMAC_KEY 未设置（PAY2 必填；缺失即 fail-fast）")
	}
	hmacKey := []byte(rawKey)
	if len(hmacKey) < payment.MinHMACKeyBytes {
		return svcConfig{}, fmt.Errorf("PAYMENT_HMAC_KEY 长度不足：got %d bytes, want >= %d（PAY2）",
			len(hmacKey), payment.MinHMACKeyBytes)
	}

	topic := viper.GetString("kafka.topic_payment")
	if topic == "" {
		return svcConfig{}, errors.New("KAFKA_TOPIC_PAYMENT 未设置（GC19：topic 经注入，不得硬编码兜底）")
	}

	shutdownGrace := viper.GetDuration("shutdown.grace")
	if shutdownGrace <= 0 {
		shutdownGrace = 25 * time.Second // GC43 / GC53 登记缺省
	}

	return svcConfig{
		HTTPAddr:          fmt.Sprintf(":%d", viper.GetInt("http.port")),
		MetricsAddr:       fmt.Sprintf(":%d", viper.GetInt("metrics.port")),
		ServiceName:       serviceName,
		KafkaTopicPayment: topic,
		HMACKey:           hmacKey,
		ShutdownGrace:     shutdownGrace,
	}, nil
}
