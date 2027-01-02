// Command e2e-bootstrap 是 E2E 环境引导（阶段 5 §5.4 / 总述 §4.2）：在**可丢弃环境**经宿主 3306
// 用建号用管理 DSN（E2E_DB_ADMIN_DSN，取自根 .env 的 root 凭据）幂等创建 6 库各一个仅 SELECT 的
// 只读观察账号。口令随机生成，只写入本地忽略目录的状态文件（0600）或 CI 的 GITHUB_ENV（::add-mask::），
// 不入证据。独立开关 E2E_ALLOW_DB_BOOTSTRAP=true（不复用破坏性开关）+ 仅 loopback + 数据环境确认可丢弃。
//
// PR 阻断线仅建只读账号。时间 fixture 写账号（仅清单内各表 SELECT+UPDATE，表清单见
// testkit.TimeFixtureTables）另经独立门 E2E_BOOTSTRAP_TIME_WRITERS=true 创建并导出（默认关）：
// 定时时间线与本地一次性时间环境显式打开，PR 阻断线不开。
// 确需直查 notify 时另建只读 Mongo 账号（本命令不创建）。
//
// 用法：
//
//	E2E_ALLOW_DB_BOOTSTRAP=true E2E_ENV_DISPOSABLE=true \
//	E2E_DB_ADMIN_DSN='root:<pwd>@tcp(127.0.0.1:3306)/' \
//	go run ./cmd/e2e-bootstrap
//
//	另建并导出时间写账号（E2E_TIME_DSN_*，仅清单内各表 SELECT+UPDATE）时再加
//	E2E_BOOTSTRAP_TIME_WRITERS=true（默认关；须同时具备上面两个开关）。
package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"

	mysql "github.com/go-sql-driver/mysql"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// observerServices 是 6 个观察库（服务名 → 库名）；导出 env 键统一取 testkit.ObserverDSNKeys。
var observerServices = []struct{ svc, db string }{
	{"user", "user_db"},
	{"product", "product_db"},
	{"order", "order_db"},
	{"sourcing", "sourcing_db"},
	{"payment", "payment_db"},
	{"ca", "ca_db"},
}

func observerEnvKey(svc string) (string, error) {
	key := testkit.ObserverDSNKeys[svc]
	if key == "" {
		return "", fmt.Errorf("服务 %s 未在 testkit.ObserverDSNKeys 登记", svc)
	}
	return key, nil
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
	var exportKeys []string
	for _, s := range observerServices {
		envKey, err := observerEnvKey(s.svc)
		if err != nil {
			return err
		}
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
		dsns[envKey] = obsDSN
		pwds[envKey] = pwd
		exportKeys = append(exportKeys, envKey)
	}

	// 逐账号验证：以新 DSN 连接、SHOW GRANTS 仅 SELECT、SELECT 1 可读。
	for _, s := range observerServices {
		envKey, err := observerEnvKey(s.svc)
		if err != nil {
			return err
		}
		if err := verifyReadOnly(dsns[envKey], s.db); err != nil {
			return fmt.Errorf("验证只读账号 %s: %w", s.svc, err)
		}
	}

	// 时间 fixture 写账号（04 阶段 11 操作 7）：独立门 E2E_BOOTSTRAP_TIME_WRITERS=true 才创建并导出。
	// PR 阻断线不开此门 ⇒ 仅只读账号、不建也不导出时间写账号。按授权表清单（testkit.TimeFixtureTables）
	// 仅清单内各表授 SELECT+UPDATE，禁 INSERT/DELETE；清单外表不授权。
	timeWriters := os.Getenv("E2E_BOOTSTRAP_TIME_WRITERS") == "true"
	if timeWriters {
		for _, svc := range timeWriterServices() {
			user := "e2e_time_" + svc
			pwd, err := randomPassword()
			if err != nil {
				return err
			}
			for _, stmt := range buildTimeWriterStatements(svc, user, pwd) {
				if _, err := db.Exec(stmt); err != nil {
					return fmt.Errorf("创建时间写账号 %s: %w", user, err)
				}
			}
			key := testkit.TimeDSNKeys[svc]
			dsns[key] = fmt.Sprintf("%s:%s@tcp(%s)/%s_db?parseTime=true&timeout=5s&readTimeout=10s", user, pwd, cfg.Addr, svc)
			pwds[key] = pwd
			exportKeys = append(exportKeys, key)
		}
		for _, svc := range timeWriterServices() {
			if err := verifyTimeWriter(dsns[testkit.TimeDSNKeys[svc]], svc); err != nil {
				return fmt.Errorf("验证时间写账号 %s: %w", svc, err)
			}
		}
	}

	// 输出：CI 经 GITHUB_ENV（::add-mask:: 脱敏口令）；本地写忽略目录状态文件（0600）。
	if ghEnv := os.Getenv("GITHUB_ENV"); ghEnv != "" {
		return writeGithubEnv(ghEnv, exportKeys, dsns, pwds)
	}
	return writeStateFile(dsns, timeWriters)
}

