package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
)

// swapHTTPDurationCollector 把包变量换成一次性本地 collector，使序列数断言不受
// 同包其它测试（或 -count>1 重复执行）的观测污染；测试结束原样写回。
func swapHTTPDurationCollector(t *testing.T) *prometheus.HistogramVec {
	t.Helper()
	orig := HTTPRequestDurationSeconds
	t.Cleanup(func() { HTTPRequestDurationSeconds = orig })
	HTTPRequestDurationSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "http_request_duration_seconds",
	}, []string{"method", "path", "status"})
	return HTTPRequestDurationSeconds
}

// TestHTTPMetricsPathIsRoutePattern 断言 GC52 的 `path` 标签取路由模板而非实际 URL：
// 同一路由 3 个不同 :id 只产生 1 条序列；未命中路由另计 1 条（固定占位 "-"），
// 合计 2 条。若标签落到实际路径，3 个 id 会各成一条（基数无界）。
func TestHTTPMetricsPathIsRoutePattern(t *testing.T) {
	testutil.PinGinTestMode()
	hist := swapHTTPDurationCollector(t)

	r := gin.New()
	r.Use(HTTPMetrics())
	r.GET("/mw/users/:id", func(c *gin.Context) { c.Status(http.StatusOK) })

	for _, id := range []string{"1", "2", "3"} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/mw/users/"+id, nil))
	}
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/mw/missing", nil))

	if got := promtestutil.CollectAndCount(hist); got != 2 {
		t.Fatalf("期望 2 条序列（路由模板 1 条 + 未命中占位 1 条），实际 %d", got)
	}
}

// TestHTTPMetricsRecordsPanicAsFiveOhOne 断言「本件必须挂最外层」的接线口径：
// HTTPMetrics 在 gin.Recovery **之前**注册时，handler panic 仍被记为 500 样本
// （Recovery 内层观测点收不到 panic 请求，5xx 率与 P99 会静默漏计）。
func TestHTTPMetricsRecordsPanicAsFiveOhOne(t *testing.T) {
	testutil.PinGinTestMode()
	hist := swapHTTPDurationCollector(t)

	r := gin.New()
	r.Use(HTTPMetrics(), gin.Recovery())
	r.GET("/mw/boom", func(*gin.Context) { panic("boom") })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/mw/boom", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("panic 应由 Recovery 写 500，实际 %d", w.Code)
	}

	if got := promtestutil.CollectAndCount(hist); got != 1 {
		t.Fatalf("panic 请求应计 1 条 500 序列，实际 %d", got)
	}
}
