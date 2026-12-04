package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const validOpenAPI = `{"openapi":"3.1.0","info":{"title":"CeramicTrade API","version":"1.0"},"paths":{"/api/v1/products":{"get":{"responses":{"200":{"description":"ok"}}}}}}`

func writeOpenAPI(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "openapi.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestNewDocsHandler_RejectsInvalidOpenAPI(t *testing.T) {
	for _, content := range []string{
		``,
		`{not-json`,
		`{"openapi":"3.0.3","paths":{}}`,
		`{"openapi":"3.1.0"}`,
		`{"paths":{}}`,
	} {
		_, err := NewDocsHandler(writeOpenAPI(t, content))
		assert.Error(t, err, "非法 OpenAPI 必须启动期报错，不静默注册空文档")
	}
	_, err := NewDocsHandler(filepath.Join(t.TempDir(), "missing.json"))
	assert.Error(t, err)
}

func TestDocsHandler_ServesBothPaths(t *testing.T) {
	h, err := NewDocsHandler(writeOpenAPI(t, validOpenAPI))
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/api/docs/openapi.json", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")
	var doc map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
	assert.Equal(t, "3.1.0", doc["openapi"])

	req = httptest.NewRequest(http.MethodGet, "/api/docs", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
	body := w.Body.String()
	assert.Contains(t, body, "/static/vendor/swagger-ui.css")
	assert.Contains(t, body, "/static/vendor/swagger-ui-bundle.js")
	assert.Contains(t, body, "/static/vendor/swagger-ui-standalone-preset.js")
	assert.Contains(t, body, "/api/docs/openapi.json")
}

func TestDocsHandler_NoExternalReferences(t *testing.T) {
	h, err := NewDocsHandler(writeOpenAPI(t, validOpenAPI))
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/api/docs", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	body := w.Body.String()
	for _, forbidden := range []string{"petstore", "https://", "http://", "cdn.", "unpkg", "jsdelivr"} {
		assert.NotContains(t, body, forbidden, "Swagger UI 不得引用外链或 petstore")
	}
	// 所有 src/href 均为本服务相对路径。
	for _, attr := range []string{`src="`, `href="`} {
		for _, part := range strings.Split(body, attr)[1:] {
			url := part[:strings.IndexByte(part, '"')]
			assert.True(t, strings.HasPrefix(url, "/"), "非相对路径: %s", url)
		}
	}
	assert.NotContains(t, body, "'unsafe-eval'")
}

func TestDocsHandler_UnknownPathIs404(t *testing.T) {
	h, err := NewDocsHandler(writeOpenAPI(t, validOpenAPI))
	require.NoError(t, err)
	for _, p := range []string{"/api/docs/other", "/api/docsx", "/"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, p)
	}
}

func TestResolveOpenAPIPath(t *testing.T) {
	t.Run("均缺即 error", func(t *testing.T) {
		dir := t.TempDir()
		chdir(t, dir)
		_, err := ResolveOpenAPIPath()
		assert.Error(t, err)
	})

	t.Run("优先 cwd 下 docs/api", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "docs", "api"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "docs", "api", "openapi.json"), []byte(validOpenAPI), 0o600))
		chdir(t, dir)
		got, err := ResolveOpenAPIPath()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join("docs", "api", "openapi.json"), got)
	})

	t.Run("服务目录裸跑回退 ../../", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(root, "docs", "api"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "docs", "api", "openapi.json"), []byte(validOpenAPI), 0o600))
		svc := filepath.Join(root, "services", "gateway")
		require.NoError(t, os.MkdirAll(svc, 0o755))
		chdir(t, svc)
		got, err := ResolveOpenAPIPath()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join("..", "..", "docs", "api", "openapi.json"), got)
	})
}

// chdir 切换工作目录并在用例结束后恢复。
func chdir(t *testing.T, dir string) {
	t.Helper()
	prev, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(prev) })
}
