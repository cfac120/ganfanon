package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cfac120/ganfanon/web"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func staticFS() fstest.MapFS {
	return fstest.MapFS{
		"vendor/htmx.min.js":  &fstest.MapFile{Data: []byte("var htmx={};")},
		"vendor/tailwind.css": &fstest.MapFile{Data: []byte("body{}")},
		"vendor/sub/deep.js":  &fstest.MapFile{Data: []byte("deep")},
		"vendor/.gitkeep":     &fstest.MapFile{Data: []byte("")},
		"static/ws.js":        &fstest.MapFile{Data: []byte("export const x=1;")},
		"static/.gitkeep":     &fstest.MapFile{Data: []byte("")},
	}
}

func getStatic(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestStaticHandler_ServesFiles(t *testing.T) {
	h := NewStaticHandler(staticFS(), "/static/vendor")
	w := getStatic(t, h, "/static/vendor/htmx.min.js")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "var htmx={};", w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Type"), "javascript")

	w = getStatic(t, h, "/static/vendor/tailwind.css")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/css")

	w = getStatic(t, h, "/static/vendor/sub/deep.js")
	require.Equal(t, http.StatusOK, w.Code, "允许子目录下的常规文件")
}

func TestStaticHandler_Rejects(t *testing.T) {
	h := NewStaticHandler(staticFS(), "/static/vendor")
	for _, target := range []string{
		"/static/vendor/",
		"/static/vendor",
		"/static/vendor/../static/ws.js",
		"/static/vendor/..%2fstatic/ws.js",
		"/static/vendor/%2e%2e/static/ws.js",
		"/static/vendor/sub/..",
		"/static/vendor/htmx.min.js/..",
		"/static/vendor/.gitkeep",
		"/static/vendor/missing.js",
		"/static/vendor/sub/",
		"/other/htmx.min.js",
	} {
		w := getStatic(t, h, target)
		assert.Equal(t, http.StatusNotFound, w.Code, "%s 必须 404", target)
		assert.NotContains(t, w.Body.String(), "export const x", "%s 不得越界读到 static/", target)
	}
}

func TestStaticHandler_BackslashTraversal(t *testing.T) {
	h := NewStaticHandler(staticFS(), "/static/vendor")
	for _, target := range []string{
		"/static/vendor/..\\static/ws.js",
		"/static/vendor/sub\\..\\..\\static/ws.js",
	} {
		w := getStatic(t, h, target)
		assert.Equal(t, http.StatusNotFound, w.Code, "%s 反斜杠穿越必须 404", target)
	}
}

func TestStaticHandler_NoDirectoryListing(t *testing.T) {
	h := NewStaticHandler(staticFS(), "/static/vendor")
	w := getStatic(t, h, "/static/vendor/sub/")
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.NotContains(t, w.Body.String(), "deep.js", "不得列出目录")
	assert.NotContains(t, w.Body.String(), "<a href=")
}

func TestStaticHandler_AppPrefix(t *testing.T) {
	h := NewStaticHandler(staticFS(), "/static/app")
	w := getStatic(t, h, "/static/app/ws.js")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "export const x")
	// app 前缀不得读到 vendor/。
	w = getStatic(t, h, "/static/app/htmx.min.js")
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestStaticHandler_RealEmbedFS(t *testing.T) {
	vendor := NewStaticHandler(web.FS, "/static/vendor")
	for _, name := range []string{"htmx.min.js", "alpine-csp.min.js", "tailwind.css", "jspdf.umd.min.js",
		"swagger-ui.css", "swagger-ui-bundle.js", "swagger-ui-standalone-preset.js"} {
		w := getStatic(t, vendor, "/static/vendor/"+name)
		require.Equal(t, http.StatusOK, w.Code, name)
		assert.Positive(t, w.Body.Len(), name)
	}
	app := NewStaticHandler(web.FS, "/static/app")
	for _, name := range []string{"ws.js", "pop.js"} {
		w := getStatic(t, app, "/static/app/"+name)
		require.Equal(t, http.StatusOK, w.Code, name)
	}
	assert.Equal(t, http.StatusNotFound, getStatic(t, vendor, "/static/vendor/.gitkeep").Code)
}

func TestStaticHandler_NoAuthOrRateLimit(t *testing.T) {
	// handler 自身不挂任何中间件：无 Authorization 也 200，连发不产生 429。
	h := NewStaticHandler(staticFS(), "/static/vendor")
	for range 50 {
		w := getStatic(t, h, "/static/vendor/htmx.min.js")
		require.Equal(t, http.StatusOK, w.Code)
	}
}

func TestStaticHandler_HeadAndNonGET(t *testing.T) {
	h := NewStaticHandler(staticFS(), "/static/vendor")
	const path = "/static/vendor/htmx.min.js"

	t.Run("HEAD 返回 200、空 body 与正确 Content-Type", func(t *testing.T) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodHead, path, nil))
		require.Equal(t, http.StatusOK, w.Code)
		assert.Empty(t, w.Body.String(), "HEAD 不得写响应体")
		assert.Equal(t, "text/javascript; charset=utf-8", w.Header().Get("Content-Type"))
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	})

	t.Run("GET 仍返回文件本体", func(t *testing.T) {
		w := getStatic(t, h, path)
		require.Equal(t, http.StatusOK, w.Code)
		assert.NotEmpty(t, w.Body.String())
	})

	t.Run("POST 404", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("x"))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, "只服务 GET / HEAD")
	})
}
