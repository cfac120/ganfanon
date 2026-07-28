package outbox

import (
	"math"
	"math/rand/v2"
	"time"
)

// computeNextDelay 计算下次重试的延迟时长（指数退避 + 随机抖动 0~20%，再 clamp 到 max）。
func computeNextDelay(attempts int, base, max time.Duration) time.Duration {
	// 指数退避：base × 2^(attempts-1)
	pow := math.Pow(2, float64(attempts-1))
	var delay time.Duration
	if math.IsInf(pow, 1) {
		// 溢出时直接取 max，避免 Inf 参与后续计算
		delay = max
	} else {
		delay = time.Duration(float64(base) * pow)
	}

	// 随机抖动 0~20% 后 clamp 到 max，确保最终延迟不超过 MaxRetryDelay
	jitter := time.Duration(float64(delay) * 0.2 * rand.Float64())

	return min(delay+jitter, max)
}
