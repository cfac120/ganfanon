package middleware

// 内部测试: 测试到期清理功能
import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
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

type testClock struct{ t atomic.Int64 }

func (c *testClock) Now() time.Time      { return time.Unix(c.t.Load(), 0) }
func (c *testClock) Set(ts time.Time)    { c.t.Store(ts.Unix()) }
func (c *testClock) Add(d time.Duration) { c.t.Add(int64(d.Seconds())) }

func TestCleanup_ExpiredEntriesRemoved(t *testing.T) {
	initTestLogger(t)
	gin.SetMode(gin.TestMode)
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
	gin.SetMode(gin.TestMode)
	router := gin.New()
	clk := &testClock{}
	clk.Set(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))

	// 使用高 burst 确保所有请求都能通过，不依赖真实时钟的 token 恢复。
	cfg := config{
		ipLimit:         10,
		ipBurst:         10,
		now:             clk.Now,
		cleanupInterval: 5 * time.Minute,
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
