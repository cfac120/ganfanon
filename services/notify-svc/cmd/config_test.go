package main

import (
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/testutil"
)

// setRequiredEnv 注入 GC43-B 的 notify-svc 四项必需键（无 mysql.*）。
func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("REDIS_ADDR", "127.0.0.1:6379")
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("KAFKA_BROKERS", "127.0.0.1:9092")
	t.Setenv("MONGO_URI", "mongodb://notify:notify-dev@127.0.0.1:27017/notify_db?authSource=notify_db")
}

func setTopics(t *testing.T) {
	t.Helper()
	t.Setenv("KAFKA_TOPIC_ORDER", "order-events")
	t.Setenv("KAFKA_TOPIC_SOURCING", "sourcing-events")
	t.Setenv("KAFKA_TOPIC_USER", "user-events")
	t.Setenv("KAFKA_TOPIC_COUPON", "coupon-events")
}

// setOutboundEnv 注入出站依赖的地址类键：loadSvcConfig 对它们做非空与格式校验，
// 各用例显式提供，不依赖运行环境。SMTP_USERNAME / SMTP_PASSWORD 保持不设（空 = 无认证）。
func setOutboundEnv(t *testing.T) {
	t.Helper()
	t.Setenv("USER_SVC_GRPC_ADDR", "user-svc:8081")
	t.Setenv("SMTP_HOST", "smtp.test")
	t.Setenv("SMTP_PORT", "587")
	t.Setenv("SMTP_FROM", "noreply@ceramic.test")
}

func resetViper(t *testing.T) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	// ST8 bootstrap 顺序：logger 先于 config（Load 会写 WARN/INFO，未初始化即 L13 panic）。
	// config.Load 绑定 BaseConfig 的 env（redis/jwt/kafka/mongodb），故必须先调它。
	testutil.ObserverLogger(t)
	require.NoError(t, config.Load(".env"))
}

// TestLoadSvcConfig_Defaults — GC43：HTTP 8089 / WS 1000 / 关停 25s / 服务名 notify-svc；
// MONGO_URI 与 JWT 取自 BaseConfig；不读 METRICS_PORT / DB_NAME / S3_* / KAFKA_TOPIC_PAYMENT。
func TestLoadSvcConfig_Defaults(t *testing.T) {
	resetViper(t)
	setRequiredEnv(t)
	setTopics(t)
	setOutboundEnv(t)

	base, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)
	cfg, err := loadSvcConfig()
	require.NoError(t, err)

	require.Equal(t, ":8089", cfg.HTTPAddr)
	require.Equal(t, "notify-svc", cfg.ServiceName)
	require.Equal(t, 1000, cfg.WSMaxConnections)
	require.Equal(t, 25*time.Second, cfg.ShutdownGrace)
	require.Equal(t, "user-svc:8081", cfg.UserSvcAddr)
	require.Equal(t, "smtp.test", cfg.SMTPHost)
	require.Equal(t, "587", cfg.SMTPPort)
	require.Equal(t, "noreply@ceramic.test", cfg.SMTPFrom)
	require.Empty(t, cfg.SMTPUsername, "可空 = 无认证")
	require.Empty(t, cfg.SMTPPassword)
	require.Equal(t, "order-events", cfg.KafkaTopicOrder)
	require.Equal(t, "sourcing-events", cfg.KafkaTopicSourcing)
	require.Equal(t, "user-events", cfg.KafkaTopicUser)
	require.Equal(t, "coupon-events", cfg.KafkaTopicCoupon)
	// MONGO_URI / JWT_SECRET / JWT_SECRET_PREV 直接取自 BaseConfig，不在 svcConfig 复制第二事实源。
	require.NotEmpty(t, base.Mongo.URI)
	require.Equal(t, "0123456789abcdef0123456789abcdef", base.JWT.Secret)
}