// timeWriterServices 返回需建时间写账号的服务（授权清单的库，固定顺序；ca 无回拨目标故不含）。
func timeWriterServices() []string {
	return []string{"user", "product", "order", "sourcing", "payment"}
}

// buildTimeWriterStatements 生成某服务时间写账号的建号/轮换/清授权/按清单授 SELECT,UPDATE 语句。
// REVOKE ALL 保证幂等后授权恰为清单（去除任何历史漂移）；表名按字典序确定。
func buildTimeWriterStatements(svc, user, pwd string) []string {
	q := quoteUser(user)
	stmts := []string{
		fmt.Sprintf("CREATE USER IF NOT EXISTS %s@'%%' IDENTIFIED BY '%s'", q, pwd),
		fmt.Sprintf("ALTER USER %s@'%%' IDENTIFIED BY '%s'", q, pwd),
		fmt.Sprintf("REVOKE ALL PRIVILEGES, GRANT OPTION FROM %s@'%%'", q),
	}
	tables := make([]string, 0, len(testkit.TimeFixtureTables[svc]))
	for table := range testkit.TimeFixtureTables[svc] {
		tables = append(tables, table)
	}
	sort.Strings(tables)
	for _, table := range tables {
		stmts = append(stmts, fmt.Sprintf("GRANT SELECT, UPDATE ON `%s_db`.`%s` TO %s@'%%'", svc, table, q))
	}
	return stmts
}

// verifyTimeWriter 以时间写 DSN 连接并断言 SHOW GRANTS 为按库白名单且清单内各表**齐全**
// （USAGE + 每张清单表的 SELECT,UPDATE）：建号后 GRANT 漏发须在此被发现，运行期启动保护只要求子集合法。
func verifyTimeWriter(dsn, svc string) error {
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
	var grants []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return err
		}
		grants = append(grants, g)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return testkit.CheckTimeWriterGrantsComplete(grants, svc)
}

// verifyReadOnly 以观察 DSN 连接并断言 SHOW GRANTS 仅 USAGE/SELECT，且 SELECT 1 成功。
func verifyReadOnly(dsn, dbName string) error {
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
	var grants []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return err
		}
		grants = append(grants, g)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(grants) != 2 {
		return fmt.Errorf("授权条数 = %d, want 2（USAGE + 本库 SELECT）", len(grants))
	}
	for _, g := range grants {
		if !testkit.IsReadOnlyGrantForDB(g, dbName) {
			return fmt.Errorf("含非本库 SELECT 授权: %s", g)
		}
	}
	var one int
	if err := db.QueryRow("SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("SELECT 1: %w", err)
	}
	return nil
}

func writeGithubEnv(path string, keys []string, dsns, pwds map[string]string) error {
	return writeGithubEnvWithMaskWriter(os.Stdout, path, keys, dsns, pwds)
}

func writeGithubEnvWithMaskWriter(maskOut io.Writer, path string, keys []string, dsns, pwds map[string]string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("打开 GITHUB_ENV: %w", err)
	}
	defer func() { _ = f.Close() }()
	for _, envKey := range keys {
		if _, err := fmt.Fprintf(maskOut, "::add-mask::%s\n", pwds[envKey]); err != nil {
			return fmt.Errorf("登记口令 mask: %w", err)
		}
		if _, err := fmt.Fprintf(f, "%s=%s\n", envKey, dsns[envKey]); err != nil {
			return err
		}
	}
	return nil
}

func writeStateFile(dsns map[string]string, timeWriters bool) error {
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
	if err := writeFileAtomic0600(path, data); err != nil {
		return fmt.Errorf("写状态文件: %w", err)
	}
	if timeWriters {
		fmt.Printf("只读观察账号（6 库仅 SELECT）+ 时间写账号（按授权清单仅 SELECT+UPDATE）已创建并验证；DSN 状态文件: %s\n", path)
	} else {
		fmt.Printf("只读观察账号已创建并验证（6 库仅 SELECT）；DSN 状态文件: %s\n", path)
	}
	fmt.Println("导出到环境后运行 journey/resilience（值含 &/? 须加引号）：")
	fmt.Println("  set -a; . <(python3 -c 'import json;[print(f\"{k}=\\\"{v}\\\"\") for k,v in json.load(open(\"" + path + "\")).items()]'); set +a")
	return nil
}

func writeFileAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".observer-dsn-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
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
