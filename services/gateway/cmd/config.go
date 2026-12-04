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
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/cfac120/ganfanon/services/gateway/internal/ratelimit"
	"github.com/cfac120/ganfanon/services/gateway/internal/urlx"
	"github.com/spf13/viper"
)

// 监听与预算默认值（GC43 / GC53）。
const (
	defaultServiceName     = "gateway"
	defaultHTTPPort        = 8080
	defaultAdminPort       = 9080
	defaultUpstreamTimeout = 25 * time.Second
	defaultShutdownGrace   = 25 * time.Second
	maxUpstreamTimeout     = proxy.MaxUpstreamTimeout // GC53 WriteTimeout
	minSSRCookieKeyBytes   = auth.MinCookieKeyBytes
	defaultESURL           = "http://localhost:9200"
)

// restServices / grpcServices 是 §2.5 拓扑表登记的下游（各五个，无 ca-svc）。
var restServices = proxy.RESTServices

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
	ServiceName       string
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
//
// 各步骤按下列顺序执行且遇错即止：绑 env 与默认值 → 监听与预算 → 入站调优（受信代理 / CORS /
// cookie key）→ 限流 → 下游地址 → ES / S3 / 文档开关。顺序本身是口径：多错并存时先报哪一个。
func loadSvcConfig(base *config.BaseConfig) (svcConfig, error) {
	var cfg svcConfig
	if base == nil {
		return cfg, errors.New("gateway: loadSvcConfig 需要 BaseConfig")
	}
	if err := bindAndDefaultEnv(); err != nil {
		return cfg, err
	}
	if err := cfg.loadListenAndBudgets(); err != nil {
		return cfg, err
	}
	if err := cfg.loadInboundTuning(); err != nil {
		return cfg, err
	}
	if err := cfg.loadRateLimit(); err != nil {
		return cfg, err
	}
	if err := cfg.loadTargets(); err != nil {
		return cfg, err
	}
	return cfg, cfg.loadBackoffice()
}

// bindAndDefaultEnv 校验 GC43-B 必需键、绑定全部专项 env，并填代码默认值。
func bindAndDefaultEnv() error {
	required, err := config.RequiredKeys("gateway")
	if err != nil {
		return fmt.Errorf("gateway: 取必需键清单: %w", err)
	}
	if err := config.Validate(required); err != nil {
		return fmt.Errorf("gateway: 必需配置缺失: %w", err)
	}

	bindings := []struct{ key, env string }{
		{"service.name", "SERVICE_NAME"},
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
		bindings = append(bindings, struct{ key, env string }{"rest." + svc, restAddrEnv(svc)})
	}
	for _, svc := range grpcServices {
		bindings = append(bindings, struct{ key, env string }{"grpc." + string(svc), grpcAddrEnv(string(svc))})
	}
	for _, r := range roleEnvs {
		bindings = append(bindings, struct{ key, env string }{"ratelimit.role_rps." + r.role, r.env})
	}
	for _, b := range bindings {
		if err := config.BindEnv(b.key, b.env); err != nil {
			return fmt.Errorf("gateway: 绑定 %s: %w", b.env, err)
		}
	}

	viper.SetDefault("service.name", defaultServiceName)
	viper.SetDefault("http.port", defaultHTTPPort)
	viper.SetDefault("admin.port", defaultAdminPort)
	viper.SetDefault("upstream.timeout", defaultUpstreamTimeout)
	viper.SetDefault("shutdown.grace", defaultShutdownGrace)
	viper.SetDefault("ratelimit.ip_rps", ratelimit.DefaultIPRPS)
	viper.SetDefault("es.url", defaultESURL)
	viper.SetDefault("gateway.api_docs_enabled", false)
	return nil
}