// TestLoadSvcConfig_Overrides — 注入值覆盖缺省。
func TestLoadSvcConfig_Overrides(t *testing.T) {
	resetViper(t)
	setRequiredEnv(t)
	setTopics(t)
	setOutboundEnv(t)
	t.Setenv("HTTP_PORT", "9999")
	t.Setenv("SERVICE_NAME", "notify-svc-canary")
	t.Setenv("WS_MAX_CONNECTIONS", "7")
	t.Setenv("SHUTDOWN_GRACE", "3s")
	t.Setenv("SMTP_PORT", "2525")
	t.Setenv("SMTP_USERNAME", "u")
	t.Setenv("SMTP_PASSWORD", "p")
	t.Setenv("JWT_SECRET_PREV", "prev-secret-value-0123456789abcd")

	base, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)
	cfg, err := loadSvcConfig()
	require.NoError(t, err)
	require.Equal(t, ":9999", cfg.HTTPAddr)
	require.Equal(t, "notify-svc-canary", cfg.ServiceName, "SERVICE_NAME 经配置读取，不在 main 散落 os.Getenv（ST8）")
	require.Equal(t, 7, cfg.WSMaxConnections)
	require.Equal(t, 3*time.Second, cfg.ShutdownGrace)
	require.Equal(t, "2525", cfg.SMTPPort)
	require.Equal(t, "u", cfg.SMTPUsername)
	require.Equal(t, "p", cfg.SMTPPassword)
	require.Equal(t, "prev-secret-value-0123456789abcd", base.JWT.SecretPrev)
}

// TestLoadSvcConfig_MissingTopic — 四个 topic 键任一为空即启动失败（GC19 禁字面量兜底）。
func TestLoadSvcConfig_MissingTopic(t *testing.T) {
	for _, missing := range []string{"KAFKA_TOPIC_ORDER", "KAFKA_TOPIC_SOURCING", "KAFKA_TOPIC_USER", "KAFKA_TOPIC_COUPON"} {
		t.Run(missing, func(t *testing.T) {
			resetViper(t)
			setRequiredEnv(t)
			setTopics(t)
			setOutboundEnv(t)
			t.Setenv(missing, "")
			_, err := config.UnmarshalBaseConfig()
			require.NoError(t, err)
			_, err = loadSvcConfig()
			require.Error(t, err, "%s 为空须启动失败", missing)
			require.Contains(t, err.Error(), missing)
		})
	}
}

// TestLoadSvcConfig_MissingRequiredKey — GC43-B 四项必需键缺失即 fail-fast。
func TestLoadSvcConfig_MissingRequiredKey(t *testing.T) {
	for _, missing := range []string{"REDIS_ADDR", "JWT_SECRET", "KAFKA_BROKERS", "MONGO_URI"} {
		t.Run(missing, func(t *testing.T) {
			resetViper(t)
			setRequiredEnv(t)
			setTopics(t)
			setOutboundEnv(t)
			t.Setenv(missing, "")
			_, err := config.UnmarshalBaseConfig()
			require.NoError(t, err)
			_, err = loadSvcConfig()
			require.Error(t, err, "%s 缺失须启动失败", missing)
		})
	}
}

// TestLoadSvcConfig_RequiredKeysFromRegistry — 必需键清单取自 GC43-B 中央目录，
// 不在 cmd 自硬编码；notify-svc 恰四项且无 mysql.*。
func TestLoadSvcConfig_RequiredKeysFromRegistry(t *testing.T) {
	keys, err := config.RequiredKeys("notify-svc")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"redis.addr", "jwt.secret", "kafka.brokers", "mongodb.uri"}, keys)
	for _, k := range keys {
		require.NotContains(t, k, "mysql")
	}
}

