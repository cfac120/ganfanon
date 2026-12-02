package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/ratelimit"
	"github.com/spf13/viper"
)

// 监听与预算默认值（GC43 / GC53）。
const (
	defaultHTTPPort       = 8080
	defaultAdminPort      = 9080
	defaultUpstreamTimeout = 25 * time.Second
	defaultShutdownGrace  = 25 * time.Second
	maxUpstreamTimeout    = 30 * time.Second // GC53 WriteTimeout
	minSSRCookieKeyBytes  = 32
	defaultESURL          = "http://localhost:9200"
)

// restServices / grpcServices 是 §2.5 拓扑表登记的下游（各五个，无 ca-svc）。
var restServices = []string{"user-svc", "product-svc", "order-svc", "sourcing-svc", "notify-svc"}

var grpcServices = []dashboard.StatsService{
	dashboard.StatsOrder, dashboard.StatsUser, dashboard.StatsProduct,
	dashboard.StatsPayment, dashboard.StatsSourcing,
}

// roleEnvs 只枚举六角色（GW3b）：无 order_tracker，代码对角色维度无默认值。
var roleEnvs = []struct{ role, env string }{
	{jwtx.RoleCustomer, "RATELIMIT_ROLE_RPS_CUSTOMER"},
	{jwtx.RoleSupplier, "RATELIMIT_ROLE_RPS_SUPPLIER"},
	{jwtx.RoleSales, "RATELIMIT_ROLE_RPS_SALES"},
	{jwtx.RoleInspector, "RATELIMIT_ROLE_RPS_INSPECTOR"},
	{jwtx.RoleAdmin, "RATELIMIT_ROLE_RPS_ADMIN"},
	{jwtx.RoleSeniorAdmin, "RATELIMIT_ROLE_RPS_SENIOR_ADMIN"},
}

// svcConfig 是 gateway 的专项配置（ST8：env 名与 helm 注入一致，集中于此文件）。
type svcConfig struct {
	HTTPAddr          string
	AdminAddr         string
	UpstreamTimeout   time.Duration
	ShutdownGrace     time.Duration
	TrustedProxyCIDRs []netip.Prefix
	CORSOrigins       []string
	IPRPS             int
	IPBurst           int
	RoleRPS           map[string]int
	RestTargets       map[string]string
	GRPCTargets       map[dashboard.StatsService]string
	SSRCookieKey      string
	ESURL             string
	ESAPIKey          string
	S3Origin          string
	APIDocsEnabled    bool
}

