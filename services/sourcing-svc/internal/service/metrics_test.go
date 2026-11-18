package service

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// TestMetrics_RegistrationAndScrape — 注册接线 + /metrics 样本（GC52 / 组件⑦骨架 2）：
// sourcing_ranking_failed_total 无标签；redis_write_failed_total{op} 预初始化
// lock_acquire / lock_renew 两序列；正常路径不计数（DeadlineCron 测试另证）。
func TestMetrics_RegistrationAndScrape(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics()
	m.InitSeries()
	require.NoError(t, reg.Register(m.RankingFailed))
	require.NoError(t, reg.Register(m.RedisWriteFailed))

	// 失败路径计数（正常路径不计数由截止/Cron 测试的 ToFloat64==0 断言承载）
	m.RankingFailed.Inc()
	m.RedisWriteFailed.WithLabelValues(OpLockAcquire).Inc()

	expected := `
# HELP sourcing_ranking_failed_total sourcing deadline/ranking transaction failures that left the sourcing OPEN (normal <3 and idempotent hits excluded).
# TYPE sourcing_ranking_failed_total counter
sourcing_ranking_failed_total 1
# HELP redis_write_failed_total Redis write failures by operation (lock_acquire / lock_renew for leader locks).
# TYPE redis_write_failed_total counter
redis_write_failed_total{op="lock_acquire"} 1
redis_write_failed_total{op="lock_renew"} 0
`
	require.NoError(t, promtest.GatherAndCompare(reg, strings.NewReader(expected),
		"sourcing_ranking_failed_total", "redis_write_failed_total"))
}
