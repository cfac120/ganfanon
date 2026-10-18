package grpcx

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestComputeBackoff 锁退避边界：100ms×2^(attempt-1) + 0~20% 抖动，
// 先加抖动再 clamp 到 5s。抖动为随机量，断言用确定性上下界：
// 下界 = 无抖动基准（不超过 cap），上界 = 基准×1.2（不超过 cap）。
func TestComputeBackoff(t *testing.T) {
	for _, attempt := range []int{1, 2, 3, 6, 7, 10} {
		t.Run(fmt.Sprintf("attempt=%d", attempt), func(t *testing.T) {
			delay := (100 * time.Millisecond) << (attempt - 1)
			backoff := computeBackoff(attempt)

			assert.GreaterOrEqual(t, backoff, min(delay, 5*time.Second),
				"退避不得低于无抖动基准（且不超 5s cap）")
			assert.LessOrEqual(t, backoff, min(delay+delay/5, 5*time.Second),
				"抖动上限 20%、整体上限 5s")
			if delay >= 5*time.Second {
				assert.Equal(t, 5*time.Second, backoff, "基准超过 5s 时恒为 cap")
			}
		})
	}
}
