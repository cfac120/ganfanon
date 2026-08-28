package middleware_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

// logEntry 是 pkg/logger JSON 日志行的最小结构（仅取断言所需字段）。
type logEntry struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

// readLogEntries 读取 pkg/logger 输出的 JSON-lines 日志文件。
func readLogEntries(t *testing.T, path string) []logEntry {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	var entries []logEntry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if sc.Text() == "" {
			continue
		}
		var e logEntry
		require.NoError(t, json.Unmarshal(sc.Bytes(), &e), "日志行必须是合法 JSON：%s", sc.Text())
		entries = append(entries, e)
	}
	require.NoError(t, sc.Err())
	return entries
}

// TestAuthFromHeaders 断言 gateway 注入的 X-User-ID/X-User-Role 被写入 ctx，
// 可经 CtxUserID/CtxUserRole 取回；任一缺失 → 401（apperr.ErrUnauthorized）。
func TestAuthFromHeaders(t *testing.T) {
	newRouter := func() *gin.Engine {
		r := gin.New()
		r.Use(middleware.AuthFromHeaders())
		r.GET("/me", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{
				"user_id": middleware.CtxUserID(c),
				"role":    middleware.CtxUserRole(c),
			})
		})
		return r
	}

	t.Run("headers present → 写入 ctx", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/me", nil)
		req.Header.Set("X-User-ID", "user-1")
		req.Header.Set("X-User-Role", "admin")

		w := httptest.NewRecorder()
		newRouter().ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.JSONEq(t, `{"user_id":"user-1","role":"admin"}`, w.Body.String())
	})

	t.Run("missing headers → 401", func(t *testing.T) {
		w := httptest.NewRecorder()
		newRouter().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/me", nil))

		require.Equal(t, http.StatusUnauthorized, w.Code)
		var body struct {
			Code int `json:"code"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, apperr.ErrUnauthorized.Code, body.Code)
	})

	t.Run("missing one header → 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/me", nil)
		req.Header.Set("X-User-ID", "user-1")

		w := httptest.NewRecorder()
		newRouter().ServeHTTP(w, req)

		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
}

// TestRequireRole 断言角色门禁：允许列表内放行，其余（含角色缺失）403（apperr.ErrForbidden）。
func TestRequireRole(t *testing.T) {
	newRouter := func() *gin.Engine {
		r := gin.New()
		r.Use(middleware.AuthFromHeaders())
		r.GET("/admin", middleware.RequireRole("admin", "senior_admin"), func(c *gin.Context) {
			c.Status(http.StatusOK)
		})
		return r
	}

	do := func(t *testing.T, r *gin.Engine, role string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/admin", nil)
		if role != "" {
			req.Header.Set("X-User-ID", "user-1")
			req.Header.Set("X-User-Role", role)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	t.Run("Allowed: admin 访问管理端点 200", func(t *testing.T) {
		w := do(t, newRouter(), "admin")
		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("Denied: customer 访问 403", func(t *testing.T) {
		w := do(t, newRouter(), "customer")
		require.Equal(t, http.StatusForbidden, w.Code)
		var body struct {
			Code int `json:"code"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, apperr.ErrForbidden.Code, body.Code)
	})

	t.Run("no role in ctx → 403", func(t *testing.T) {
		// 仅挂 RequireRole 不挂 AuthFromHeaders：角色缺失也必须 403，不能放行。
		r := gin.New()
		r.GET("/admin", middleware.RequireRole("admin"), func(c *gin.Context) {
			c.Status(http.StatusOK)
		})
		w := do(t, r, "")
		assert.Equal(t, http.StatusForbidden, w.Code)
	})
}

// TestRequireRole_HeaderSpoofGuard 锁住已知限制 1（实施计划 §4.2 REST 认证模型）：
// 开发模式下绕过 gateway 直接设置 header 可以通过（身份信任委托），
// 但必须产生 WARN 日志提示身份可伪造；生产防伪边界由 NetworkPolicy 保证（DP1）。
func TestRequireRole_HeaderSpoofGuard(t *testing.T) {
	t.Setenv("LOG_MODE", "development")
	logDir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithServiceName("rbac_test"),
		logger.WithLogDir(logDir),
	)
	require.NoError(t, err)
	t.Cleanup(func() { cleanup(); logger.Reset() })

	r := gin.New()
	r.Use(middleware.AuthFromHeaders())
	r.GET("/admin", middleware.RequireRole("admin"), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.Header.Set("X-User-ID", "user-1")
	req.Header.Set("X-User-Role", "admin")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, "开发模式下直接设置 header 可过（已知限制 1）")

	cleanup() // Sync 落盘
	entries := readLogEntries(t, filepath.Join(logDir, "rbac_test_log.json"))
	warned := false
	for _, e := range entries {
		if e.Level == "warn" && strings.Contains(e.Msg, "spoof") {
			warned = true
		}
	}
	assert.True(t, warned, "开发模式必须产生防伪 WARN 日志")
}
