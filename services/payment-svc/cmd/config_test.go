package main

import (
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 本文件覆盖 loadSvcConfig：PAYMENT_HMAC_KEY 判空 / 原始字节（不 base64 解码）/
// ≥32B 长度校验、KAFKA_TOPIC_PAYMENT 判空、端口与停机缺省（GC43 / GC53 / ST8）。

// setupViper 重置全局 viper 并绑定 GC43-B 的 payment-svc 必需键（键清单承载点 =
// pkg/config.serviceRequiredKeys，此处只复用同一张 binds 表构造前置，不复制清单）。
func setupViper(t *testing.T) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)

	binds := [][2]string{
		{"mysql.host", "MYSQL_HOST"},
		{"mysql.port", "MYSQL_PORT"},
		{"mysql.user", "MYSQL_USER"},
		{"mysql.password", "MYSQL_PASSWORD"},
		{"mysql.name", "DB_NAME"},
		{"redis.addr", "REDIS_ADDR"},
		{"jwt.secret", "JWT_SECRET"},
		{"kafka.brokers", "KAFKA_BROKERS"},
	}
	envs := map[string]string{
		"SERVICE_NAME": "payment-svc",
		"MYSQL_HOST":   "127.0.0.1", "MYSQL_PORT": "3306", "MYSQL_USER": "root",
		"MYSQL_PASSWORD": "pw", "DB_NAME": "payment_db", "REDIS_ADDR": "127.0.0.1:6379",
		"JWT_SECRET": "0123456789012345678901234567890123456789012", "KAFKA_BROKERS": "127.0.0.1:9094",
	}
	for env, v := range envs {
		t.Setenv(env, v)
	}
	for _, b := range binds {
		require.NoError(t, config.BindEnv(b[0], b[1]))
	}
}

func baseCfg() *config.BaseConfig {
	return &config.BaseConfig{DB: config.DBConfig{Name: "payment_db"}}
}

// TestLoadSvcConfig_Valid 32B 密钥按原始字节使用（含 base64 特殊字符，证明不解码）、
// topic 透传、端口与停机缺省 8085 / 9085 / 25s。
func TestLoadSvcConfig_Valid(t *testing.T) {
	setupViper(t)
	key := strings.Repeat("a", 29) + "+/=" // 32 字节、含 base64 特殊字符
	t.Setenv("PAYMENT_HMAC_KEY", key)
	t.Setenv("KAFKA_TOPIC_PAYMENT", "payment-events")

	cfg, err := loadSvcConfig(baseCfg())
	require.NoError(t, err)
	assert.Equal(t, []byte(key), cfg.HMACKey, "密钥必须取 env 原始字节，不得 base64 解码")
	assert.Equal(t, "payment-events", cfg.KafkaTopicPayment)
	assert.Equal(t, ":8085", cfg.HTTPAddr)
	assert.Equal(t, ":9085", cfg.MetricsAddr)
	assert.Equal(t, 25*time.Second, cfg.ShutdownGrace)
}

// TestLoadSvcConfig_HMACKeyMissing 空串 → error（先判空再判长度，PAY2 登记口径）。
func TestLoadSvcConfig_HMACKeyMissing(t *testing.T) {
	setupViper(t)
	t.Setenv("PAYMENT_HMAC_KEY", "")
	t.Setenv("KAFKA_TOPIC_PAYMENT", "payment-events")

	_, err := loadSvcConfig(baseCfg())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "PAYMENT_HMAC_KEY")
}

// TestLoadSvcConfig_HMACKeyTooShort 31B → error（≥32B 硬门槛）。
func TestLoadSvcConfig_HMACKeyTooShort(t *testing.T) {
	setupViper(t)
	t.Setenv("PAYMENT_HMAC_KEY", "0123456789012345678901234567890") // 31B
	t.Setenv("KAFKA_TOPIC_PAYMENT", "payment-events")

	_, err := loadSvcConfig(baseCfg())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "PAYMENT_HMAC_KEY")
}

// TestLoadSvcConfig_TopicEmpty topic 空串 → error（GC19：topic 经注入，不得硬编码兜底）。
func TestLoadSvcConfig_TopicEmpty(t *testing.T) {
	setupViper(t)
	t.Setenv("PAYMENT_HMAC_KEY", "0123456789abcdef0123456789abcdef")
	t.Setenv("KAFKA_TOPIC_PAYMENT", "")

	_, err := loadSvcConfig(baseCfg())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "KAFKA_TOPIC_PAYMENT")
}

// TestLoadSvcConfig_Overrides 端口与停机预算的显式注入生效。
func TestLoadSvcConfig_Overrides(t *testing.T) {
	setupViper(t)
	t.Setenv("PAYMENT_HMAC_KEY", "0123456789abcdef0123456789abcdef")
	t.Setenv("KAFKA_TOPIC_PAYMENT", "payment-events")
	t.Setenv("HTTP_PORT", "9999")
	t.Setenv("METRICS_PORT", "9998")
	t.Setenv("SHUTDOWN_GRACE", "10s")

	cfg, err := loadSvcConfig(baseCfg())
	require.NoError(t, err)
	assert.Equal(t, ":9999", cfg.HTTPAddr)
	assert.Equal(t, ":9998", cfg.MetricsAddr)
	assert.Equal(t, 10*time.Second, cfg.ShutdownGrace)
}
