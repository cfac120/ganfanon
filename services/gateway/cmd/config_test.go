package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const goodCookieKey = "0123456789abcdef0123456789abcdef"

// baseEnv 是 GC43-B 必需键 + 五个 REST/gRPC 地址 + SSR key 的最小合法集合。
func baseEnv() map[string]string {
	env := map[string]string{
		"REDIS_ADDR":     "localhost:6379",
		"JWT_SECRET":     "0123456789abcdef0123456789abcdef",
		"SSR_COOKIE_KEY": base64.StdEncoding.EncodeToString([]byte(goodCookieKey)),
	}
	for _, svc := range restServices {
		env[restAddrEnv(svc)] = "localhost:8081"
	}
	for _, svc := range grpcServices {
		env[grpcAddrEnv(string(svc))] = "localhost:8081"
	}
	return env
}

// setupConfig 用临时 .env 文件装载（覆盖 config.BindEnv 的文件平键路径），
// 并可选叠加 os env；用例结束后复位 viper 与 env。
func setupConfig(t *testing.T, fileEnv, osEnv map[string]string) *config.BaseConfig {
	t.Helper()
	testutil.ObserverLogger(t) // config.Load 会写日志，需先装全局 logger
	viper.Reset()
	dir := t.TempDir()
	var sb strings.Builder
	for k, v := range fileEnv {
		sb.WriteString(k)
		sb.WriteString("=")
		sb.WriteString(v)
		sb.WriteString("\n")
	}
	path := filepath.Join(dir, ".env")
	require.NoError(t, os.WriteFile(path, []byte(sb.String()), 0o600))
	require.NoError(t, config.Load(path))
	for k, v := range osEnv {
		t.Setenv(k, v)
	}
	base, err := config.UnmarshalBaseConfig()
	require.NoError(t, err)
	t.Cleanup(viper.Reset)
	return base
}

func TestLoadSvcConfig_Defaults(t *testing.T) {
	base := setupConfig(t, baseEnv(), nil)
	cfg, err := loadSvcConfig(base)
	require.NoError(t, err)
	assert.Equal(t, "gateway", cfg.ServiceName)
	assert.Equal(t, ":8080", cfg.HTTPAddr)
	assert.Equal(t, ":9080", cfg.AdminAddr)
	assert.Equal(t, 25*time.Second, cfg.UpstreamTimeout)
	assert.Equal(t, 25*time.Second, cfg.ShutdownGrace)
	assert.Equal(t, 10, cfg.IPRPS)
	assert.Equal(t, 20, cfg.IPBurst)
	assert.Empty(t, cfg.RoleRPS, "角色维度无代码默认值")
	assert.Empty(t, cfg.TrustedProxyCIDRs)
	assert.Empty(t, cfg.CORSOrigins)
	assert.False(t, cfg.APIDocsEnabled)
	assert.Equal(t, "http://localhost:9200", cfg.ESURL)
	assert.Len(t, cfg.RestTargets, 5)
	assert.Len(t, cfg.GRPCTargets, 5)
	assert.NotContains(t, cfg.GRPCTargets, dashboard.StatsService("ca-svc"))
}

func TestLoadSvcConfig_APIDocsEnabledLiteral(t *testing.T) {
	tests := []struct {
		value string
		want  bool
	}{
		{value: "true", want: true},
		{value: "false", want: false},
		{value: "1", want: false},
		{value: "t", want: false},
		{value: "TRUE", want: false},
		{value: " true ", want: false},
		{value: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			base := setupConfig(t, baseEnv(), map[string]string{"API_DOCS_ENABLED": tt.value})
			cfg, err := loadSvcConfig(base)
			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.APIDocsEnabled)
		})
	}
}

