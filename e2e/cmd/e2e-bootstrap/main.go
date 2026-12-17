// Command e2e-bootstrap 是 E2E 环境引导（阶段 5 §5.4 / 总述 §4.2）：在**可丢弃环境**经宿主 3306
// 用建号用管理 DSN（E2E_DB_ADMIN_DSN，取自根 .env 的 root 凭据）幂等创建 6 库各一个仅 SELECT 的
// 只读观察账号。口令随机生成，只写入本地忽略目录的状态文件（0600）或 CI 的 GITHUB_ENV（::add-mask::），
// 不入证据。独立开关 E2E_ALLOW_DB_BOOTSTRAP=true（不复用破坏性开关）+ 仅 loopback + 数据环境确认可丢弃。
//
// PR 阻断线仅建只读账号；时间 fixture 写账号（仅 SELECT+UPDATE，表清单阶段 11 定）不在本命令范围。
// 确需直查 notify 时另建只读 Mongo 账号（本命令不创建）。
//
// 用法：
//
//	E2E_ALLOW_DB_BOOTSTRAP=true E2E_ENV_DISPOSABLE=true \
//	E2E_DB_ADMIN_DSN='root:<pwd>@tcp(127.0.0.1:3306)/' \
//	go run ./cmd/e2e-bootstrap
package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	mysql "github.com/go-sql-driver/mysql"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// observerServices 是 6 个观察库（服务名 → 库名 → 导出 env 键），与 testkit.ObserverDSNKeys 同口径。
var observerServices = []struct{ svc, db, envKey string }{
	{"user", "user_db", "E2E_OBSERVER_DSN_USER"},
	{"product", "product_db", "E2E_OBSERVER_DSN_PRODUCT"},
	{"order", "order_db", "E2E_OBSERVER_DSN_ORDER"},
	{"sourcing", "sourcing_db", "E2E_OBSERVER_DSN_SOURCING"},
	{"payment", "payment_db", "E2E_OBSERVER_DSN_PAYMENT"},
	{"ca", "ca_db", "E2E_OBSERVER_DSN_CA"},
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "e2e-bootstrap:", err)
		os.Exit(1)
	}
}

func run() error {
	if os.Getenv("E2E_ALLOW_DB_BOOTSTRAP") != "true" {
		return fmt.Errorf("须显式 E2E_ALLOW_DB_BOOTSTRAP=true（独立开关，不复用 E2E_ALLOW_DISRUPTION）")
	}
	if os.Getenv("E2E_ENV_DISPOSABLE") != "true" {
		return fmt.Errorf("须显式 E2E_ENV_DISPOSABLE=true 确认数据环境可丢弃（仅一次性可丢弃环境创建测试账号）")
	}
	adminDSN := os.Getenv("E2E_DB_ADMIN_DSN")
	if adminDSN == "" {
		return fmt.Errorf("缺 E2E_DB_ADMIN_DSN（建号用管理 DSN，取自根 .env 的 root 凭据）")
	}
	cfg, err := mysql.ParseDSN(adminDSN)
	if err != nil {
		return fmt.Errorf("E2E_DB_ADMIN_DSN 解析失败: %w", err)
	}
	if !isLoopbackAddr(cfg.Addr) {
		return fmt.Errorf("E2E_DB_ADMIN_DSN 主机须 loopback（默认只允许本地）")
	}

	db, err := sql.Open("mysql", adminDSN)
	if err != nil {
		return fmt.Errorf("打开管理连接: %w", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Ping(); err != nil {
		return fmt.Errorf("管理连接连通失败（MySQL 宿主 3306 是否发布）: %w", err)
	}

	dsns := map[string]string{}
	pwds := map[string]string{}
	for _, s := range observerServices {
		user := "e2e_ro_" + s.svc
		pwd, err := randomPassword()
		if err != nil {
			return err
		}
		// 幂等：账号存在则轮换口令（CREATE USER IF NOT EXISTS + ALTER USER），授权 SELECT 可重复授予。
		for _, stmt := range []string{
			fmt.Sprintf("CREATE USER IF NOT EXISTS %s@'%%' IDENTIFIED BY '%s'", quoteUser(user), pwd),
			fmt.Sprintf("ALTER USER %s@'%%' IDENTIFIED BY '%s'", quoteUser(user), pwd),
			fmt.Sprintf("GRANT SELECT ON %s.* TO %s@'%%'", s.db, quoteUser(user)),
		} {
			if _, err := db.Exec(stmt); err != nil {
				return fmt.Errorf("创建只读账号 %s: %w", user, err)
			}
		}
		obsDSN := fmt.Sprintf("%s:%s@tcp(%s)/%s?parseTime=true&timeout=5s&readTimeout=10s", user, pwd, cfg.Addr, s.db)
		dsns[s.envKey] = obsDSN
		pwds[s.envKey] = pwd
	}

	// 逐账号验证：以新 DSN 连接、SHOW GRANTS 仅 SELECT、SELECT 1 可读。
	for _, s := range observerServices {
		if err := verifyReadOnly(dsns[s.envKey]); err != nil {
			return fmt.Errorf("验证只读账号 %s: %w", s.svc, err)
		}
	}

	// 输出：CI 经 GITHUB_ENV（::add-mask:: 脱敏口令）；本地写忽略目录状态文件（0600）。
	if ghEnv := os.Getenv("GITHUB_ENV"); ghEnv != "" {
		return writeGithubEnv(ghEnv, dsns, pwds)
	}
	return writeStateFile(dsns)
}

// verifyReadOnly 以观察 DSN 连接并断言 SHOW GRANTS 仅 USAGE/SELECT，且 SELECT 1 成功。
func verifyReadOnly(dsn string) error {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := db.Ping(); err != nil {
		return fmt.Errorf("连通失败: %w", err)
	}
	rows, err := db.Query("SHOW GRANTS")
	if err != nil {
		return fmt.Errorf("SHOW GRANTS: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return err
		}
		if !testkit.IsReadOnlyGrant(g) {
			return fmt.Errorf("含非 SELECT 授权: %s", g)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var one int
	if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("SELECT 1: %w", err)
	}
	return nil
}

func writeGithubEnv(path string, dsns, pwds map[string]string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("打开 GITHUB_ENV: %w", err)
	}
	defer func() { _ = f.Close() }()
	for _, s := range observerServices {
		if _, err := fmt.Fprintf(f, "::add-mask::%s\n", pwds[s.envKey]); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(f, "%s=%s\n", s.envKey, dsns[s.envKey]); err != nil {
			return err
		}
	}
	return nil
}

func writeStateFile(dsns map[string]string) error {
	root, err := findRepoRoot()
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "tmp", "e2e")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建状态目录: %w", err)
	}
	data, err := json.MarshalIndent(dsns, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "observer-dsn.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("写状态文件: %w", err)
	}
	fmt.Printf("只读观察账号已创建并验证（6 库仅 SELECT）；DSN 状态文件: %s\n", path)
	fmt.Println("导出到环境后运行 journey/resilience（值含 &/? 须加引号）：")
	fmt.Println("  set -a; . <(python3 -c 'import json;[print(f\"{k}=\\\"{v}\\\"\") for k,v in json.load(open(\"" + path + "\")).items()]'); set +a")
	return nil
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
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

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// quoteUser 以反引号包裹账号名（防注入；账号名为固定 e2e_ro_* 常量）。
func quoteUser(user string) string { return "`" + user + "`" }

// randomPassword 生成 32 位 hex 随机口令（crypto/rand，仅含字母数字，满足强度且无需转义）。
func randomPassword() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成随机口令: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
