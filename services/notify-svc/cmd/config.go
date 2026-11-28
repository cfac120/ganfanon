package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"

	"github.com/cfac120/ganfanon/pkg/config"
)

// svcConfig 收敛 notify-svc 专项配置（ST8：集中声明，禁止 viper.GetString / os.Getenv 散落 main）。
// MONGO_URI / JWT_SECRET / JWT_SECRET_PREV 直接取自 BaseConfig，不在此复制第二事实源。
// 本服务无 MySQL、无独立 METRICS_PORT、不持 S3 / ES 凭据、不读 KAFKA_TOPIC_PAYMENT。
type svcConfig struct {
	HTTPAddr           string
	ServiceName        string
	UserSvcAddr        string
	SMTPHost           string
	SMTPPort           string
	SMTPFrom           string
	SMTPUsername       string
	SMTPPassword       string
	WSMaxConnections   int
	KafkaTopicOrder    string
	KafkaTopicSourcing string
	KafkaTopicUser     string
	KafkaTopicCoupon   string
	ShutdownGrace      time.Duration
}

// svcEnvBindings 是专项键 → env 的唯一绑定表。逐项处理 config.BindEnv 的错误：pkg/config 的约定是
// 绑定失败 fail-fast（key / env 为空串会被 viper 静默吞掉，对应键运行期默默缺失），不得 `_ =` 丢弃。
var svcEnvBindings = []struct{ key, env string }{
	{"http.port", "HTTP_PORT"},
	{"service.name", "SERVICE_NAME"},
	{"user_svc.grpc_addr", "USER_SVC_GRPC_ADDR"},
	{"ws.max_connections", "WS_MAX_CONNECTIONS"},
	{"shutdown.grace", "SHUTDOWN_GRACE"},
	{"smtp.host", "SMTP_HOST"},
	{"smtp.port", "SMTP_PORT"},
	{"smtp.from", "SMTP_FROM"},
	{"smtp.username", "SMTP_USERNAME"},
	{"smtp.password", "SMTP_PASSWORD"},
	{"kafka.topic_order", "KAFKA_TOPIC_ORDER"},
	{"kafka.topic_sourcing", "KAFKA_TOPIC_SOURCING"},
	{"kafka.topic_user", "KAFKA_TOPIC_USER"},
	{"kafka.topic_coupon", "KAFKA_TOPIC_COUPON"},
}

// topicKeys 从唯一绑定表派生四个 topic 键：任一为空即启动失败（GC19 禁字面量兜底）。
var topicKeys = func() []struct{ key, env string } {
	out := make([]struct{ key, env string }, 0, 4)
	for _, b := range svcEnvBindings {
		if strings.HasPrefix(b.key, "kafka.topic_") {
			out = append(out, struct{ key, env string }{b.key, b.env})
		}
	}
	return out
}()

// requiredAddrKeys 是出站依赖的地址类键。它们不在 GC43-B 的 Validate 清单内（清单外的键不得加入
// Validate），故在此做与 topic 键同款的自校验：为空时启动期不报错，运行期却整体不可用且只能靠
// 死信告警发现——USER_SVC_GRPC_ADDR 为空时 grpc.NewClient 惰性连接不报错、首次 RPC 才失败；
// SMTP_HOST 为空会去拨 :587；SMTP_FROM 为空会以 MAIL FROM:<> 发信。SMTP_USERNAME / PASSWORD
// 不在此列（空 = 无认证，是合法取值）。
var requiredAddrKeys = func() []struct{ key, env string } {
	want := map[string]bool{
		"user_svc.grpc_addr": true,
		"smtp.host":          true,
		"smtp.port":          true,
		"smtp.from":          true,
	}
	var out []struct{ key, env string }
	for _, b := range svcEnvBindings {
		if want[b.key] {
			out = append(out, b)
		}
	}
	return out
}()

// minShutdownGrace 是排空预算下限：低于 1s 的值（含被弱类型转换误读出的纳秒级时长）等于没有排空。
const minShutdownGrace = time.Second

