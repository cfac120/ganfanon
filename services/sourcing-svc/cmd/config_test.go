package main

import (
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 本文件覆盖 loadSvcConfig（组件⑨骨架 1）：GC43-B 八项必需键（DB_NAME 缺失/空串均失败）、
// 三个 topic 非空注入（不硬编码默认）、报价窗口严格正整数、其余默认/覆盖。
// 键清单承载点 = pkg/config.serviceRequiredKeys，此处只复用同一张 binds 表构造前置。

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
		"SERVICE_NAME": "sourcing-svc",
		"MYSQL_HOST":   "127.0.0.1", "MYSQL_PORT": "3306", "MYSQL_USER": "root",
		"MYSQL_PASSWORD": "pw", "DB_NAME": "sourcing_db", "REDIS_ADDR": "127.0.0.1:6379",
		"JWT_SECRET": "0123456789012345678901234567890123456789012", "KAFKA_BROKERS": "127.0.0.1:9094",
		"KAFKA_TOPIC_SOURCING": "sourcing-events",
		"KAFKA_TOPIC_ORDER":    "order-events",
		"KAFKA_TOPIC_USER":     "user-events",
	}
	for env, v := range envs {
		t.Setenv(env, v)
	}
	for _, b := range binds {
		require.NoError(t, config.BindEnv(b[0], b[1]))
	}
}

func baseCfg() *config.BaseConfig {
	return &config.BaseConfig{DB: config.DBConfig{Name: "sourcing_db"}}
}

// TestLoadSvcConfig_Valid 默认值：HTTP 8084、窗口 72h、Outbox 5s/100、关停 25s；
// topic / 服务名透传。
func TestLoadSvcConfig_Valid(t *testing.T) {
	setupViper(t)

	cfg, err := loadSvcConfig(baseCfg())
	require.NoError(t, err)
	assert.Equal(t, "sourcing-svc", cfg.ServiceName)
	assert.Equal(t, ":8084", cfg.HTTPAddr)
	assert.Equal(t, "sourcing_db", cfg.DBName)
	assert.Equal(t, 72*time.Hour, cfg.QuoteWindow)
	assert.Equal(t, 5*time.Second, cfg.OutboxPollInterval)
	assert.Equal(t, 100, cfg.OutboxBatchSize)
	assert.Equal(t, 25*time.Second, cfg.ShutdownGrace)
	assert.Equal(t, "sourcing-events", cfg.KafkaTopicSourcing)
	assert.Equal(t, "order-events", cfg.KafkaTopicOrder)
	assert.Equal(t, "user-events", cfg.KafkaTopicUser)
}

// TestLoadSvcConfig_RequiredKeys 八项逐一缺失 / DB_NAME 空串 → error（GC43-B 中央目录，
// 不得自硬编码清单——错误来自 config.Validate）。
func TestLoadSvcConfig_RequiredKeys(t *testing.T) {
	cases := []struct{ env, val string }{
		{"MYSQL_HOST", ""}, {"MYSQL_PORT", ""}, {"MYSQL_USER", ""}, {"MYSQL_PASSWORD", ""},
		{"DB_NAME", ""}, {"REDIS_ADDR", ""}, {"JWT_SECRET", ""}, {"KAFKA_BROKERS", ""},
	}
	for _, tc := range cases {
		t.Run(tc.env, func(t *testing.T) {
			setupViper(t)
			t.Setenv(tc.env, tc.val)

			_, err := loadSvcConfig(baseCfg())
			require.Error(t, err, "%s 缺失/空串必须启动失败", tc.env)
		})
	}
}

// TestLoadSvcConfig_TopicsRequired 三个 topic 任一缺失/空串 → error（topic 经注入，
// 不得硬编码默认值，GC19 / R540-1）。
func TestLoadSvcConfig_TopicsRequired(t *testing.T) {
	for _, env := range []string{"KAFKA_TOPIC_SOURCING", "KAFKA_TOPIC_ORDER", "KAFKA_TOPIC_USER"} {
		t.Run(env, func(t *testing.T) {
			setupViper(t)
			t.Setenv(env, "")

			_, err := loadSvcConfig(baseCfg())
			require.Error(t, err, "%s 缺失必须启动失败", env)
		})
	}
}

// TestLoadSvcConfig_QuoteWindow 报价窗口：缺省 72；显式正整数；0 / 负数 / 非整数启动失败
// （EV8 ② 同键注入口径；本键可选、不入 GC43-B）。
func TestLoadSvcConfig_QuoteWindow(t *testing.T) {
	t.Run("显式正整数生效", func(t *testing.T) {
		setupViper(t)
		t.Setenv("SOURCING_QUOTE_WINDOW_HOURS", "48")

		cfg, err := loadSvcConfig(baseCfg())
		require.NoError(t, err)
		assert.Equal(t, 48*time.Hour, cfg.QuoteWindow)
	})
	for _, bad := range []string{"0", "-1", "abc", "1.5", "2562048", "9223372036854775807"} {
		t.Run("非法值_"+bad, func(t *testing.T) {
			setupViper(t)
			t.Setenv("SOURCING_QUOTE_WINDOW_HOURS", bad)

			_, err := loadSvcConfig(baseCfg())
			require.Error(t, err, "%s 必须启动失败", bad)
		})
	}
}

// TestLoadSvcConfig_Overrides HTTP_PORT / OUTBOX_* / SHUTDOWN_GRACE 显式注入生效。
func TestLoadSvcConfig_Overrides(t *testing.T) {
	setupViper(t)
	t.Setenv("HTTP_PORT", "9999")
	t.Setenv("OUTBOX_POLL_INTERVAL", "10s")
	t.Setenv("OUTBOX_BATCH_SIZE", "50")
	t.Setenv("SHUTDOWN_GRACE", "10s")

	cfg, err := loadSvcConfig(baseCfg())
	require.NoError(t, err)
	assert.Equal(t, ":9999", cfg.HTTPAddr)
	assert.Equal(t, 10*time.Second, cfg.OutboxPollInterval)
	assert.Equal(t, 50, cfg.OutboxBatchSize)
	assert.Equal(t, 10*time.Second, cfg.ShutdownGrace)
}

// TestLoadSvcConfig_InvalidDurations Outbox / 关停非法时长串 → error。
func TestLoadSvcConfig_InvalidDurations(t *testing.T) {
	for _, tc := range []struct{ env, val string }{
		{"OUTBOX_POLL_INTERVAL", "not-a-duration"},
		{"SHUTDOWN_GRACE", "not-a-duration"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			setupViper(t)
			t.Setenv(tc.env, tc.val)

			_, err := loadSvcConfig(baseCfg())
			require.Error(t, err)
		})
	}
}
