package service

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func TestNormalizePaging(t *testing.T) {
	tests := []struct {
		name           string
		page, pageSize int
		wantPage       int
		wantSize       int
	}{
		{name: "defaults", wantPage: 1, wantSize: 20},
		{name: "page only", page: 2, wantPage: 2, wantSize: 20},
		{name: "size only", pageSize: 50, wantPage: 1, wantSize: 50},
		{name: "explicit", page: 3, pageSize: 25, wantPage: 3, wantSize: 25},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			page, size, err := NormalizePaging(tc.page, tc.pageSize)
			require.NoError(t, err)
			require.Equal(t, tc.wantPage, page)
			require.Equal(t, tc.wantSize, size)
			require.NoError(t, CheckPaging(tc.page, tc.pageSize))
		})
	}
	for _, tc := range []struct{ page, size int }{{page: -1, size: 20}, {page: 1, size: 101}, {page: 1_000_001, size: 20}} {
		_, _, err := NormalizePaging(tc.page, tc.size)
		require.Error(t, err)
		require.Error(t, CheckPaging(tc.page, tc.size))
	}
}

func TestIncRedisWriteFailed(t *testing.T) {
	before := redisWriteFailedValue(t, "coupon_lock")
	IncRedisWriteFailed("coupon_lock")
	require.Equal(t, before+1, redisWriteFailedValue(t, "coupon_lock"))
}

func redisWriteFailedValue(t *testing.T, op string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "redis_write_failed_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "op" && label.GetValue() == op {
					return metric.GetCounter().GetValue()
				}
			}
		}
	}
	t.Fatalf("redis_write_failed_total{op=%q} 不存在", op)
	return 0
}