// loadSvcConfig 读取专项 env：必需键经 GC43-B 中央目录 + config.Validate 一次性校验，
// 专项键一律走 config.BindEnv（同时支持 os env 与 .env 平键）。
func loadSvcConfig() (svcConfig, error) {
	requiredKeys, err := config.RequiredKeys("notify-svc")
	if err != nil {
		return svcConfig{}, fmt.Errorf("notify-svc: 必需配置键目录: %w", err)
	}
	if err := config.Validate(requiredKeys); err != nil {
		return svcConfig{}, fmt.Errorf("notify-svc: 必需配置校验失败: %w", err)
	}

	// 数值键的缺省一律登记为字符串，取值时走各自的解析校验：viper 的弱类型转换会把 "abc"、
	// "8089 "、"1e3" 一律变成 0——端口 0 监听随机端口、连接数 0 拒绝全部握手，且启动期不报错。
	viper.SetDefault("http.port", "8089")
	viper.SetDefault("service.name", "notify-svc")
	viper.SetDefault("ws.max_connections", "1000")
	viper.SetDefault("shutdown.grace", "25s")

	// SetDefault 先于 BindEnv；逐项处理绑定错误。
	for _, b := range svcEnvBindings {
		if err := config.BindEnv(b.key, b.env); err != nil {
			return svcConfig{}, fmt.Errorf("notify-svc: bind config %s -> %s: %w", b.key, b.env, err)
		}
	}

	for _, k := range topicKeys {
		if viper.GetString(k.key) == "" {
			return svcConfig{}, fmt.Errorf("notify-svc: %s 未注入（topic 名禁字面量兜底）", k.env)
		}
	}
	for _, k := range requiredAddrKeys {
		if strings.TrimSpace(viper.GetString(k.key)) == "" {
			return svcConfig{}, fmt.Errorf("notify-svc: %s 未注入", k.env)
		}
	}

	httpPort, err := parsePort(viper.GetString("http.port"), "HTTP_PORT")
	if err != nil {
		return svcConfig{}, err
	}
	smtpPort, err := parsePort(viper.GetString("smtp.port"), "SMTP_PORT")
	if err != nil {
		return svcConfig{}, err
	}
	wsMax, err := parsePositiveInt(viper.GetString("ws.max_connections"), "WS_MAX_CONNECTIONS")
	if err != nil {
		return svcConfig{}, err
	}
	// 必须带单位：viper 的弱类型转换把裸数字 "5" 当成 5ns，排空预算形同 0。
	grace, err := time.ParseDuration(viper.GetString("shutdown.grace"))
	if err != nil || grace < minShutdownGrace {
		return svcConfig{}, fmt.Errorf("notify-svc: SHUTDOWN_GRACE 须为带单位且不小于 %s 的时长（实得 %q）",
			minShutdownGrace, viper.GetString("shutdown.grace"))
	}

	return svcConfig{
		HTTPAddr:           fmt.Sprintf(":%d", httpPort),
		ServiceName:        viper.GetString("service.name"),
		UserSvcAddr:        viper.GetString("user_svc.grpc_addr"),
		SMTPHost:           viper.GetString("smtp.host"),
		SMTPPort:           strconv.Itoa(smtpPort),
		SMTPFrom:           viper.GetString("smtp.from"),
		SMTPUsername:       viper.GetString("smtp.username"),
		SMTPPassword:       viper.GetString("smtp.password"),
		WSMaxConnections:   wsMax,
		KafkaTopicOrder:    viper.GetString("kafka.topic_order"),
		KafkaTopicSourcing: viper.GetString("kafka.topic_sourcing"),
		KafkaTopicUser:     viper.GetString("kafka.topic_user"),
		KafkaTopicCoupon:   viper.GetString("kafka.topic_coupon"),
		ShutdownGrace:      grace,
	}, nil
}

// parsePort 解析 1–65535 的十进制端口；不接受空白、非数字与越界值。
func parsePort(raw, env string) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("notify-svc: %s 须为 1-65535 的整数（实得 %q）", env, raw)
	}
	return n, nil
}

// parsePositiveInt 解析 ≥1 的十进制整数（0 会拒绝全部握手，不作为合法取值）。
func parsePositiveInt(raw, env string) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("notify-svc: %s 须为不小于 1 的整数（实得 %q）", env, raw)
	}
	return n, nil
}