// loadSvcConfig 先按 GC43-B 取必需键并校验，再绑定专项键、填默认值、做专项校验。
// 不复制必需键清单、不读已作废的 ENV、不以 GIN_MODE 判断生产、不重复 Helm 的非 dev CORS 硬门。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	var cfg svcConfig
	if base == nil {
		return cfg, errors.New("gateway: loadSvcConfig 需要 BaseConfig")
	}
	required, err := config.RequiredKeys("gateway")
	if err != nil {
		return cfg, fmt.Errorf("gateway: 取必需键清单: %w", err)
	}
	if err := config.Validate(required); err != nil {
		return cfg, fmt.Errorf("gateway: 必需配置缺失: %w", err)
	}

	bindings := []struct{ key, env string }{
		{"http.port", "HTTP_PORT"},
		{"admin.port", "ADMIN_PORT"},
		{"upstream.timeout", "UPSTREAM_TIMEOUT"},
		{"shutdown.grace", "SHUTDOWN_GRACE"},
		{"gateway.trusted_proxy_cidrs", "TRUSTED_PROXY_CIDRS"},
		{"gateway.cors_origins", "CORS_ORIGINS"},
		{"gateway.ssr_cookie_key", "SSR_COOKIE_KEY"},
		{"gateway.api_docs_enabled", "API_DOCS_ENABLED"},
		{"ratelimit.ip_rps", "RATELIMIT_IP_RPS"},
		{"es.url", "ES_URL"},
		{"es.api_key", "ES_API_KEY"},
		{"s3.public_endpoint", "S3_PUBLIC_ENDPOINT"},
		{"s3.endpoint", "S3_ENDPOINT"},
	}
	for _, svc := range restServices {
		bindings = append(bindings, struct{ key, env string }{"rest." + svc, envAddr(svc, false)})
	}
	for _, svc := range grpcServices {
		bindings = append(bindings, struct{ key, env string }{"grpc." + string(svc), envAddr(string(svc), true)})
	}
	for _, r := range roleEnvs {
		bindings = append(bindings, struct{ key, env string }{"ratelimit.role_rps." + r.role, r.env})
	}
	for _, b := range bindings {
		if err := config.BindEnv(b.key, b.env); err != nil {
			return cfg, fmt.Errorf("gateway: 绑定 %s: %w", b.env, err)
		}
	}

	viper.SetDefault("http.port", defaultHTTPPort)
	viper.SetDefault("admin.port", defaultAdminPort)
	viper.SetDefault("upstream.timeout", defaultUpstreamTimeout)
	viper.SetDefault("shutdown.grace", defaultShutdownGrace)
	viper.SetDefault("ratelimit.ip_rps", ratelimit.DefaultIPRPS)
	viper.SetDefault("es.url", defaultESURL)
	viper.SetDefault("gateway.api_docs_enabled", false)

	httpPort := viper.GetInt("http.port")
	adminPort := viper.GetInt("admin.port")
	if !validPort(httpPort) || !validPort(adminPort) {
		return cfg, fmt.Errorf("gateway: 端口非法 http=%d admin=%d", httpPort, adminPort)
	}
	if httpPort == adminPort {
		return cfg, fmt.Errorf("gateway: HTTP_PORT 与 ADMIN_PORT 必须不同（均 %d）", httpPort)
	}
	cfg.HTTPAddr = ":" + strconv.Itoa(httpPort)
	cfg.AdminAddr = ":" + strconv.Itoa(adminPort)

	cfg.UpstreamTimeout = viper.GetDuration("upstream.timeout")
	if cfg.UpstreamTimeout <= 0 || cfg.UpstreamTimeout >= maxUpstreamTimeout {
		return cfg, fmt.Errorf("gateway: UPSTREAM_TIMEOUT 必须 >0 且 <30s，got %s", cfg.UpstreamTimeout)
	}
	cfg.ShutdownGrace = viper.GetDuration("shutdown.grace")
	if cfg.ShutdownGrace <= 0 {
		return cfg, fmt.Errorf("gateway: SHUTDOWN_GRACE 必须 >0，got %s", cfg.ShutdownGrace)
	}

	cfg.TrustedProxyCIDRs, err = parseCIDRs(viper.GetString("gateway.trusted_proxy_cidrs"))
	if err != nil {
		return cfg, err
	}
	cfg.CORSOrigins, err = parseOrigins(viper.GetString("gateway.cors_origins"))
	if err != nil {
		return cfg, err
	}

	cfg.SSRCookieKey = strings.TrimSpace(viper.GetString("gateway.ssr_cookie_key"))
	if cfg.SSRCookieKey == "" {
		return cfg, errors.New("gateway: SSR_COOKIE_KEY 必填（GC55）")
	}
	keyBytes, err := base64.StdEncoding.DecodeString(cfg.SSRCookieKey)
	if err != nil {
		return cfg, fmt.Errorf("gateway: SSR_COOKIE_KEY 不是合法 base64: %w", err)
	}
	if len(keyBytes) < minSSRCookieKeyBytes {
		return cfg, fmt.Errorf("gateway: SSR_COOKIE_KEY 解码后 %d 字节，须 ≥%d", len(keyBytes), minSSRCookieKeyBytes)
	}

	cfg.IPRPS = viper.GetInt("ratelimit.ip_rps")
	cfg.IPBurst, err = ratelimit.BurstForRPS(cfg.IPRPS)
	if err != nil {
		return cfg, fmt.Errorf("gateway: RATELIMIT_IP_RPS: %w", err)
	}
	cfg.RoleRPS = map[string]int{}
	for _, r := range roleEnvs {
		key := "ratelimit.role_rps." + r.role
		if !viper.IsSet(key) {
			continue // 缺角色不加 option：该角色不限流（GW3b）
		}
		rps := viper.GetInt(key)
		if rps <= 0 {
			return cfg, fmt.Errorf("gateway: %s 必须为正整数，got %d", r.env, rps)
		}
		cfg.RoleRPS[r.role] = rps
	}

	cfg.RestTargets = map[string]string{}
	for _, svc := range restServices {
		addr := strings.TrimSpace(viper.GetString("rest." + svc))
		if addr == "" {
			return cfg, fmt.Errorf("gateway: %s 未配置", envAddr(svc, false))
		}
		cfg.RestTargets[svc] = addr
	}
	cfg.GRPCTargets = map[dashboard.StatsService]string{}
	for _, svc := range grpcServices {
		addr := strings.TrimSpace(viper.GetString("grpc." + string(svc)))
		if addr == "" {
			return cfg, fmt.Errorf("gateway: %s 未配置", envAddr(string(svc), true))
		}
		cfg.GRPCTargets[svc] = addr
	}

	cfg.ESURL = strings.TrimSpace(viper.GetString("es.url"))
	if err := validateOriginURL(cfg.ESURL); err != nil {
		return cfg, fmt.Errorf("gateway: ES_URL: %w", err)
	}
	cfg.ESAPIKey = viper.GetString("es.api_key")

	cfg.S3Origin, err = deriveS3Origin(viper.GetString("s3.public_endpoint"), viper.GetString("s3.endpoint"))
	if err != nil {
		return cfg, err
	}
	cfg.APIDocsEnabled = viper.GetBool("gateway.api_docs_enabled")
	return cfg, nil
}

