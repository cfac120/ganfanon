// Package testkit 提供 E2E 黑盒测试的公共底座：配置、命名空间、HTTP 客户端与证据。
// 阶段 1 建立 Config.Load / New / 最小 HTTP client；后续阶段在此扩展。
package testkit

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	mysql "github.com/go-sql-driver/mysql"
)

// defaultRunID 每个测试进程生成一次：未显式设 E2E_RUN_ID 时，同一进程内全部测试共享同一 RunID，
// 证据落同一 tmp/e2e/<RunID>（总述 §5.4），避免按测试碎片化。
// 进程边界：`go test -p=1` 下每个包是独立进程，各自生成 RunID → 证据目录按包分裂、fixture
// 命名空间也不一致。一轮跨多包时须由入口统一导出 E2E_RUN_ID（make e2e* 与 CI 的 E2E Tests
// job 已这样做）；直接调 go test 跑多包时没有这层入口，是最小入口而非完整一轮。
var defaultRunID = sync.OnceValue(genRunID)

// Config 是 E2E 测试专用配置（E2E_ 前缀，避免与 GC43 业务 env 混淆）。
// 相对路径一律相对仓库根解析（总述 §5.4），不依赖 go test 工作目录。
type Config struct {
	RepoRoot string

	BaseURL       string
	WSURL         string
	MailpitURL    string
	ESURL         string
	PrometheusURL string
	JaegerURL     string

	RunID       string
	EvidenceDir string // 绝对路径
	MediaDir    string // 绝对路径

	AsyncTimeout        time.Duration
	RateLimitRPS        int
	NegativeLoginBudget int

	BootstrapAdminEmail    string
	BootstrapAdminPassword string
	JWTSecret              string

	APIDocsEnabled  bool
	AllowDisruption bool

	// 只读观察 DSN（6 库各一个仅 SELECT 账号，由 e2e-bootstrap 创建并导出；总述 §5.4）。
	// journey/resilience 必需（缺失在 fixture 入口 Fatal），smoke/contract 可选。键名见 ObserverDSNKeys。
	ObserverDSNs map[string]string

	// ./disruptive 专用 Redis 凭据：仅 AllowDisruption=true 时解析（总述 §5.4）。
	RedisAddr     string
	RedisUsername string
	RedisPassword string
}

// ObserverDSNKeys 是 6 个只读观察 DSN 的环境键（服务名 → env key）。e2e-bootstrap 以同名键导出。
var ObserverDSNKeys = map[string]string{
	"user":     "E2E_OBSERVER_DSN_USER",
	"product":  "E2E_OBSERVER_DSN_PRODUCT",
	"order":    "E2E_OBSERVER_DSN_ORDER",
	"sourcing": "E2E_OBSERVER_DSN_SOURCING",
	"payment":  "E2E_OBSERVER_DSN_PAYMENT",
	"ca":       "E2E_OBSERVER_DSN_CA",
}

// ObserverServices 是 6 个观察库的固定顺序（断言/遍历用）。
var ObserverServices = []string{"user", "product", "order", "sourcing", "payment", "ca"}