// loadListenAndBudgets 读取服务名、双监听端口与两个时长预算（UPSTREAM_TIMEOUT / SHUTDOWN_GRACE）。
func (cfg *svcConfig) loadListenAndBudgets() error {
	cfg.ServiceName = strings.TrimSpace(viper.GetString("service.name"))
	if cfg.ServiceName == "" {
		cfg.ServiceName = defaultServiceName
	}

	httpPort := viper.GetInt("http.port")
	adminPort := viper.GetInt("admin.port")
	if !validPort(httpPort) || !validPort(adminPort) {
		return fmt.Errorf("gateway: 端口非法 http=%d admin=%d", httpPort, adminPort)
	}
	if httpPort == adminPort {
		return fmt.Errorf("gateway: HTTP_PORT 与 ADMIN_PORT 必须不同（均 %d）", httpPort)
	}
	cfg.HTTPAddr = ":" + strconv.Itoa(httpPort)
	cfg.AdminAddr = ":" + strconv.Itoa(adminPort)

	cfg.UpstreamTimeout = viper.GetDuration("upstream.timeout")
	if cfg.UpstreamTimeout <= 0 || cfg.UpstreamTimeout >= maxUpstreamTimeout {
		return fmt.Errorf("gateway: UPSTREAM_TIMEOUT 必须 >0 且 <%s，got %s", maxUpstreamTimeout, cfg.UpstreamTimeout)
	}
	cfg.ShutdownGrace = viper.GetDuration("shutdown.grace")
	if cfg.ShutdownGrace <= 0 {
		return fmt.Errorf("gateway: SHUTDOWN_GRACE 必须 >0，got %s", cfg.ShutdownGrace)
	}
	return nil
}

// loadInboundTuning 读取受信代理网段、CORS 白名单与 SSR cookie 密钥（装配期全部校验）。
func (cfg *svcConfig) loadInboundTuning() error {
	var err error
	cfg.TrustedProxyCIDRs, err = parseCIDRs(viper.GetString("gateway.trusted_proxy_cidrs"))
	if err != nil {
		return err
	}
	cfg.CORSOrigins, err = parseOrigins(viper.GetString("gateway.cors_origins"))
	if err != nil {
		return err
	}

	cfg.SSRCookieKey = strings.TrimSpace(viper.GetString("gateway.ssr_cookie_key"))
	if cfg.SSRCookieKey == "" {
		return errors.New("gateway: SSR_COOKIE_KEY 必填（GC55）")
	}
	keyBytes, err := base64.StdEncoding.DecodeString(cfg.SSRCookieKey)
	if err != nil {
		return fmt.Errorf("gateway: SSR_COOKIE_KEY 不是合法 base64: %w", err)
	}
	if len(keyBytes) < minSSRCookieKeyBytes {
		return fmt.Errorf("gateway: SSR_COOKIE_KEY 解码后 %d 字节，须 ≥%d", len(keyBytes), minSSRCookieKeyBytes)
	}
	return nil
}

// loadRateLimit 读取 IP 维度（默认 10，burst 由 rps 派生）与六角色维度的限流档位。
func (cfg *svcConfig) loadRateLimit() error {
	rawIPRPS := strings.TrimSpace(viper.GetString("ratelimit.ip_rps"))
	ipRPS, err := strconv.Atoi(rawIPRPS)
	if err != nil {
		return fmt.Errorf("gateway: RATELIMIT_IP_RPS 必须为整数，got %q: %w", rawIPRPS, err)
	}
	cfg.IPRPS = ipRPS
	if cfg.IPRPS == 0 {
		cfg.IPBurst = 0
	} else {
		cfg.IPBurst, err = ratelimit.BurstForRPS(cfg.IPRPS)
		if err != nil {
			return fmt.Errorf("gateway: RATELIMIT_IP_RPS: %w", err)
		}
	}
	cfg.RoleRPS = map[string]int{}
	for _, r := range roleEnvs {
		key := "ratelimit.role_rps." + r.role
		if !viper.IsSet(key) {
			continue // 缺角色不加 option：该角色不限流（GW3b）
		}
		rps := viper.GetInt(key)
		if rps <= 0 {
			return fmt.Errorf("gateway: %s 必须为正整数，got %d", r.env, rps)
		}
		cfg.RoleRPS[r.role] = rps
	}
	return nil
}