func envAddr(service string, grpc bool) string {
	prefix := strings.ToUpper(strings.TrimSuffix(service, "-svc"))
	if grpc {
		return prefix + "_SVC_GRPC_ADDR"
	}
	return prefix + "_SVC_ADDR"
}

func validPort(p int) bool { return p > 0 && p <= 65535 }

func parseCIDRs(raw string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, fmt.Errorf("gateway: TRUSTED_PROXY_CIDRS 含非法网段 %q: %w", part, err)
		}
		out = append(out, prefix.Masked())
	}
	return out, nil
}

func parseOrigins(raw string) ([]string, error) {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if part == "*" {
			out = append(out, part)
			continue
		}
		if err := validateOriginURL(part); err != nil {
			return nil, fmt.Errorf("gateway: CORS_ORIGINS 含非法 origin %q: %w", part, err)
		}
		out = append(out, part)
	}
	return out, nil
}

func validateOriginURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scheme 必须是 http/https，got %q", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("缺少 host")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil || u.Fragment != "" {
		return errors.New("不得含路径 / query / userinfo / fragment")
	}
	return nil
}

// deriveS3Origin 按 GC47：优先 S3_PUBLIC_ENDPOINT 的 origin，空时以 http:// + S3_ENDPOINT 派生。
// gateway 仅在此消费这两个 env 用于 CSP，不拼接任何对象 URL、不持 S3 密钥。
func deriveS3Origin(publicEndpoint, endpoint string) (string, error) {
	raw := strings.TrimSpace(publicEndpoint)
	if raw == "" {
		raw = strings.TrimSpace(endpoint)
		if raw == "" {
			return "", nil // 两者皆空：CSP 退化为同源
		}
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("gateway: S3 endpoint 解析失败: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("gateway: S3 endpoint scheme 非法 %q", u.Scheme)
	}
	if u.Host == "" {
		return "", errors.New("gateway: S3 endpoint 缺少 host")
	}
	return u.Scheme + "://" + u.Host, nil
}