// Load 解析配置并做安全启动检查。返回 error 由调用方（New）转 t.Fatal，
// 不 Skip（总述 §5.4：必需 URL/身份缺失直接 Fatal）。
func Load() (*Config, error) {
	root, err := findRepoRoot()
	if err != nil {
		return nil, err
	}

	runID := envOr("E2E_RUN_ID", "")
	if runID == "" {
		runID = defaultRunID()
	}
	// RunID 与 fixtures 命名空间同口径（1–12 字符 [A-Za-z0-9_-]）：它会拼进证据目录与
	// 业务标识，非法值在 Load 即拒，不留到 fixture 阶段或拼出含分隔符的路径。
	if !runIDRe.MatchString(runID) {
		return nil, fmt.Errorf("E2E_RUN_ID %q 非法：须 1–12 字符 [A-Za-z0-9_-]", runID)
	}

	asyncTimeout, err := envDuration("E2E_ASYNC_TIMEOUT", 45*time.Second)
	if err != nil {
		return nil, err
	}
	if asyncTimeout <= 0 {
		return nil, fmt.Errorf("E2E_ASYNC_TIMEOUT=%v 非法：须为正时长", asyncTimeout)
	}
	rateLimitRPS, err := envInt("E2E_RATE_LIMIT_RPS", 8)
	if err != nil {
		return nil, err
	}
	if rateLimitRPS < 1 || rateLimitRPS > 9 {
		return nil, fmt.Errorf("E2E_RATE_LIMIT_RPS=%d 非法：须在 1–9（低于 gateway IP 桶 10 rps）", rateLimitRPS)
	}
	negativeLoginBudget, err := envInt("E2E_NEGATIVE_LOGIN_BUDGET", 15)
	if err != nil {
		return nil, err
	}
	apiDocsEnabled, err := envBool("E2E_API_DOCS_ENABLED", true)
	if err != nil {
		return nil, err
	}
	allowDisruption, err := envBool("E2E_ALLOW_DISRUPTION", false)
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		RepoRoot:               root,
		RunID:                  runID,
		AsyncTimeout:           asyncTimeout,
		RateLimitRPS:           rateLimitRPS,
		NegativeLoginBudget:    negativeLoginBudget,
		APIDocsEnabled:         apiDocsEnabled,
		AllowDisruption:        allowDisruption,
		BootstrapAdminEmail:    os.Getenv("E2E_BOOTSTRAP_ADMIN_EMAIL"),
		BootstrapAdminPassword: os.Getenv("E2E_BOOTSTRAP_ADMIN_PASSWORD"),
		JWTSecret:              os.Getenv("E2E_JWT_SECRET"),
	}

	// URL 键：默认 loopback，拒绝非法 URL、不支持协议与非本地地址（远程复用须后续显式许可）。
	httpSchemes := []string{"http", "https"}
	wsSchemes := []string{"ws", "wss"}
	urlKeys := []struct {
		env     string
		def     string
		dst     *string
		schemes []string
	}{
		{"E2E_BASE_URL", "http://127.0.0.1:8080", &cfg.BaseURL, httpSchemes},
		{"E2E_WS_URL", "ws://127.0.0.1:8089/ws/chat", &cfg.WSURL, wsSchemes},
		{"E2E_MAILPIT_URL", "http://127.0.0.1:8025", &cfg.MailpitURL, httpSchemes},
		{"E2E_ES_URL", "http://127.0.0.1:9200", &cfg.ESURL, httpSchemes},
		{"E2E_PROMETHEUS_URL", "http://127.0.0.1:9090", &cfg.PrometheusURL, httpSchemes},
		{"E2E_JAEGER_URL", "http://127.0.0.1:16686", &cfg.JaegerURL, httpSchemes},
	}
	for _, uk := range urlKeys {
		raw := envOr(uk.env, uk.def)
		if err := validateLoopbackURL(raw, uk.schemes...); err != nil {
			return nil, fmt.Errorf("%s: %w", uk.env, err)
		}
		*uk.dst = raw
	}

	// 证据目录：相对仓库根解析；落在 e2e/ 内直接拒绝（污染源码 + 误提交风险）。
	cfg.EvidenceDir = resolvePath(root, envOr("E2E_EVIDENCE_DIR", filepath.Join("tmp", "e2e", runID)))
	if insideDir(cfg.EvidenceDir, filepath.Join(root, "e2e")) {
		return nil, fmt.Errorf("E2E_EVIDENCE_DIR %q 落在 e2e/ 内：证据须落仓库根 tmp/，不得污染源码目录", cfg.EvidenceDir)
	}
	cfg.MediaDir = resolvePath(root, envOr("E2E_MEDIA_DIR", filepath.Join("e2e", "testdata", "media")))

	// Redis 凭据仅在破坏性开关打开时解析，其余套件不读取（总述 §5.4）。
	if cfg.AllowDisruption {
		cfg.RedisAddr = envOr("E2E_REDIS_ADDR", "127.0.0.1:6379")
		if err := validateLoopbackHostPort(cfg.RedisAddr); err != nil {
			return nil, fmt.Errorf("E2E_REDIS_ADDR: %w", err)
		}
		cfg.RedisUsername = os.Getenv("E2E_REDIS_USERNAME")
		cfg.RedisPassword = os.Getenv("E2E_REDIS_PASSWORD")
	}

	// 只读观察 DSN：存在即校验 loopback；缺失留空（journey/resilience 在 fixture 入口强制必需）。
	cfg.ObserverDSNs = map[string]string{}
	for _, svc := range ObserverServices {
		key := ObserverDSNKeys[svc]
		raw := os.Getenv(key)
		if raw == "" {
			continue
		}
		if err := validateLoopbackDSN(raw); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		cfg.ObserverDSNs[svc] = raw
	}

	return cfg, nil
}