func TestLoadSvcConfig_Failures(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(map[string]string)
		osEnv  map[string]string
	}{
		{name: "缺 redis.addr", mutate: func(m map[string]string) { delete(m, "REDIS_ADDR") }},
		{name: "缺 jwt.secret", mutate: func(m map[string]string) { delete(m, "JWT_SECRET") }},
		{name: "缺 SSR_COOKIE_KEY", mutate: func(m map[string]string) { delete(m, "SSR_COOKIE_KEY") }},
		{name: "SSR key 空串", mutate: func(m map[string]string) { m["SSR_COOKIE_KEY"] = "" }},
		{name: "SSR key 非法 base64", mutate: func(m map[string]string) { m["SSR_COOKIE_KEY"] = "!!!not-base64!!!" }},
		{name: "SSR key 解码后过短", mutate: func(m map[string]string) {
			m["SSR_COOKIE_KEY"] = base64.StdEncoding.EncodeToString([]byte("short"))
		}},
		{name: "端口冲突", osEnv: map[string]string{"ADMIN_PORT": "8080"}},
		{name: "端口非法", osEnv: map[string]string{"HTTP_PORT": "70000"}},
		{name: "upstream 为 0", osEnv: map[string]string{"UPSTREAM_TIMEOUT": "0s"}},
		{name: "upstream 达 30s", osEnv: map[string]string{"UPSTREAM_TIMEOUT": "30s"}},
		{name: "shutdown 为 0", osEnv: map[string]string{"SHUTDOWN_GRACE": "0s"}},
		{name: "非法 CIDR", osEnv: map[string]string{"TRUSTED_PROXY_CIDRS": "10.0.0.0/99"}},
		{name: "非法 origin 带路径", osEnv: map[string]string{"CORS_ORIGINS": "https://a.example/path"}},
		{name: "非法 origin 带尾部斜杠", osEnv: map[string]string{"CORS_ORIGINS": "https://a.example/"}},
		{name: "非法 origin 带空 query", osEnv: map[string]string{"CORS_ORIGINS": "https://a.example?"}},
		{name: "非法 origin 无 scheme", osEnv: map[string]string{"CORS_ORIGINS": "a.example"}},
		{name: "IP rps 负数", osEnv: map[string]string{"RATELIMIT_IP_RPS": "-3"}},
		{name: "IP rps 非整数", osEnv: map[string]string{"RATELIMIT_IP_RPS": "abc"}},
		{name: "角色 rps 为 0", osEnv: map[string]string{"RATELIMIT_ROLE_RPS_CUSTOMER": "0"}},
		{name: "角色 rps 负数", osEnv: map[string]string{"RATELIMIT_ROLE_RPS_SALES": "-1"}},
		{name: "缺 REST 地址", mutate: func(m map[string]string) { delete(m, "NOTIFY_SVC_ADDR") }},
		{name: "缺 gRPC 地址", mutate: func(m map[string]string) { delete(m, "PAYMENT_SVC_GRPC_ADDR") }},
		{name: "非法 ES_URL", osEnv: map[string]string{"ES_URL": "ftp://localhost:9200"}},
		{name: "非法 ES_URL 带空 query", osEnv: map[string]string{"ES_URL": "http://localhost:9200?"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := baseEnv()
			if tt.mutate != nil {
				tt.mutate(env)
			}
			base := setupConfig(t, env, tt.osEnv)
			_, err := loadSvcConfig(base)
			require.Error(t, err)
		})
	}
}

func TestLoadSvcConfig_IPRateLimitDisabled(t *testing.T) {
	base := setupConfig(t, baseEnv(), map[string]string{"RATELIMIT_IP_RPS": "0"})
	cfg, err := loadSvcConfig(base)
	require.NoError(t, err)
	assert.Zero(t, cfg.IPRPS)
	assert.Zero(t, cfg.IPBurst)
}

func TestLoadSvcConfig_OSEnvOverridesFile(t *testing.T) {
	base := setupConfig(t, baseEnv(), map[string]string{
		"HTTP_PORT": "18080", "ADMIN_PORT": "19080",
		"UPSTREAM_TIMEOUT": "10s", "SHUTDOWN_GRACE": "5s",
		"RATELIMIT_IP_RPS":            "7",
		"RATELIMIT_ROLE_RPS_CUSTOMER": "5", "RATELIMIT_ROLE_RPS_SENIOR_ADMIN": "20",
		"TRUSTED_PROXY_CIDRS": "10.0.0.0/8, fd00::/8",
		"CORS_ORIGINS":        "https://a.example,https://b.example",
		"API_DOCS_ENABLED":    "true",
		"S3_PUBLIC_ENDPOINT":  "https://s3.example.com:9000/bucket",
	})
	cfg, err := loadSvcConfig(base)
	require.NoError(t, err)
	assert.Equal(t, ":18080", cfg.HTTPAddr)
	assert.Equal(t, ":19080", cfg.AdminAddr)
	assert.Equal(t, 10*time.Second, cfg.UpstreamTimeout)
	assert.Equal(t, 5*time.Second, cfg.ShutdownGrace)
	assert.Equal(t, 7, cfg.IPRPS)
	assert.Equal(t, 14, cfg.IPBurst)
	assert.Equal(t, map[string]int{jwtx.RoleCustomer: 5, jwtx.RoleSeniorAdmin: 20}, cfg.RoleRPS)
	assert.Len(t, cfg.TrustedProxyCIDRs, 2)
	assert.Equal(t, []string{"https://a.example", "https://b.example"}, cfg.CORSOrigins)
	assert.True(t, cfg.APIDocsEnabled)
	assert.Equal(t, "https://s3.example.com:9000", cfg.S3Origin, "只取 origin，丢弃路径")
}

