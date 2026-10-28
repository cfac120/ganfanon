package middleware

import (
	"errors"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
)

// HTTPRequestDurationSeconds 是 GC52 通用指标 `http_request_duration_seconds`
// （Histogram，标签 = method / path / status）的唯一实现源，6 个 REST 服务复用，
// 不得在各服务内另建一份（与 M4 / M5 / M6 同源的横切件口径）。
var HTTPRequestDurationSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
	Name: "http_request_duration_seconds",
	Help: "REST request latency in seconds, labeled by method, route pattern and HTTP status code (GC52).",
	// 桶取 client_golang 默认档（5ms…10s），覆盖 REST 处理的毫秒到秒级时延；
	// GC52 只登记指标与标签，未定桶边界，故沿用公共默认值避免各服务分叉。
	Buckets: prometheus.DefBuckets,
}, []string{"method", "path", "status"})

func init() {
	// 注册口径与同包 AuthRevocationCheckUnavailableTotal 一致：AlreadyRegisteredError
	// 分支必须把「已注册的那个 collector」写回包变量，否则 Observe() 打进无人暴露的
	// 副本，/metrics 永远看不到本服务时延（fail-silent），GC52 的时延告警面静默失效。
	if err := prometheus.Register(HTTPRequestDurationSeconds); err != nil {
		are, ok := errors.AsType[prometheus.AlreadyRegisteredError](err)
		if !ok {
			panic("middleware: failed to register metric: " + err.Error())
		}
		existing, ok := are.ExistingCollector.(*prometheus.HistogramVec)
		if !ok {
			panic("middleware: registered collector is not a prometheus.HistogramVec")
		}
		HTTPRequestDurationSeconds = existing
	}
}

// HTTPMetrics 返回 GC52 HTTP 时延指标的 Gin 中间件，是 REST 服务的必接线点。
//
// 必须挂在中间件链**最外层**（早于 gin.Recovery）：Recovery 就地 recover panic 并写
// 500，若本件挂在其内层，panic 请求不会回到本观测点，5xx 率与 P99 会静默漏计。
//
// path 标签取 c.FullPath()（路由模板，含 `:id` 原文）而非实际 URL——基数受路由表
// 上界约束；未命中路由（404）时 FullPath 为空，一律落固定占位 "-"，不得把任意用户
// 路径写进标签（否则路径型扫描可无界膨胀序列数）。
func HTTPMetrics() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		path := c.FullPath()
		if path == "" {
			path = "-"
		}
		HTTPRequestDurationSeconds.WithLabelValues(
			c.Request.Method, path, strconv.Itoa(c.Writer.Status()),
		).Observe(time.Since(start).Seconds())
	}
}
