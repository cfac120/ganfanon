package product

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
)

// TestMetrics_Registered 锁 GC52 三指标注册与标签名。
func TestMetrics_Registered(t *testing.T) {
	gathered, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	names := map[string]bool{}
	for _, mf := range gathered {
		names[mf.GetName()] = true
	}
	require.True(t, names["upload_rejected_total"])
	require.True(t, names["upload_presign_rejected_total"])
	require.True(t, names["redis_write_failed_total"])
}

// TestMetrics_Preinitialized 锁两件事：① 每个声明的 reason / op 序列在首个业务样本前即存在
// （启动验收不依赖制造失败请求）；② **实发标签值不得越出声明值域**——预置与递增同源
// （uploadRejectReasons / presignRejectReasons），否则面板按预置值域配置会漏掉实际发生的拒绝。
// 不断言具体计数值：同包其他用例会合法递增这些计数器，断言 0 会形成测试顺序脆弱点。
func TestMetrics_Preinitialized(t *testing.T) {
	checkCounterVec(t, "upload_rejected_total", "reason", uploadRejectReasons)
	checkCounterVec(t, "upload_presign_rejected_total", "reason", presignRejectReasons)
	checkCounterVec(t, "redis_write_failed_total", "op", []string{"coupon_lock", "coupon_idem", "presign_daily", "presign_pend", "lock_acquire", "lock_renew"})
}

func checkCounterVec(t *testing.T, name, label string, want []string) {
	t.Helper()
	gathered, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	var found *dto.MetricFamily
	for _, mf := range gathered {
		if mf.GetName() == name {
			found = mf
		}
	}
	require.NotNil(t, found, name)
	seen := map[string]float64{}
	for _, m := range found.GetMetric() {
		for _, lp := range m.GetLabel() {
			if lp.GetName() == label {
				seen[lp.GetValue()] = m.GetCounter().GetValue()
			}
		}
	}
	declared := make(map[string]bool, len(want))
	for _, v := range want {
		declared[v] = true
		val, ok := seen[v]
		require.True(t, ok, "%s{%s=%q} 序列缺失（未在首个业务样本前预置）", name, label, v)
		require.GreaterOrEqual(t, val, float64(0), "%s{%s=%q} 计数非负", name, label, v)
	}
	// 实发标签值不得越出声明值域（预置与递增点同源的机械校验）。
	for v := range seen {
		require.True(t, declared[v], "%s{%s=%q} 未在声明值域内（预置与递增点漂移）", name, label, v)
	}
}

func counterValue(t *testing.T, name, label, value string) float64 {
	t.Helper()
	gathered, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, mf := range gathered {
		if mf.GetName() != name {
			continue
		}
		for _, metric := range mf.GetMetric() {
			for _, pair := range metric.GetLabel() {
				if pair.GetName() == label && pair.GetValue() == value {
					return metric.GetCounter().GetValue()
				}
			}
		}
	}
	t.Fatalf("指标 %s{%s=%q} 不存在", name, label, value)
	return 0
}
