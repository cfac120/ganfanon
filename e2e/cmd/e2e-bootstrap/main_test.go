package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

func TestObserverServicesUseTestkitKeys(t *testing.T) {
	if len(observerServices) != len(testkit.ObserverServices) {
		t.Fatalf("观察服务数 = %d, want %d", len(observerServices), len(testkit.ObserverServices))
	}
	for i, s := range observerServices {
		if s.svc != testkit.ObserverServices[i] {
			t.Errorf("服务顺序 %d = %q, want %q", i, s.svc, testkit.ObserverServices[i])
		}
		got, err := observerEnvKey(s.svc)
		if err != nil {
			t.Fatal(err)
		}
		if want := testkit.ObserverDSNKeys[s.svc]; got != want {
			t.Errorf("observerEnvKey(%q) = %q, want %q", s.svc, got, want)
		}
	}
	if _, err := observerEnvKey("missing"); err == nil {
		t.Error("未登记服务应返回错误")
	}
}

func TestWriteGithubEnvWithMaskWriter(t *testing.T) {
	dsns := map[string]string{}
	pwds := map[string]string{}
	var keys []string
	for _, s := range observerServices {
		key := testkit.ObserverDSNKeys[s.svc]
		dsns[key] = "dsn-" + s.svc
		pwds[key] = "pw-" + s.svc
		keys = append(keys, key)
	}
	path := filepath.Join(t.TempDir(), "github.env")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var maskOut bytes.Buffer
	if err := writeGithubEnvWithMaskWriter(&maskOut, path, keys, dsns, pwds); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if strings.Contains(content, "::add-mask::") {
		t.Errorf("GITHUB_ENV 不得包含 workflow command: %s", content)
	}
	if got := strings.Count(maskOut.String(), "::add-mask::"); got != len(observerServices) {
		t.Errorf("mask 行数 = %d, want %d", got, len(observerServices))
	}
	for _, s := range observerServices {
		key := testkit.ObserverDSNKeys[s.svc]
		if !strings.Contains(content, key+"=dsn-"+s.svc+"\n") {
			t.Errorf("GITHUB_ENV 缺 %s 赋值", key)
		}
		if !strings.Contains(maskOut.String(), "::add-mask::pw-"+s.svc+"\n") {
			t.Errorf("mask 输出缺 %s 对应口令", key)
		}
	}
}

// TestWriteGithubEnvExportsTimeWriters 开启时间写账号引导时，E2E_TIME_DSN_* 一并导出并脱敏。
func TestWriteGithubEnvExportsTimeWriters(t *testing.T) {
	dsns := map[string]string{}
	pwds := map[string]string{}
	var keys []string
	for _, svc := range timeWriterServices() {
		key := testkit.TimeDSNKeys[svc]
		dsns[key] = "tdsn-" + svc
		pwds[key] = "tpw-" + svc
		keys = append(keys, key)
	}
	path := filepath.Join(t.TempDir(), "github.env")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var maskOut bytes.Buffer
	if err := writeGithubEnvWithMaskWriter(&maskOut, path, keys, dsns, pwds); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	content := string(data)
	for _, svc := range timeWriterServices() {
		key := testkit.TimeDSNKeys[svc]
		if !strings.Contains(content, key+"=tdsn-"+svc+"\n") {
			t.Errorf("GITHUB_ENV 缺时间写 DSN %s", key)
		}
		if !strings.Contains(maskOut.String(), "::add-mask::tpw-"+svc+"\n") {
			t.Errorf("mask 输出缺时间写口令 %s", key)
		}
	}
}

// TestTimeWriterServicesCoverAuthorizationList 时间写账号服务集合恰为授权清单的库（无 ca）。
func TestTimeWriterServicesCoverAuthorizationList(t *testing.T) {
	svcs := timeWriterServices()
	if len(svcs) != len(testkit.TimeFixtureTables) {
		t.Fatalf("时间写服务数 = %d, want %d", len(svcs), len(testkit.TimeFixtureTables))
	}
	seen := map[string]bool{}
	for _, s := range svcs {
		seen[s] = true
		if _, ok := testkit.TimeFixtureTables[s]; !ok {
			t.Errorf("清单外服务 %s", s)
		}
	}
	for s := range testkit.TimeFixtureTables {
		if !seen[s] {
			t.Errorf("缺服务 %s", s)
		}
	}
	if seen["ca"] {
		t.Error("ca 无回拨目标，不应建时间写账号")
	}
}

// TestBuildTimeWriterStatements 仅授清单内各表 SELECT,UPDATE（禁 INSERT/DELETE），含建号/轮换/清授权。
func TestBuildTimeWriterStatements(t *testing.T) {
	stmts := buildTimeWriterStatements("sourcing", "e2e_time_sourcing", "pw123")
	joined := strings.Join(stmts, "\n")
	for _, want := range []string{
		"CREATE USER IF NOT EXISTS `e2e_time_sourcing`@'%' IDENTIFIED BY 'pw123'",
		"ALTER USER `e2e_time_sourcing`@'%' IDENTIFIED BY 'pw123'",
		"REVOKE ALL PRIVILEGES, GRANT OPTION FROM `e2e_time_sourcing`@'%'",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("缺语句 %q", want)
		}
	}
	grantCount := 0
	for _, s := range stmts {
		if strings.HasPrefix(s, "GRANT SELECT, UPDATE ON") {
			grantCount++
		}
	}
	if grantCount != len(testkit.TimeFixtureTables["sourcing"]) {
		t.Errorf("表级授权条数 = %d, want %d", grantCount, len(testkit.TimeFixtureTables["sourcing"]))
	}
	for table := range testkit.TimeFixtureTables["sourcing"] {
		if !strings.Contains(joined, "GRANT SELECT, UPDATE ON `sourcing_db`.`"+table+"` TO `e2e_time_sourcing`@'%'") {
			t.Errorf("缺表 %s 的 SELECT,UPDATE 授权", table)
		}
	}
	if strings.Contains(joined, "INSERT") || strings.Contains(joined, "DELETE") {
		t.Error("时间写账号不得授 INSERT/DELETE")
	}
}

func TestWriteFileAtomic0600RestoresMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "observer-dsn.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic0600(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("状态文件权限 = %04o, want 0600", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "new" {
		t.Errorf("状态文件内容 = %q, want new", data)
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".observer-dsn-*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("原子写入残留临时文件: %v", leftovers)
	}
}