func TestLoadSvcConfig_S3OriginDerivation(t *testing.T) {
	t.Run("public 为空时以 http + S3_ENDPOINT 派生", func(t *testing.T) {
		base := setupConfig(t, baseEnv(), map[string]string{"S3_ENDPOINT": "localhost:9000"})
		cfg, err := loadSvcConfig(base)
		require.NoError(t, err)
		assert.Equal(t, "http://localhost:9000", cfg.S3Origin)
	})
	t.Run("两者皆空退化为同源", func(t *testing.T) {
		base := setupConfig(t, baseEnv(), nil)
		cfg, err := loadSvcConfig(base)
		require.NoError(t, err)
		assert.Empty(t, cfg.S3Origin)
	})
}

// TestLoadSvcConfig_NoOrderTrackerRole 守住 GW3b：第七角色 env 不被消费。
func TestLoadSvcConfig_NoOrderTrackerRole(t *testing.T) {
	base := setupConfig(t, baseEnv(), map[string]string{
		"RATELIMIT_ROLE_RPS_ORDER_TRACKER": "5",
		"RATELIMIT_ROLE_RPS_CUSTOMER":      "5",
	})
	cfg, err := loadSvcConfig(base)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{jwtx.RoleCustomer: 5}, cfg.RoleRPS)
	assert.NotContains(t, cfg.RoleRPS, "order_tracker")
}

// TestServiceURLValidators 锁定两个基址校验器的口径：origin 禁任何路径；ES 基址仅额外放行根斜杠。
func TestServiceURLValidators(t *testing.T) {
	const hasPath = "不得含路径 / query / userinfo / fragment"
	for _, tc := range []struct {
		raw, wantErr string // wantErr 为空表示通过
	}{
		{"https://app.example.com", ""},
		{"https://app.example.com/", hasPath},
		{"https://app.example.com?", hasPath},
		{"https://u:p@app.example.com", hasPath},
		{"https://app.example.com#x", hasPath},
		{"https://app.example.com/bucket", hasPath},
		{"app.example.com", `scheme 必须是 http/https，got ""`},
		{"ftp://app.example.com", `scheme 必须是 http/https，got "ftp"`},
		{"http://", "缺少 host"},
		{"http://[::1", `parse "http://[::1"`},
	} {
		t.Run("origin "+tc.raw, func(t *testing.T) {
			err := validateOriginURL(tc.raw)
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}

	assert.NoError(t, validateESURL("http://es:9200"))
	assert.NoError(t, validateESURL("http://es:9200/"))
	assert.EqualError(t, validateESURL("http://es:9200/es"), hasPath)
	assert.EqualError(t, validateESURL("http://es:9200/?"), hasPath)
	assert.ErrorContains(t, validateESURL("ftp://es:9200"), `scheme 必须是 http/https，got "ftp"`)
}

func TestLoadSvcConfig_NilBase(t *testing.T) {
	_, err := loadSvcConfig(nil)
	require.Error(t, err)
}

// TestLoadSvcConfig_UpstreamTimeoutBoundMessage 锁定 UPSTREAM_TIMEOUT 上界拒绝文案。
func TestLoadSvcConfig_UpstreamTimeoutBoundMessage(t *testing.T) {
	base := setupConfig(t, baseEnv(), map[string]string{"UPSTREAM_TIMEOUT": "31s"})
	_, err := loadSvcConfig(base)
	require.ErrorContains(t, err, "gateway: UPSTREAM_TIMEOUT 必须 >0 且 <30s，got 31s")
}
