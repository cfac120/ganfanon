// Package testutil 提供跨服务共用的纯技术测试 helper（零领域知识）：
// gin 测试上下文构造、zap observer 审计断言 logger。各服务测试不应再各自
// 复制这些样板（sqlmock/redis 等与服务存储结构耦合的 helper 仍留在服务内）。
//
// 两个 logger helper 操作全局 logger：进入时保存前值、cleanup 时恢复
// （前值为 nil 则 Reset，不可走 SetTestLogger(nil)——会 panic）。因此不可与
// t.Parallel() 混用（全局态互踩）；恢复以「最近一次安装」为准，嵌套安装后外层
// 不能依赖安装前的 logger 继续断言——复位为 nil 后 logger.Current() 返回 nil，
// logger.L()/S() 回退为进程级 no-op（不 panic，但日志被静默丢弃，断言落空）。
// 按日志条数 / 内容断言一律基于 ObserverLogger 返回的 recorded（计数 helper 不在
// 本包契约内），不得绕开本包自行安装 observer 全局 core（破坏保存-恢复）。
package testutil

import (
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// ginTestModeOnce 统一在首次构造测试 context（或显式调用 [PinGinTestMode]）时切换
// gin 测试模式：debug 模式下 CreateTestContext 每次向 stderr 打 [GIN-debug] 噪声。
// gin.SetMode 写的是非原子包级变量，sync.Once 保证进程内只写一次——testutil 由此成为
// 进程内 gin.SetMode 的唯一写者，调用方不得手抄 SetMode：Once 语义下后写
// 不落，跨包互踩时静默失效；helper 自身不引入数据竞争点。
var ginTestModeOnce sync.Once

// restoreLogger 返回恢复保存的全局 logger 的 cleanup 函数：prev 为 nil（未初始
// 化 / 已 Reset）时必须走 Reset——SetTestLogger(nil) 会 panic，两条路径不可合并。
func restoreLogger(prev *zap.Logger) func() {
	return func() {
		if prev == nil {
			logger.Reset()
			return
		}
		logger.SetTestLogger(prev)
	}
}

// PinGinTestMode 把进程内 gin 模式钉为 TestMode，是 testutil 作为「进程内
// gin.SetMode 唯一写者」对外的**显式入口**。
//
// 供不构造 gin.Context 的测试形态（例如 `router := gin.New()` +
// `router.ServeHTTP(w, req)`）显式钉模使用；与 JSONContext / QueryContext
// 共用同一个 Once，故重复调用无副作用、也不会与 helper 互踩。
func PinGinTestMode() {
	ginTestModeOnce.Do(func() { gin.SetMode(gin.TestMode) })
}

// JSONContext 构造带 JSON body 的测试 gin.Context（Content-Type 已置为
// application/json，绑定侧无须再设）。body 传 "" 的边界语义＝有 JSON
// 头、body 缺失（绑定得 io.EOF），仅供无 payload POST 或 EOF→400 定点测试；
// 有 payload 语义的场景禁用空串。
func JSONContext(t *testing.T, method, path, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	PinGinTestMode()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, w
}

// QueryContext 构造无 body 的测试 gin.Context（GET/DELETE + query 参数路径）。
func QueryContext(t *testing.T, method, path string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	PinGinTestMode()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, path, nil)
	return c, w
}

// ObserverLogger 注入 zaptest observer 作为全局 logger（审计/WARN 断言前提），
// 依赖 pkg/logger.SetTestLogger 测试钩子；cleanup 时恢复前值（全局态，见包注释
// 的并行约束）。
func ObserverLogger(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	prev := logger.Current()
	core, recorded := observer.New(zapcore.DebugLevel)
	logger.SetTestLogger(zap.New(core))
	t.Cleanup(restoreLogger(prev))
	return recorded
}

// BubbleSafeLogger 为 synctest bubble 内测试安装 nop 全局 logger，cleanup 时复位。
// development 模式日志的 lumberjack mill goroutine 在首次写入时惰性 spawn，
// 若发生在 bubble 内会成为永不退出的 bubble goroutine（synctest 必判死锁）；
// 且审计侧 mill 无法在构造期强制提前——bubble 测试一律用本 helper 替代
// MustNew(development+logDir)，需要读文件断言日志内容的测试不进 bubble。
func BubbleSafeLogger(t *testing.T) {
	t.Helper()
	prev := logger.Current()
	logger.SetTestLogger(zap.NewNop())
	t.Cleanup(restoreLogger(prev))
}
