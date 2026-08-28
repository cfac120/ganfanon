// Package testutil 提供跨服务共用的纯技术测试 helper（零领域知识）：
// gin 测试上下文构造、zap observer 审计断言 logger。各服务测试不应再各自
// 复制这些样板（sqlmock/redis 等与服务存储结构耦合的 helper 仍留在服务内）。
package testutil

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// JSONContext 构造带 JSON body 的测试 gin.Context（Content-Type 已置）。
func JSONContext(t *testing.T, method, path, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, w
}

// QueryContext 构造无 body 的测试 gin.Context（GET/DELETE + query 参数路径）。
func QueryContext(t *testing.T, method, path string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, path, nil)
	return c, w
}

// ObserverLogger 注入 zaptest observer 作为全局 logger（审计/WARN 断言前提），
// 依赖 pkg/logger.SetTestLogger 测试钩子；cleanup 时复位。
func ObserverLogger(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, recorded := observer.New(zapcore.DebugLevel)
	logger.SetTestLogger(zap.New(core))
	t.Cleanup(logger.Reset)
	return recorded
}
