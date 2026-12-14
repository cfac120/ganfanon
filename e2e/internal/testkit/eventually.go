package testkit

import (
	"context"
	"fmt"
	"time"
)

// 异步等待预算（测试预算非生产 SLO，总述 §4.2 / 阶段 4.2）。
const (
	// AsyncConvergeBudget 普通通知/状态收敛：覆盖 Outbox 5s 轮询 + 抖动。
	AsyncConvergeBudget = 45 * time.Second
	// LeaderCronBudget leader/cron 等待：任务周期 60s + leader 故障切换 ≤40s（TTL30s + 一次争锁 ≤10s），
	// 须 >100s 并留调度余量（GC28）；90s 不能覆盖最坏窗口。
	LeaderCronBudget = 120 * time.Second
	// DefaultPollInterval 短间隔轮询（禁固定长 sleep）。
	DefaultPollInterval = 500 * time.Millisecond
)

// Probe 返回是否收敛 + 最后快照（最后非空响应 / 业务 ID / trace ID）+ 错误。
type Probe func() (done bool, snapshot string, err error)

// Eventually 带 context 的有界轮询：首次立即检查、短间隔轮询、预算到点退出。
// 超时错误携带最后快照（响应/业务ID/trace ID）；probe 错误立即上抛；ctx 取消即退出。
func Eventually(ctx context.Context, budget, interval time.Duration, probe Probe) error {
	deadline := time.Now().Add(budget)
	var lastSnapshot string
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, snap, err := probe()
		if snap != "" {
			lastSnapshot = snap
		}
		if err != nil {
			return fmt.Errorf("eventually probe: %w（最后快照 %s）", err, lastSnapshot)
		}
		if done {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("eventually 超时（预算 %v）：最后快照 %s", budget, lastSnapshot)
		}
		wait := interval
		if remaining < wait {
			wait = remaining
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}
