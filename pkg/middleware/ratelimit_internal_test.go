package middleware

// 内部测试: 测试到期清理功能
import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"testing/synctest"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
)

// initTestLogger 初始化全局 logger，避免 AuditFailure 因 logger 为 nil 而 panic。
func initTestLogger(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithServiceName("test-middleware"))
	t.Cleanup(func() {
		cleanup()
		logger.Reset()
	})
}

// testCtx 返回随用例结束自动取消的 ctx：清理 goroutine 由 buildHandler 惰性启动，
// 不取消会在测试进程内留下常驻 goroutine。
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

type testClock struct{ t atomic.Int64 }

func (c *testClock) Now() time.Time      { return time.Unix(c.t.Load(), 0) }
func (c *testClock) Set(ts time.Time)    { c.t.Store(ts.Unix()) }
func (c *testClock) Add(d time.Duration) { c.t.Add(int64(d.Seconds())) }

func TestCleanup_ExpiredEntriesRemoved(t *testing.T) {
	initTestLogger(t)
	testutil.PinGinTestMode()
	router := gin.New()
	clk := &testClock{}
	clk.Set(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))

	// 直接构造 middleware struct，以便测试中手动触发清理。
	// RateLimitMiddleware() 返回的是 gin.HandlerFunc，无法访问 cleanupIPs()。
	cfg := config{
		ipLimit:         1,
		ipBurst:         1,
		now:             clk.Now,
		cleanupInterval: 5 * time.Minute,
		ctx:             testCtx(t),
	}
	m := &rateLimitMiddleware{cfg: cfg}
	router.Use(m.buildHandler())
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	makerequest := func(ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/test", nil)
		req.RemoteAddr = ip
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// IP-A 用完配额
	w1 := makerequest("192.168.1.1:1234")
	assert.Equal(t, http.StatusOK, w1.Code)
	w2 := makerequest("192.168.1.1:1234")
	assert.Equal(t, http.StatusTooManyRequests, w2.Code)

	// 推进假时钟 6 分钟（超过 5 分钟清理阈值），手动触发清理。
	clk.Add(6 * time.Minute)
	m.cleanupIPs()

	// 另一 IP 的请求正常工作。
	makerequest("10.0.0.2:5678")

	// IP-A 的旧条目已被清理，新请求应重新创建 limiter 并通过。
	w3 := makerequest("192.168.1.1:1234")
	assert.Equal(t, http.StatusOK, w3.Code)
}

func TestCleanup_ActiveEntriesPreserved(t *testing.T) {
	initTestLogger(t)
	testutil.PinGinTestMode()
	router := gin.New()
	clk := &testClock{}
	clk.Set(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))

	// 使用高 burst 确保所有请求都能通过，不依赖真实时钟的 token 恢复。
	cfg := config{
		ipLimit:         10,
		ipBurst:         10,
		now:             clk.Now,
		cleanupInterval: 5 * time.Minute,
		ctx:             testCtx(t),
	}
	m := &rateLimitMiddleware{cfg: cfg}
	router.Use(m.buildHandler())
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	makerequest := func(ip string) {
		req := httptest.NewRequest("GET", "/test", nil)
		req.RemoteAddr = ip
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
	}

	ip := "192.168.1.1:1234"

	// t=0: 首次请求，lastAccess = t=0
	makerequest(ip)
	clk.Add(3 * time.Minute)

	// t=3min: lastAccess 更新为 t=3min
	makerequest(ip)
	clk.Add(3 * time.Minute)

	// t=6min: lastAccess 更新为 t=6min
	makerequest(ip)

	// 手动触发清理，阈值 = t=6min - 5min = t=1min
	m.cleanupIPs()

	// IP-A 的 lastAccess = t=6min > 阈值 t=1min，条目应保留。
	// ClientIP() 会剥离端口，所以 key 为 "192.168.1.1"。
	_, exists := m.ipLimiters.Load("192.168.1.1")
	assert.True(t, exists, "active entry should not be cleaned up")
}