// loadTargets 读取五个 REST 下游地址与五个 Stats gRPC 地址，缺任一即失败。
func (cfg *svcConfig) loadTargets() error {
	cfg.RestTargets = map[string]string{}
	for _, svc := range restServices {
		addr := strings.TrimSpace(viper.GetString("rest." + svc))
		if addr == "" {
			return fmt.Errorf("gateway: %s 未配置", restAddrEnv(svc))
		}
		cfg.RestTargets[svc] = addr
	}
	cfg.GRPCTargets = map[dashboard.StatsService]string{}
	for _, svc := range grpcServices {
		addr := strings.TrimSpace(viper.GetString("grpc." + string(svc)))
		if addr == "" {
			return fmt.Errorf("gateway: %s 未配置", grpcAddrEnv(string(svc)))
		}
		cfg.GRPCTargets[svc] = addr
	}
	return nil
}

// loadBackoffice 读取 ES 基址与 API key、派生 S3 同源 CSP 来源，并取文档开关。
func (cfg *svcConfig) loadBackoffice() error {
	var err error
	cfg.ESURL = strings.TrimSpace(viper.GetString("es.url"))
	if err := validateESURL(cfg.ESURL); err != nil {
		return fmt.Errorf("gateway: ES_URL: %w", err)
	}
	cfg.ESAPIKey = viper.GetString("es.api_key")

	cfg.S3Origin, err = deriveS3Origin(viper.GetString("s3.public_endpoint"), viper.GetString("s3.endpoint"))
	if err != nil {
		return err
	}
	cfg.APIDocsEnabled = viper.GetString("gateway.api_docs_enabled") == "true"
	return nil
}

// svcEnvPrefix 取服务在 env 名中的前缀：<name>_SVC（如 user-svc → USER）。
func svcEnvPrefix(service string) string {
	return strings.ToUpper(strings.TrimSuffix(service, "-svc"))
}

// restAddrEnv / grpcAddrEnv 是下游地址 env 名的单一拼法：<NAME>_SVC_ADDR / <NAME>_SVC_GRPC_ADDR。
func restAddrEnv(service string) string { return svcEnvPrefix(service) + "_SVC_ADDR" }

func grpcAddrEnv(service string) string { return svcEnvPrefix(service) + "_SVC_GRPC_ADDR" }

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

// errOriginHasPath 是基址校验的统一拒绝文案：路径 / query / userinfo / fragment 任一出现即拒绝。
var errOriginHasPath = errors.New("不得含路径 / query / userinfo / fragment")

// validateOriginURL 校验纯 origin（scheme://host[:port]），装配期拒绝一切路径。
func validateOriginURL(raw string) error {
	u, err := checkServiceURL(raw)
	if err != nil {
		return err
	}
	if u.Path != "" {
		return errOriginHasPath
	}
	return nil
}

// validateESURL 与 validateOriginURL 同一规则，仅额外放行根斜杠 "/"（ES_URL 可写成 http://es:9200/）。
func validateESURL(raw string) error {
	u, err := checkServiceURL(raw)
	if err != nil {
		return err
	}
	if u.Path != "" && u.Path != "/" {
		return errOriginHasPath
	}
	return nil
}

// checkServiceURL 是两者的公共内核：http/https + host 非空（urlx），且不含 query / userinfo / fragment；
// 路径是否放行由调用方判定。解析错误的分类与文案保持不变。
func checkServiceURL(raw string) (*url.URL, error) {
	u, err := urlx.ParseHTTPURL(raw)
	if err != nil {
		switch {
		case errors.Is(err, urlx.ErrScheme):
			return u, fmt.Errorf("scheme 必须是 http/https，got %q", u.Scheme)
		case errors.Is(err, urlx.ErrNoHost):
			return u, errors.New("缺少 host")
		default:
			return u, err
		}
	}
	if u.RawQuery != "" || u.ForceQuery || u.User != nil || u.Fragment != "" || u.RawFragment != "" {
		return u, errOriginHasPath
	}
	return u, nil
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
	u, err := urlx.ParseHTTPURL(raw)
	if err != nil {
		switch {
		case errors.Is(err, urlx.ErrScheme):
			return "", fmt.Errorf("gateway: S3 endpoint scheme 非法 %q", u.Scheme)
		case errors.Is(err, urlx.ErrNoHost):
			return "", errors.New("gateway: S3 endpoint 缺少 host")
		default:
			return "", fmt.Errorf("gateway: S3 endpoint 解析失败: %w", err)
		}
	}
	return u.Scheme + "://" + u.Host, nil
}
