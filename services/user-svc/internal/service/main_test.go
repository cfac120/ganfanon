package service_test

import (
	"os"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
)

// TestMain 初始化全局 logger 单例：服务层各路径经 logger.L()/LFromContext 记审计与
// 业务日志（L13：未初始化即 panic）。development 落点写本地文件，与 ca-svc 服务测试
// 同款；单测内的 ObserverLogger 会保存本实例并在 cleanup 时恢复。
func TestMain(m *testing.M) {
	cleanup := logger.MustNew(
		logger.WithMode("development"),
		logger.WithServiceName("user-svc-test"),
		logger.WithLogDir("./logs/user-svc-test"),
	)
	code := m.Run()
	cleanup()
	os.Exit(code)
}
