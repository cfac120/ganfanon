package order

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gather(t *testing.T, reg *prometheus.Registry) map[string]*dto.MetricFamily {
	t.Helper()
	fams, err := reg.Gather()
	require.NoError(t, err)
	out := map[string]*dto.MetricFamily{}
	for _, f := range fams {
		out[f.GetName()] = f
	}
	return out
}

// TestPromMetrics — GC52：自有指标注册 + 预置全序列 + 递增/Set 语义；
// payment_reopen_exhausted_total 不得由本服务产生。
func TestPromMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewPromMetrics(reg)
	fams := gather(t, reg)
	for _, name := range []string{
		"order_saga_compensation_failure_total", "payment_succeeded_after_cancel_total",
		"payment_succeeded_after_completed_total", "order_stuck_count",
		"upload_rejected_total", "upload_presign_rejected_total", "redis_write_failed_total",
	} {
		assert.Contains(t, fams, name, "启动即暴露 %s", name)
	}
	assert.NotContains(t, fams, "payment_reopen_exhausted_total", "归 payment-svc，本服务无递增点")

	// 预置序列：saga 5 action / stuck 4 态 / upload 3 reason / presign 2 / redis 2 op。
	assert.Len(t, fams["order_saga_compensation_failure_total"].GetMetric(), 5)
	assert.Len(t, fams["order_stuck_count"].GetMetric(), 4)
	assert.Len(t, fams["upload_rejected_total"].GetMetric(), 3)
	assert.Len(t, fams["upload_presign_rejected_total"].GetMetric(), 2)
	assert.Len(t, fams["redis_write_failed_total"].GetMetric(), 2)

	m.IncSagaCompensationFailure("cancel_pending")
	m.IncPaymentSucceededAfterCancel()
	m.IncPaymentSucceededAfterCompleted()
	m.IncUploadRejected(RejectSizeExceeded)
	m.IncUploadPresignRejected("daily_quota")
	m.IncRedisWriteFailed("lock_acquire")
	m.SetStuckCount("PENDING", 3)
	m.SetStuckCount("PENDING", 0) // Gauge 回落

	fams = gather(t, reg)
	counterVal := func(name, label, val string) float64 {
		for _, mt := range fams[name].GetMetric() {
			matched := false
			for _, lp := range mt.GetLabel() {
				if lp.GetName() == label {
					matched = lp.GetValue() == val
				}
			}
			if matched {
				return mt.GetCounter().GetValue()
			}
		}
		return -1
	}
	assert.Equal(t, float64(1), counterVal("order_saga_compensation_failure_total", "action", "cancel_pending"))
	assert.Equal(t, float64(1), fams["payment_succeeded_after_cancel_total"].GetMetric()[0].GetCounter().GetValue())
	assert.Equal(t, float64(1), fams["payment_succeeded_after_completed_total"].GetMetric()[0].GetCounter().GetValue())
	assert.Equal(t, float64(1), counterVal("upload_rejected_total", "reason", RejectSizeExceeded))
	assert.Equal(t, float64(1), counterVal("upload_presign_rejected_total", "reason", "daily_quota"))
	assert.Equal(t, float64(1), counterVal("redis_write_failed_total", "op", "lock_acquire"))
	pendingFound := false
	for _, mt := range fams["order_stuck_count"].GetMetric() {
		for _, lp := range mt.GetLabel() {
			if lp.GetName() == "status" && lp.GetValue() == "PENDING" {
				pendingFound = true
				assert.Equal(t, float64(0), mt.GetGauge().GetValue(), "Gauge 逐轮 Set 回落")
			}
		}
	}
	require.True(t, pendingFound, "PENDING 序列须存在，否则回落断言零次执行")
}
