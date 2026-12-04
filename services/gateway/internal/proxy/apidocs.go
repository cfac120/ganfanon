package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
)

// DocsPath / DocsJSONPath 是 §9.6 登记的两个文档路径（仅 API_DOCS_ENABLED=true 时注册）。
const (
	DocsPath     = "/api/docs"
	DocsJSONPath = "/api/docs/openapi.json"
)

// openAPICandidates 是 P8 生成物的查找顺序：仓库根裸跑 → 服务目录裸跑回退。
// 镜像 WORKDIR /app，生成物由 Dockerfile COPY 到 /app/docs/api/openapi.json。
var openAPICandidates = []string{
	filepath.Join("docs", "api", "openapi.json"),
	filepath.Join("..", "..", "docs", "api", "openapi.json"),
}

// ResolveOpenAPIPath 依次尝试候选路径，均缺即返回 error（启用文档时启动失败，
// 不静默注册空文档）。
func ResolveOpenAPIPath() (string, error) {
	for _, candidate := range openAPICandidates {
		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("proxy: 未找到 OpenAPI 生成物（尝试 %v）；先运行 make swag", openAPICandidates)
}

// swaggerHTML 只引用本机 /static/vendor/ 三个资产与 /api/docs/openapi.json，
// 不含任何第三方 CDN、petstore 或绝对 URL（GC45 / P8 / FE6）。
const swaggerHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>CeramicTrade API</title>
<link rel="stylesheet" href="/static/vendor/swagger-ui.css">
</head>
<body>
<div id="swagger-ui"></div>
<script src="/static/vendor/swagger-ui-bundle.js"></script>
<script src="/static/vendor/swagger-ui-standalone-preset.js"></script>
<script>
window.ui = SwaggerUIBundle({
  url: "/api/docs/openapi.json",
  dom_id: "#swagger-ui",
  deepLinking: true,
  presets: [SwaggerUIBundle.presets.apis, SwaggerUIStandalonePreset],
  plugins: [SwaggerUIBundle.plugins.DownloadUrl],
  layout: "StandaloneLayout"
});
</script>
</body>
</html>
`

// NewDocsHandler 预读并校验 OpenAPI 3.1 生成物，返回同时服务两个路径的 handler。
// 校验失败返回 error 供 cmd fail-fast；关闭开关时 cmd 根本不调用本函数，两路径均 404。
func NewDocsHandler(openapiPath string) (http.Handler, error) {
	raw, err := os.ReadFile(openapiPath)
	if err != nil {
		return nil, fmt.Errorf("proxy: 读取 OpenAPI 生成物: %w", err)
	}
	var doc struct {
		OpenAPI string                     `json:"openapi"`
		Paths   map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("proxy: OpenAPI 生成物不是合法 JSON: %w", err)
	}
	if doc.OpenAPI != "3.1.0" {
		return nil, fmt.Errorf("proxy: OpenAPI 版本必须是 3.1.0，got %q", doc.OpenAPI)
	}
	if len(doc.Paths) == 0 {
		return nil, errors.New("proxy: OpenAPI 生成物 paths 为空")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case DocsPath:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(swaggerHTML))
		case DocsJSONPath:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		default:
			http.NotFound(w, r)
		}
	}), nil
}
