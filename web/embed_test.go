package web

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"strings"
	"testing"
)

// 三端 base 与登记页面模板必须存在且非空（GW10 / GW13 / ST12）。
func TestFS_ThreePortalBases(t *testing.T) {
	for _, portal := range []string{"client", "admin", "supplier"} {
		for _, name := range []string{"base.gohtml", "error.gohtml", "login_required.gohtml", "login.gohtml"} {
			path := portal + "/" + name
			data, err := fs.ReadFile(FS, path)
			if err != nil {
				t.Fatalf("缺少 %s: %v", path, err)
			}
			if len(data) == 0 {
				t.Fatalf("%s 为空", path)
			}
		}
	}
}

// 业务四库必须自托管于 web/vendor（FE6 / FW1：零构建、禁 CDN）。
func TestFS_BusinessVendorLibraries(t *testing.T) {
	for _, name := range []string{"htmx.min.js", "alpine-csp.min.js", "tailwind.css", "jspdf.umd.min.js"} {
		data, err := fs.ReadFile(FS, "vendor/"+name)
		if err != nil {
			t.Fatalf("缺少业务库 vendor/%s: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("vendor/%s 为空", name)
		}
	}
}

// Alpine 必须是 CSP 构建，不得是 standard 构建（GC49：script-src 无 unsafe-eval）。
// 判据：版本标识 + 无 new Function( + SHA-256 锁定为 @alpinejs/csp 的产物
// （standard 构建 alpinejs@3.14.9 的哈希为 3ed1eed2…，与本值不同）。
func TestFS_AlpineIsCSPBuild(t *testing.T) {
	data, err := fs.ReadFile(FS, "vendor/alpine-csp.min.js")
	if err != nil {
		t.Fatalf("读取 alpine-csp.min.js: %v", err)
	}
	if !strings.Contains(string(data), `version:"3.14.9"`) {
		t.Fatal("alpine-csp.min.js 版本标识不是 3.14.9")
	}
	if strings.Contains(string(data), "new Function(") {
		t.Fatal("CSP 构建不得含 new Function(（等价 unsafe-eval）")
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != "820bc9503874024057da244dc30c21301548329eb9a00e7937e91c4d3908b273" {
		t.Fatalf("alpine-csp.min.js 不是锁定的 CSP 构建产物: %s", got)
	}
}

// 三个 JS 库锁定版本与哈希（htmx 2.0.4 / Alpine CSP 3.14.9 / jsPDF 2.5.2）。
func TestFS_JSLibrariesLocked(t *testing.T) {
	want := map[string]struct{ hash, version string }{
		"vendor/htmx.min.js":       {"e209dda5c8235479f3166defc7750e1dbcd5a5c1808b7792fc2e6733768fb447", `version:"2.0.4"`},
		"vendor/jspdf.umd.min.js":  {"85ba2cc3ff858a20fa49fe6e457bec863ea40b55a9f3725e58a940e62f6f61a4", "Version 2.5.2"},
	}
	for path, w := range want {
		data, err := fs.ReadFile(FS, path)
		if err != nil {
			t.Fatalf("缺少 %s: %v", path, err)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != w.hash {
			t.Fatalf("%s SHA-256 漂移: %s", path, got)
		}
		if !strings.Contains(string(data), w.version) {
			t.Fatalf("%s 文件头未标识锁定版本 %q", path, w.version)
		}
	}
}

// Swagger UI 5.18.2 四文件哈希锁定，不得替换为其他版本。
func TestFS_SwaggerAssetsLocked(t *testing.T) {
	want := map[string]string{
		"vendor/swagger-ui.css":                    "8f33d996025317049d4a9864f421eab2b2a247872f388026fa94c654913259e7",
		"vendor/swagger-ui-bundle.js":              "c50b94bbc4f02394326fb7aed1f4fb693b3677f4b3d3344e0d6131808cbf281f",
		"vendor/swagger-ui-standalone-preset.js":   "6c5a3338e69d84e7b05117b9ba7b141d24bd3fc102a9eb02e804d3b04dcec5a1",
		"vendor/swagger-ui.LICENSE":                "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30",
	}
	for path, wantHash := range want {
		data, err := fs.ReadFile(FS, path)
		if err != nil {
			t.Fatalf("缺少 %s: %v", path, err)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != wantHash {
			t.Fatalf("%s SHA-256 漂移\n got %s\nwant %s", path, got, wantHash)
		}
	}
}

// embed 指令必须覆盖五个目录（all: 前缀让占位目录也可嵌入）。
func TestFS_DirectoryCoverage(t *testing.T) {
	for _, dir := range []string{"client", "admin", "supplier", "vendor", "static"} {
		entries, err := fs.ReadDir(FS, dir)
		if err != nil {
			t.Fatalf("embed 未覆盖目录 %s: %v", dir, err)
		}
		if len(entries) == 0 {
			t.Fatalf("目录 %s 为空", dir)
		}
	}
}