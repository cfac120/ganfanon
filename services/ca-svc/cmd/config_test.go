package main

import (
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 本文件覆盖 loadSvcConfig：CA_MASTER_KEY 判空 / 解码 / 32 字节长度校验、
// ShutdownGrace 缺省回退、端口缺省与 DBName 回退——C8 / GC43 语义的承载点，此前零测试。

// setupViper 重置全局 viper 并绑定 C8 必需键。loadSvcConfig 与 pkg/config 均读写 viper
// 全局实例，且 bindEnvLocked 会把 env 值回填 default 层——逐用例 Reset 防串扰
// （否则上一用例回填的 ca.master_key 残留 default 层，「缺 key」用例会误读到旧值）。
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
	}
	envs := map[string]string{
		"MYSQL_HOST": "127.0.0.1", "MYSQL_PORT": "3306", "MYSQL_USER": "root",
		"MYSQL_PASSWORD": "pw", "DB_NAME": "ca_db", "REDIS_ADDR": "127.0.0.1:6379",
	}
	for env, v := range envs {
		t.Setenv(env, v)
	}
	for _, b := range binds {
		require.NoError(t, config.BindEnv(b[0], b[1]))
	}
}

func validMasterKeyB64(t *testing.T) string {
	t.Helper()
	key := make([]byte, caMasterKeyBytes)
	for i := range key {
		key[i] = byte(i + 1)
	}
	return base64.StdEncoding.EncodeToString(key)
}

func TestLoadSvcConfig_Success(t *testing.T) {
	setupViper(t)
	t.Setenv("CA_MASTER_KEY", validMasterKeyB64(t))

	cfg, err := loadSvcConfig(&config.BaseConfig{DB: config.DBConfig{Name: "ca_db"}})
	require.NoError(t, err)

	assert.Equal(t, ":8086", cfg.HTTPAddr, "HTTP_PORT 缺省 8086（与 values.yaml 对齐）")
	assert.Equal(t, ":9086", cfg.MetricsAddr, "METRICS_PORT 缺省 9086")
	assert.Equal(t, "ca_db", cfg.DBName)
	assert.Len(t, cfg.MasterKey, caMasterKeyBytes)
	assert.Equal(t, 25*time.Second, cfg.ShutdownGrace, "SHUTDOWN_GRACE 缺省 25s（GC43/GC53）")
}

func TestLoadSvcConfig_EnvOverrides(t *testing.T) {
	setupViper(t)
	t.Setenv("CA_MASTER_KEY", validMasterKeyB64(t))
	t.Setenv("HTTP_PORT", "9090")
	t.Setenv("METRICS_PORT", "9091")
	t.Setenv("SHUTDOWN_GRACE", "40s")

	cfg, err := loadSvcConfig(&config.BaseConfig{})
	require.NoError(t, err)

	assert.Equal(t, ":9090", cfg.HTTPAddr)
	assert.Equal(t, ":9091", cfg.MetricsAddr)
	assert.Equal(t, 40*time.Second, cfg.ShutdownGrace)
	assert.Equal(t, "ca_db", cfg.DBName, "base.DB.Name 为空 → 本地裸跑回退 ca_db")
}

func TestLoadSvcConfig_MasterKeyInvalid(t *testing.T) {
	tests := []struct {
		name    string
		set     bool
		value   string
		wantSub string
	}{
		{name: "未设置", set: false, wantSub: "CA_MASTER_KEY 未设置"},
		{name: "空串", set: true, value: "", wantSub: "CA_MASTER_KEY 未设置"},
		{name: "非法 base64", set: true, value: "!!!not-base64!!!", wantSub: "decode CA_MASTER_KEY"},
		{name: "16 字节过短", set: true, value: base64.StdEncoding.EncodeToString(make([]byte, 16)),
			wantSub: "长度非法"},
		{name: "64 字节过长", set: true, value: base64.StdEncoding.EncodeToString(make([]byte, 64)),
			wantSub: "长度非法"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupViper(t)
			if tt.set {
				t.Setenv("CA_MASTER_KEY", tt.value)
			}
			_, err := loadSvcConfig(&config.BaseConfig{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantSub)
		})
	}
}

func TestLoadSvcConfig_MissingRequiredKey(t *testing.T) {
	// 不绑定 mysql.host → C8 必需键校验 fail-fast（config.Validate 语义）
	viper.Reset()
	t.Cleanup(viper.Reset)
	t.Setenv("MYSQL_PORT", "3306")
	t.Setenv("MYSQL_USER", "root")
	t.Setenv("MYSQL_PASSWORD", "pw")
	t.Setenv("DB_NAME", "ca_db")
	t.Setenv("REDIS_ADDR", "127.0.0.1:6379")
	t.Setenv("CA_MASTER_KEY", "ignored-missing-host")
	for _, b := range [][2]string{
		{"mysql.port", "MYSQL_PORT"}, {"mysql.user", "MYSQL_USER"},
		{"mysql.password", "MYSQL_PASSWORD"}, {"mysql.name", "DB_NAME"}, {"redis.addr", "REDIS_ADDR"},
	} {
		require.NoError(t, config.BindEnv(b[0], b[1]))
	}

	_, err := loadSvcConfig(&config.BaseConfig{})
	require.Error(t, err)
	var valErr *config.ValidationError
	require.ErrorAs(t, err, &valErr, "错误须经 %w 链可提取 ValidationError")
	assert.Contains(t, fmt.Sprint(valErr.Missing), "mysql.host")
}
