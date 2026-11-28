package service

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// TestNewMetrics — GC52：两个专属指标名与标签严格登记；两个 reason 序列启动即预建零值；
// 重复注册复用既有 collector、不 panic。
func TestNewMetrics(t *testing.T) {
	t.Run("prebuilt_zero_series", func(t *testing.T) {
		reg := prometheus.NewRegistry()
		m := NewMetrics(reg)
		require.NotNil(t, m.EmailAttachmentFailed)
		require.NotNil(t, m.TargetRolesResolveFailed)

		// **先 Gather 再读值**：WithLabelValues 会惰性创建序列，先调它会让
		// 「启动即预建」的断言变成永真（变异验证曾漏检）。
		families, err := reg.Gather()
		require.NoError(t, err)
		names := map[string]int{}
		for _, f := range families {
			names[f.GetName()] = len(f.GetMetric())
		}
		require.Equal(t, 2, names["notify_email_attachment_failed_total"], "两个 reason 序列须启动即预建")
		require.Equal(t, 1, names["notify_target_roles_resolve_failed_total"])
		require.Len(t, names, 2, "不得新增登记外指标")

		require.Equal(t, float64(0), promtest.ToFloat64(m.EmailAttachmentFailed.WithLabelValues(ReasonURLExpired)))
		require.Equal(t, float64(0), promtest.ToFloat64(m.EmailAttachmentFailed.WithLabelValues(ReasonDownloadFailed)))
		require.Equal(t, float64(0), promtest.ToFloat64(m.TargetRolesResolveFailed))
	})

	t.Run("increment", func(t *testing.T) {
		m := NewMetrics(prometheus.NewRegistry())
		m.EmailAttachmentFailed.WithLabelValues(ReasonURLExpired).Inc()
		m.EmailAttachmentFailed.WithLabelValues(ReasonURLExpired).Inc()
		m.EmailAttachmentFailed.WithLabelValues(ReasonDownloadFailed).Inc()
		m.TargetRolesResolveFailed.Inc()
		require.Equal(t, float64(2), promtest.ToFloat64(m.EmailAttachmentFailed.WithLabelValues(ReasonURLExpired)))
		require.Equal(t, float64(1), promtest.ToFloat64(m.EmailAttachmentFailed.WithLabelValues(ReasonDownloadFailed)))
		require.Equal(t, float64(1), promtest.ToFloat64(m.TargetRolesResolveFailed))
	})

	t.Run("duplicate_registration_reuses_collector", func(t *testing.T) {
		reg := prometheus.NewRegistry()
		first := NewMetrics(reg)
		require.NotPanics(t, func() {
			second := NewMetrics(reg)
			// 复用既有 collector：经 second 递增须反映到同一序列。
			second.EmailAttachmentFailed.WithLabelValues(ReasonURLExpired).Inc()
			second.TargetRolesResolveFailed.Inc()
		})
		require.Equal(t, float64(1), promtest.ToFloat64(first.EmailAttachmentFailed.WithLabelValues(ReasonURLExpired)))
		require.Equal(t, float64(1), promtest.ToFloat64(first.TargetRolesResolveFailed))
	})

	t.Run("nil_registerer_uses_default", func(t *testing.T) {
		require.NotPanics(t, func() {
			m := NewMetrics(nil)
			require.NotNil(t, m)
		})
	})
}

// TestMetrics_ReasonLabels — N20：reason 只有两个登记取值，不得把非过期失败误记为过期。
func TestMetrics_ReasonLabels(t *testing.T) {
	require.Equal(t, "url_expired", ReasonURLExpired)
	require.Equal(t, "download_failed", ReasonDownloadFailed)
}
