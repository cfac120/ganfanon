package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDefaultDecide_FailureRate 缺省决策器的失败率必须贴近 10%（PAY6）：
// 直接 `b[0]%10` 会因 256%10=6 把失败率抬到 26/256≈10.16%，本用例以宽区间
// （±3pp，约 45σ，n=100k 下不可能误报）守住该分布口径。
func TestDefaultDecide_FailureRate(t *testing.T) {
	const n = 100_000
	failed := 0
	for i := 0; i < n; i++ {
		ok, err := defaultDecide()
		require.NoError(t, err)
		if !ok {
			failed++
		}
	}
	rate := float64(failed) / n
	assert.InDelta(t, 0.10, rate, 0.03, "失败率 %.4f 应贴近 10%%（PAY6）", rate)
}
