package service

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// redisOps 是 redis_write_failed_total{op} 的合法 op 值域（GC28 ⑤ 告警承载；
// GC52 §一 指标表登记名）。锁操作统一为 lock_acquire / lock_renew，业务键按 GC17 附表 A 键族对齐。
var redisOps = []string{"coupon_lock", "coupon_idem", "presign_daily", "presign_pend", "lock_acquire", "lock_renew"}

// RedisWriteFailedTotal 计数 Redis 写失败（GC28 ⑤：失败仅 WARN + 计数，DB 权威不受影响）。
// 放中立包：product 与 coupon 两域共用，避免域间 import 环。
var RedisWriteFailedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "redis_write_failed_total",
	Help: "Redis 写/释锁失败计数（GC28 ⑤）",
}, []string{"op"})

// IncRedisWriteFailed 递增 op 计数。
func IncRedisWriteFailed(op string) {
	RedisWriteFailedTotal.WithLabelValues(op).Inc()
}

func init() {
	// 预初始化：/metrics 在首个业务样本前即暴露全序列（启动验收不依赖制造失败请求）。
	for _, op := range redisOps {
		RedisWriteFailedTotal.WithLabelValues(op).Add(0)
	}
}
