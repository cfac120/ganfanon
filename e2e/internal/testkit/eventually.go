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
	// RetryExhaustedBudget 消费侧五次重试耗尽至死信落盘：OB7 口径 5 次尝试、退避 1s→30s 含 0–20% 抖动
	//（最坏约 18s），加 Outbox 5s 轮询与余量。
	RetryExhaustedBudget = 90 * time.Second
	// DeadLetterBudget 发布侧 Outbox 死信：10 次尝试、9 段退避 1s/2s/4s/8s/16s/30s×4 合计 151s 为下限，
	// 另加 0~20% 抖动、5s 轮询粒度与单次发送耗时（04 阶段 12：实际约 3 分钟以上）。
	DeadLetterBudget = 5 * time.Minute
	// DeadlineTaskBudget 截止任务：任务周期 60s + leader 故障切换 ≤40s + 截止后下游通知收敛 45s + 余量。
	DeadlineTaskBudget = 150 * time.Second
	// DefaultPollInterval 短间隔轮询（禁固定长 sleep）。
	DefaultPollInterval = 500 * time.Millisecond
)

// Probe 返回是否收敛 + 最后快照（最后非空响应 / 业务 ID / trace ID）+ 错误。
type Probe func() (done bool, snapshot string, err error)

// Eventually 带 context 的有界轮询：首次立即检查、短间隔轮询、预算到点退出。
// 超时错误携带最后快照（响应/业务ID/trace ID；落文案前经 GC46 脱敏，调用方 t.Fatalf 打印不致泄露）；
// probe 错误立即上抛；ctx 取消即退出。
func Eventually(ctx context.Context, budget, interval time.Duration, probe Probe) error {
	return eventually(ctx, budget, interval, nil, probe)
}

// EventuallyTolerant 与 Eventually 相同，但 probe 返回被 tolerate 判定为「可重试的瞬态错误」时不立即上抛，
// 按间隔继续轮询到预算用尽——用于预期会先出现 502/503 或「目录失败 503」的收敛等待（N21/N39）。
// 预算内始终瞬态则超时错误附带瞬态次数、最后一次错误与最后快照；未被 tolerate 的错误仍立即上抛。
func EventuallyTolerant(ctx context.Context, budget, interval time.Duration, tolerate func(error) bool, probe Probe) error {
	if tolerate == nil {
		tolerate = func(error) bool { return false }
	}
	return eventually(ctx, budget, interval, tolerate, probe)
}

func eventually(ctx context.Context, budget, interval time.Duration, tolerate func(error) bool, probe Probe) error {
	deadline := time.Now().Add(budget)
	var lastSnapshot string
	var lastTransient error
	transientCount := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, snap, err := probe()
		if snap != "" {
			lastSnapshot = snap
		}
		if err != nil {
			if tolerate == nil || !tolerate(err) {
				return fmt.Errorf("eventually probe: %w（最后快照 %s）", err, redactText(lastSnapshot))
			}
			lastTransient = err
			transientCount++
		} else if done {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastTransient != nil {
				return fmt.Errorf("eventually 超时（预算 %v，期间 %d 次瞬态错误，最后一次: %v）：最后快照 %s",
					budget, transientCount, redactText(lastTransient.Error()), redactText(lastSnapshot))
			}
			return fmt.Errorf("eventually 超时（预算 %v）：最后快照 %s", budget, redactText(lastSnapshot))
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