// TestSvcEnvBindings — 绑定表是专项键的唯一来源：校验过的键必须在表内，且 key / env 均无重复
// （漏登记的键不会被 BindEnv，.env 平键在「仅 .env 文件」场景下读不到）。
func TestSvcEnvBindings(t *testing.T) {
	keys, envs := map[string]bool{}, map[string]bool{}
	for _, b := range svcEnvBindings {
		require.NotEmpty(t, b.key)
		require.NotEmpty(t, b.env)
		require.False(t, keys[b.key], "key 重复绑定: %s", b.key)
		require.False(t, envs[b.env], "env 重复绑定: %s", b.env)
		keys[b.key], envs[b.env] = true, true
	}
	for _, k := range append(topicKeys, requiredAddrKeys...) {
		require.True(t, keys[k.key], "%s 须在绑定表内", k.key)
		require.True(t, envs[k.env], "%s 须在绑定表内", k.env)
	}
}

// TestLoadSvcConfig_MissingOutboundKey — 地址类键为空即启动失败：为空时启动期不报错，
// 运行期却整体不可用（目录调用全败 / 邮件以空发件人发出），只能靠死信告警事后发现。
func TestLoadSvcConfig_MissingOutboundKey(t *testing.T) {
	for _, missing := range []string{"USER_SVC_GRPC_ADDR", "SMTP_HOST", "SMTP_PORT", "SMTP_FROM"} {
		t.Run(missing, func(t *testing.T) {
			resetViper(t)
			setRequiredEnv(t)
			setTopics(t)
			setOutboundEnv(t)
			t.Setenv(missing, "   ")
			_, err := loadSvcConfig()
			require.Error(t, err, "%s 为空须启动失败", missing)
			require.Contains(t, err.Error(), missing)
		})
	}
}

// TestLoadSvcConfig_InvalidNumericValues — 数值键走显式解析：viper 的弱类型转换会把非法值
// 一律变成 0（端口 0 监听随机端口、连接数 0 拒绝全部握手）或纳秒级时长，且启动期不报错。
func TestLoadSvcConfig_InvalidNumericValues(t *testing.T) {
	cases := []struct{ env, value string }{
		{"HTTP_PORT", "abc"}, {"HTTP_PORT", "8089 "}, {"HTTP_PORT", "1e3"}, {"HTTP_PORT", "0"}, {"HTTP_PORT", "65536"},
		{"SMTP_PORT", "abc"}, {"SMTP_PORT", "0"}, {"SMTP_PORT", "70000"},
		{"WS_MAX_CONNECTIONS", "abc"}, {"WS_MAX_CONNECTIONS", "1e3"}, {"WS_MAX_CONNECTIONS", " 500"}, {"WS_MAX_CONNECTIONS", "0"}, {"WS_MAX_CONNECTIONS", "-1"},
		{"SHUTDOWN_GRACE", "abc"}, {"SHUTDOWN_GRACE", "5"}, {"SHUTDOWN_GRACE", "-3s"}, {"SHUTDOWN_GRACE", "500ms"}, {"SHUTDOWN_GRACE", "0"},
	}
	for _, c := range cases {
		t.Run(c.env+"="+c.value, func(t *testing.T) {
			resetViper(t)
			setRequiredEnv(t)
			setTopics(t)
			setOutboundEnv(t)
			t.Setenv(c.env, c.value)
			_, err := loadSvcConfig()
			require.Error(t, err)
			require.Contains(t, err.Error(), c.env, "错误须点名键，便于定位误配")
		})
	}

	// 合法边界值须放行。
	t.Run("boundaries_accepted", func(t *testing.T) {
		resetViper(t)
		setRequiredEnv(t)
		setTopics(t)
		setOutboundEnv(t)
		t.Setenv("HTTP_PORT", "65535")
		t.Setenv("SMTP_PORT", "1")
		t.Setenv("WS_MAX_CONNECTIONS", "1")
		t.Setenv("SHUTDOWN_GRACE", "1s")
		cfg, err := loadSvcConfig()
		require.NoError(t, err)
		require.Equal(t, ":65535", cfg.HTTPAddr)
		require.Equal(t, "1", cfg.SMTPPort)
		require.Equal(t, 1, cfg.WSMaxConnections)
		require.Equal(t, time.Second, cfg.ShutdownGrace)
	})
}