// validateLoopbackDSN 校验 MySQL DSN 并强制 loopback 主机（默认只允许本地，总述 §5.4）。
// 用驱动同款 mysql.ParseDSN 解析（取最后一个 @ 前的 net/addr），再校验解析后的主机——
// 避免手写解析取首个 @tcp( 而被多段 DSN（首个 loopback、末个远程）绕过。口令不回显。
func validateLoopbackDSN(dsn string) error {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return fmt.Errorf("DSN 解析失败: %w", err)
	}
	if cfg.DBName == "" {
		return fmt.Errorf("DSN 缺 dbname")
	}
	if cfg.Net != "tcp" {
		return fmt.Errorf("DSN 须为 tcp 网络（拒 unix socket 等）")
	}
	if err := validateLoopbackHostPort(cfg.Addr); err != nil {
		return fmt.Errorf("DSN 主机非 loopback: %w", err)
	}
	return nil
}

// findRepoRoot 自工作目录向上定位首个含 go.work 的目录为仓库根（总述 §5.4）。
func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("getwd: %w", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("自工作目录向上未找到 go.work，无法定位仓库根")
		}
		dir = parent
	}
}

// resolvePath 把相对路径相对仓库根转绝对路径；绝对路径原样清洁。
func resolvePath(root, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(root, p)
}

// insideDir 判断 child 是否位于 parent 目录内（含自身）。
func insideDir(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}

// validateLoopbackURL 拒绝非法 URL、非允许协议与非 loopback 主机（默认只允许本地，总述 §5.4）。
func validateLoopbackURL(raw string, allowedSchemes ...string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("非法 URL")
	}
	if u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("URL 缺 scheme 或 host")
	}
	scheme := strings.ToLower(u.Scheme)
	schemeOK := false
	for _, s := range allowedSchemes {
		if scheme == s {
			schemeOK = true
			break
		}
	}
	if !schemeOK {
		return fmt.Errorf("URL scheme %q 不受支持（须为 %s）", u.Scheme, strings.Join(allowedSchemes, "/"))
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("URL 不得携带用户信息、query 或 fragment")
	}
	host := u.Hostname()
	if !isLoopbackHost(host) {
		return fmt.Errorf("非 loopback 主机 %q：默认只允许本地，远程复用须显式许可", host)
	}
	return nil
}

// loopbackPortOf 返回 loopback HTTP(S) URL 的端口（未显式写端口时按 scheme 补缺省值 80/443）。
// 校验口径同 validateLoopbackURL（http/https、loopback、拒 userinfo/query/fragment）。两个 URL 的宿主
// 均为 loopback 时按端口判同：同一端口不区分 localhost / 127.0.0.1 / [::1] 的写法，保守地视为同一服务。
func loopbackPortOf(raw string) (string, error) {
	if err := validateLoopbackURL(raw, "http", "https"); err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if p := u.Port(); p != "" {
		return p, nil
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443", nil
	}
	return "80", nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validateLoopbackHostPort(addr string) error {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("地址须为 host:port")
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("非 loopback 主机 %q", host)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("非法端口 %q", portText)
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envBool 解析布尔环境变量；空串取默认值，非法值报错（不静默回落，避免配置笔误无提示）。
func envBool(key string, def bool) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def, fmt.Errorf("%s=%q 非法布尔值: %w", key, v, err)
	}
	return b, nil
}

// envInt 解析整型环境变量；空串取默认值，非法值报错。
func envInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def, fmt.Errorf("%s=%q 非法整数: %w", key, v, err)
	}
	return n, nil
}

// envDuration 解析时长环境变量；空串取默认值，非法值报错。
func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def, fmt.Errorf("%s=%q 非法时长: %w", key, v, err)
	}
	return d, nil
}

// genRunID 生成 ≤12 字符、[A-Za-z0-9_-] 的 RunID（YYMMDD + 6 位 hex），
// 满足阶段 3 employee_no "E2E-<runid>-<seq>" 的 VARCHAR(32) 上限（U1）。
func genRunID() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return time.Now().UTC().Format("060102") + hex.EncodeToString(b[:])
}
