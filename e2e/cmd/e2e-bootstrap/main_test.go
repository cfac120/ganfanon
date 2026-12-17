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
	for _, s := range observerServices {
		key := testkit.ObserverDSNKeys[s.svc]
		dsns[key] = "dsn-" + s.svc
		pwds[key] = "pw-" + s.svc
	}
	path := filepath.Join(t.TempDir(), "github.env")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var maskOut bytes.Buffer
	if err := writeGithubEnvWithMaskWriter(&maskOut, path, dsns, pwds); err != nil {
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
