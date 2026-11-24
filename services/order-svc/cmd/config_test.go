package main

import (
	"net/netip"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupViper(t *testing.T) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	binds := [][2]string{
		{"mysql.host", "MYSQL_HOST"}, {"mysql.port", "MYSQL_PORT"},
		{"mysql.user", "MYSQL_USER"}, {"mysql.password", "MYSQL_PASSWORD"},
		{"mysql.name", "DB_NAME"}, {"redis.addr", "REDIS_ADDR"},
		{"jwt.secret", "JWT_SECRET"}, {"kafka.brokers", "KAFKA_BROKERS"},
		{"s3.endpoint", "S3_ENDPOINT"}, {"s3.access_key", "S3_ACCESS_KEY"}, {"s3.secret_key", "S3_SECRET_KEY"},
	}
	envs := map[string]string{
		"SERVICE_NAME": "order-svc",
		"MYSQL_HOST":   "127.0.0.1", "MYSQL_PORT": "3306", "MYSQL_USER": "root",
		"MYSQL_PASSWORD": "pw", "DB_NAME": "order_db", "REDIS_ADDR": "127.0.0.1:6379",
		"JWT_SECRET": "0123456789012345678901234567890123456789012", "KAFKA_BROKERS": "127.0.0.1:9094",
		"S3_ENDPOINT": "127.0.0.1:9000", "S3_ACCESS_KEY": "ak", "S3_SECRET_KEY": "sk",
		"KAFKA_TOPIC_ORDER": "order-events", "KAFKA_TOPIC_SOURCING": "sourcing-events", "KAFKA_TOPIC_PAYMENT": "payment-events",
		"PAYMENT_SVC_GRPC_ADDR": "127.0.0.1:8085", "CA_SVC_GRPC_ADDR": "127.0.0.1:8086",
		"PRODUCT_SVC_GRPC_ADDR": "127.0.0.1:8082", "USER_SVC_GRPC_ADDR": "127.0.0.1:8081",
	}
	for env, v := range envs {
		t.Setenv(env, v)
	}
	for _, b := range binds {
		require.NoError(t, config.BindEnv(b[0], b[1]))
	}
}

func baseCfg() *config.BaseConfig {
	return &config.BaseConfig{DB: config.DBConfig{Name: "order_db"}}
}

// TestLoadSvcConfig_Valid — 默认值：HTTP 8083 / 窗口 72h / Outbox 5s/100 / 关停 25s；
// 四地址三 topic 透传。
func TestLoadSvcConfig_Valid(t *testing.T) {
	setupViper(t)
	cfg, err := loadSvcConfig(baseCfg())
	require.NoError(t, err)
	assert.Equal(t, "order-svc", cfg.ServiceName)
	assert.Equal(t, ":8083", cfg.HTTPAddr)
	assert.Equal(t, "order_db", cfg.DBName)
	require.Len(t, cfg.TrustedProxyCIDRs, 2)
	assert.Equal(t, "127.0.0.1/32", cfg.TrustedProxyCIDRs[0].String())
	assert.Equal(t, "::1/128", cfg.TrustedProxyCIDRs[1].String())
	assert.Equal(t, 72*time.Hour, cfg.QuoteWindow)
	assert.Equal(t, 5*time.Second, cfg.OutboxPollInterval)
	assert.Equal(t, 100, cfg.OutboxBatchSize)
	assert.Equal(t, 25*time.Second, cfg.ShutdownGrace)
	assert.Equal(t, "order-events", cfg.KafkaTopicOrder)
	assert.Equal(t, "sourcing-events", cfg.KafkaTopicSourcing)
	assert.Equal(t, "payment-events", cfg.KafkaTopicPayment)
	assert.Equal(t, "127.0.0.1:8085", cfg.PaymentAddr)
	assert.Equal(t, "127.0.0.1:8086", cfg.CAAddr)
	assert.Equal(t, "127.0.0.1:8082", cfg.ProductAddr)
	assert.Equal(t, "127.0.0.1:8081", cfg.UserAddr)
}