// TestCleanup_Roles_ExpiredRemovedActivePreserved 锁 cleanupRoles 的过期清理与
// 二次验证保留（rateLimitMiddleware 唯一未覆盖的清理路径）：lastAccess 早于
// 阈值（now-cleanupInterval）的 user_id 条目被删，阈值内的活跃条目必须保留。
func TestCleanup_Roles_ExpiredRemovedActivePreserved(t *testing.T) {
	initTestLogger(t)
	clk := &testClock{}
	clk.Set(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))

	// ipLimit=0 仅启用角色维度，直接构造 struct 以手动触发 cleanupRoles。
	cfg := config{
		now:             clk.Now,
		roleLimits:      map[string]roleLimit{"customer": {rps: 5, burst: 5}},
		cleanupInterval: 5 * time.Minute,
		ctx:             testCtx(t),
	}
	m := &rateLimitMiddleware{cfg: cfg}
	m.roleLimiters.entry = map[string]*limiterEntry{}

	// u_old：lastAccess 落在阈值之前 → 应被清理。
	expired := &limiterEntry{limiter: rate.NewLimiter(rate.Limit(5), 5)}
	expired.lastAccess.Store(clk.Now().Add(-10 * time.Minute).Unix())
	m.roleLimiters.entry["u_old"] = expired

	// u_new：lastAccess=now → 应保留。
	active := &limiterEntry{limiter: rate.NewLimiter(rate.Limit(5), 5)}
	active.lastAccess.Store(clk.Now().Unix())
	m.roleLimiters.entry["u_new"] = active

	m.cleanupRoles()

	_, hasOld := m.roleLimiters.entry["u_old"]
	assert.False(t, hasOld, "过期角色条目应被清理")
	_, hasNew := m.roleLimiters.entry["u_new"]
	assert.True(t, hasNew, "活跃角色条目不得被误删")
}

// TestCleanupLoop_StopsOnContextCancel 用 testing/synctest 假时钟 + **效果断言**
// 确定性地锁「ctx 取消后清理循环退出」这条生命周期契约（不按 runtime.NumGoroutine()
// 计数：进程级 goroutine 计数会被其他用例的残留 goroutine 抬高基线，既可能掩盖真实泄漏、
// 也可能误报，且用例间互相耦合）。
//
// 断言方式不看 goroutine 数，而看清理循环的**可观测效果**——它删不删陈旧条目：
//
//	① 未取消 + 假时钟跨过一个周期 → 陈旧条目必须被删（证明循环确实在跑，否则①的
//	   ② 只是「循环从没启动过」也会通过）
//	② cancel() + 假时钟再跨多个周期 → 陈旧条目必须仍在（反向断言，证明循环确已退出）
//
// 两个方向都不可由对方替代，故同时保留。
func TestCleanupLoop_StopsOnContextCancel(t *testing.T) {
	initTestLogger(t)
	testutil.PinGinTestMode()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		m := &rateLimitMiddleware{cfg: config{
			ipLimit:         1,
			ipBurst:         1,
			now:             time.Now, // 泡内假时钟
			cleanupInterval: time.Minute,
			ctx:             ctx,
		}}
		router := gin.New()
		router.Use(m.buildHandler())
		router.GET("/ip", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{}) })

		// 首个请求经 sync.Once 惰性启动清理 goroutine
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ip", nil))
		synctest.Wait()

		// ① 循环在跑：陈旧条目（lastAccess 早于 now-cleanupInterval）被清理
		stale := &limiterEntry{limiter: rate.NewLimiter(1, 1)}
		stale.lastAccess.Store(time.Now().Add(-2 * time.Minute).Unix())
		m.ipLimiters.Store("1.2.3.4", stale)
		time.Sleep(2 * time.Minute) // 假时钟推进，ticker 转两次
		synctest.Wait()
		_, cleaned := m.ipLimiters.Load("1.2.3.4")
		assert.False(t, cleaned, "未取消时陈旧条目必须被清理（证明清理循环确实在运行）")

		// ② 取消后循环退出：陈旧条目不再被清理
		cancel()
		synctest.Wait()
		kept := &limiterEntry{limiter: rate.NewLimiter(1, 1)}
		kept.lastAccess.Store(time.Now().Add(-2 * time.Minute).Unix())
		m.ipLimiters.Store("5.6.7.8", kept)
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		_, stillThere := m.ipLimiters.Load("5.6.7.8")
		assert.True(t, stillThere, "cancel 后清理循环必须停止（否则清理 goroutine 泄漏）")
	})
}

// TestCleanupLoop_NeverStartedWhenAllDisabled 反向锁「全维度禁用时不起goroutine」：
// 禁用态buildHandler 走纯转发分支、不触碰 cleanupOnce，故泡内除测试goroutine 外无任何
// goroutine；此处以「陈旧条目不会被清理」作为该分支的可观测等价物。
func TestCleanupLoop_NeverStartedWhenAllDisabled(t *testing.T) {
	initTestLogger(t)
	testutil.PinGinTestMode()

	synctest.Test(t, func(t *testing.T) {
		m := &rateLimitMiddleware{cfg: config{
			now:             time.Now,
			cleanupInterval: time.Minute,
			ctx:             testCtx(t),
		}}
		router := gin.New()
		router.Use(m.buildHandler())
		router.GET("/ip", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{}) })

		countBuckets := func() int {
			n := 0
			m.ipLimiters.Range(func(_, _ any) bool { n++; return true })
			return n
		}
		require.Equal(t, 0, countBuckets(), "初始桶表为空")
		for range 3 {
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ip", nil))
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		assert.Equal(t, 0, countBuckets(), "全维度禁用时不得创建任何限流桶（清理循环未启动）")
	})
}
