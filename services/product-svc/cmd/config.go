package main

import (
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/locale"
	"github.com/spf13/viper"
)

// svcConfig product-svc 特有配置（ST8：专项配置集中声明，禁 viper.GetString 散落 main）。
type svcConfig struct {
	// ServiceName 服务标识（SERVICE_NAME），供 tracer 与 REST server 共用。
	ServiceName string
	// KafkaTopicCoupon 出站 topic（GC19 / GC43：KAFKA_TOPIC_COUPON 注入，默认 coupon-events）。
	KafkaTopicCoupon string
	// KafkaTopicOrder 入站 topic（KAFKA_TOPIC_ORDER 注入，默认 order-events）。
	KafkaTopicOrder string
	// UserSvcAddr user-svc gRPC 地址（GC43 附表规范名 USER_SVC_GRPC_ADDR，禁别名）。
	UserSvcAddr string
	// RegionDefaultID 未登录访客计价区域（DEFAULT_REGION_ID，默认 1；启动期 ValidRegionIDInt 校验）。
	RegionDefaultID int8
	// HTTPAddr REST+gRPC h2c 同端口（HTTP_PORT，默认 8082，§4.2 口径）。
	HTTPAddr string
	// ShutdownGrace 优雅停机排空预算（GC53 ②；SHUTDOWN_GRACE 注入，默认 25s）。
	ShutdownGrace time.Duration
}

// loadSvcConfig 读取服务专项 env（照 user-svc cmd/config.go 模式）：
// 必需键经 config.RequiredKeys("product-svc") 中央目录 + config.Validate fail-fast（C8）；
// 默认值先 SetDefault 再 BindEnv（.env 与显式 env 覆盖默认；显式空串按未设置回退默认）。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	_ = base // S3 派生与公共键由 BaseConfig 承载（NewMediaClient / main 消费）；本函数只收服务专项
	requiredKeys, err := config.RequiredKeys("product-svc")
	if err != nil {
		return svcConfig{}, fmt.Errorf("product-svc: 必需配置键目录: %w", err)
	}
	if err := config.Validate(requiredKeys); err != nil {
		return svcConfig{}, fmt.Errorf("product-svc: 必需配置校验失败: %w", err)
	}

	viper.SetDefault("kafka.topic_coupon", "coupon-events")
	viper.SetDefault("kafka.topic_order", "order-events")
	viper.SetDefault("default.region_id", 1)
	viper.SetDefault("http.port", "8082")
	viper.SetDefault("shutdown.grace", "25s")

	_ = config.BindEnv("kafka.topic_coupon", "KAFKA_TOPIC_COUPON")
	_ = config.BindEnv("kafka.topic_order", "KAFKA_TOPIC_ORDER")
	_ = config.BindEnv("user_svc.grpc_addr", "USER_SVC_GRPC_ADDR")
	_ = config.BindEnv("default.region_id", "DEFAULT_REGION_ID")
	_ = config.BindEnv("http.port", "HTTP_PORT")
	_ = config.BindEnv("shutdown.grace", "SHUTDOWN_GRACE")
	_ = config.BindEnv("service_name", "SERVICE_NAME")

	// LO1：region 先按 int 值域校验再收窄 int8（int8(264)=8 可绕过值域）。
	regionRaw := viper.GetInt("default.region_id")
	if !locale.ValidRegionIDInt(regionRaw) {
		return svcConfig{}, fmt.Errorf("product-svc: DEFAULT_REGION_ID=%d 非法（1–9）", regionRaw)
	}
	cfg := svcConfig{
		ServiceName:      viper.GetString("service_name"),
		KafkaTopicCoupon: viper.GetString("kafka.topic_coupon"),
		KafkaTopicOrder:  viper.GetString("kafka.topic_order"),
		UserSvcAddr:      viper.GetString("user_svc.grpc_addr"),
		RegionDefaultID:  int8(regionRaw),
		HTTPAddr:         ":" + viper.GetString("http.port"),
		ShutdownGrace:    viper.GetDuration("shutdown.grace"),
	}
	if cfg.KafkaTopicCoupon == "" || cfg.KafkaTopicOrder == "" {
		return svcConfig{}, fmt.Errorf("product-svc: kafka topic 配置为空")
	}
	return cfg, nil
}