// TestLoadSvcConfig_RequiredKeys — GC43-B 十一项必需键缺失 / 空串均启动失败。
func TestLoadSvcConfig_RequiredKeys(t *testing.T) {
	for _, key := range []string{"MYSQL_HOST", "MYSQL_PORT", "MYSQL_USER", "MYSQL_PASSWORD", "DB_NAME", "REDIS_ADDR", "JWT_SECRET", "KAFKA_BROKERS", "S3_ENDPOINT", "S3_ACCESS_KEY", "S3_SECRET_KEY"} {
		t.Run("缺失 "+key, func(t *testing.T) {
			setupViper(t)
			t.Setenv(key, "")
			_, err := loadSvcConfig(baseCfg())
			require.Error(t, err)
		})
	}
	t.Run("DB_NAME 取 base 无代码回退", func(t *testing.T) {
		setupViper(t)
		t.Setenv("DB_NAME", "custom_db")
		cfg, err := loadSvcConfig(&config.BaseConfig{DB: config.DBConfig{Name: "custom_db"}})
		require.NoError(t, err)
		assert.Equal(t, "custom_db", cfg.DBName, "DBName 只取 base.DB.Name，无硬编码回退")
	})
}

// TestLoadSvcConfig_ServiceValidation — 四地址 / 三 topic 空串、窗口非法、Outbox/关停非法。
func TestLoadSvcConfig_ServiceValidation(t *testing.T) {
	cases := []struct{ env, val string }{
		{"PAYMENT_SVC_GRPC_ADDR", ""}, {"CA_SVC_GRPC_ADDR", ""},
		{"PRODUCT_SVC_GRPC_ADDR", ""}, {"USER_SVC_GRPC_ADDR", ""},
		{"KAFKA_TOPIC_ORDER", ""}, {"KAFKA_TOPIC_SOURCING", ""}, {"KAFKA_TOPIC_PAYMENT", ""},
		{"SOURCING_QUOTE_WINDOW_HOURS", "0"}, {"SOURCING_QUOTE_WINDOW_HOURS", "-1"},
		{"SOURCING_QUOTE_WINDOW_HOURS", "abc"}, {"SOURCING_QUOTE_WINDOW_HOURS", "1.5"},
		{"OUTBOX_POLL_INTERVAL", "0s"}, {"OUTBOX_BATCH_SIZE", "0"}, {"SHUTDOWN_GRACE", "0s"},
		{"TRUSTED_PROXY_CIDRS", "not-a-cidr"}, {"TRUSTED_PROXY_CIDRS", "10.0.0.0/24, bad"},
		{"SERVICE_NAME", ""},
	}
	for _, c := range cases {
		t.Run(c.env+"="+c.val, func(t *testing.T) {
			setupViper(t)
			t.Setenv(c.env, c.val)
			_, err := loadSvcConfig(baseCfg())
			require.Error(t, err)
		})
	}
	t.Run("SERVICE_NAME 覆盖", func(t *testing.T) {
		setupViper(t)
		t.Setenv("SERVICE_NAME", "order-canary")
		cfg, err := loadSvcConfig(baseCfg())
		require.NoError(t, err)
		assert.Equal(t, "order-canary", cfg.ServiceName)
	})
	t.Run("窗口与端口覆盖", func(t *testing.T) {
		setupViper(t)
		t.Setenv("SOURCING_QUOTE_WINDOW_HOURS", "48")
		t.Setenv("HTTP_PORT", "9083")
		cfg, err := loadSvcConfig(baseCfg())
		require.NoError(t, err)
		assert.Equal(t, 48*time.Hour, cfg.QuoteWindow)
		assert.Equal(t, ":9083", cfg.HTTPAddr)
	})
	t.Run("受信代理网段覆盖", func(t *testing.T) {
		setupViper(t)
		t.Setenv("TRUSTED_PROXY_CIDRS", "10.20.0.0/16, 2001:db8::/32")
		cfg, err := loadSvcConfig(baseCfg())
		require.NoError(t, err)
		require.Len(t, cfg.TrustedProxyCIDRs, 2)
		assert.True(t, cfg.TrustedProxyCIDRs[0].Contains(netip.MustParseAddr("10.20.3.4")))
		assert.True(t, cfg.TrustedProxyCIDRs[1].Contains(netip.MustParseAddr("2001:db8::1")))
	})
}
