package proxy

import (
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

// 静态资源的两个对外前缀与 embed 内目录的映射（GW10 / GW13 / FE6 / FW3）。
const (
	StaticVendorPrefix = "/static/vendor"
	StaticAppPrefix    = "/static/app"
)

// staticContentTypes 是扩展名 → Content-Type 的显式覆盖，避免依赖宿主机 mime 表。
var staticContentTypes = map[string]string{
	".js":      "text/javascript; charset=utf-8",
	".css":     "text/css; charset=utf-8",
	".json":    "application/json",
	".map":     "application/json",
	".LICENSE": "text/plain; charset=utf-8",
}

// NewStaticHandler 构造受限静态文件 handler：只服务 prefix 下的**常规文件**。
//
// 拒绝 `..`、反斜杠穿越、目录请求、点文件（含 .gitkeep）与不存在文件，一律 404；
// 不使用会列目录的裸 http.FileServer。不挂鉴权与 IP 限流（由 internal/router 注册为独立路由）。
func NewStaticHandler(root fs.FS, prefix string) http.Handler {
	subdir := "vendor"
	if prefix == StaticAppPrefix {
		subdir = "static"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		if !strings.HasPrefix(r.URL.Path, prefix+"/") {
			http.NotFound(w, r)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, prefix+"/")
		if !isSafeStaticPath(rel) {
			http.NotFound(w, r)
			return
		}
		name := path.Join(subdir, rel)
		info, err := fs.Stat(root, name)
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		data, err := fs.ReadFile(root, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", staticContentType(rel))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	})
}

// isSafeStaticPath 只放行由常规文件名段组成的相对路径。
func isSafeStaticPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return false
	}
	if strings.Contains(rel, "\\") || strings.ContainsRune(rel, 0) {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

func staticContentType(name string) string {
	ext := path.Ext(name)
	if ct, ok := staticContentTypes[ext]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}
