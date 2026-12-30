package testkit

import (
	"context"
	"sync"
	"time"
)

type salvoGateKey struct{}

type salvoGate struct {
	ready *sync.WaitGroup
	start chan struct{}
}

func newSalvoGate(n int) *salvoGate {
	g := &salvoGate{ready: &sync.WaitGroup{}, start: make(chan struct{})}
	g.ready.Add(n)
	go func() {
		g.ready.Wait()
		close(g.start)
	}()
	return g
}

func (g *salvoGate) wait(ctx context.Context) error {
	g.ready.Done()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-g.start:
		return nil
	}
}

// FireSalvo 是阶段 9 竞态齐射底座（03 阶段 9 实现纪律）：n 个 goroutine 先在 start channel 上
// 同步等待，close(start) 后同时起跑 fire(ctx, i)，结果与错误按下标 i 对齐回主 goroutine。
// goroutine 内不调 require/Fatal——fire 返回 error，由主 goroutine 断言（纪律：无 goroutine 内 Fatal）。
//
// 并发度 n 由调用方控制在对应 burst 之下（单客户 ≤6、全局 ≤15，纪律 2）；起跑前调用方先
// WaitBucketRecovery 等令牌桶回满，齐射后后续请求经两层限速器按稳态速率自然冷却。
// ctx 取消时各 goroutine 以 ctx.Err() 退出，不挂死。
func FireSalvo[R any](ctx context.Context, n int, fire func(ctx context.Context, i int) (R, error)) ([]R, []error) {
	return fireSalvo(ctx, n, fire, false)
}

// FireSalvoHTTP 在 FireSalvo 基础上增加限速后的第二道闸门：全部 HTTP 请求先完成两层限速等待，
// 再同时进入 Client.Do，避免先放行的短请求在其余请求仍排队时提前完成。
func FireSalvoHTTP[R any](ctx context.Context, n int, fire func(ctx context.Context, i int) (R, error)) ([]R, []error) {
	return fireSalvo(ctx, n, fire, true)
}

func fireSalvo[R any](ctx context.Context, n int, fire func(ctx context.Context, i int) (R, error), httpGate bool) ([]R, []error) {
	if httpGate && n > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		ctx = context.WithValue(ctx, salvoGateKey{}, newSalvoGate(n))
	}
	results := make([]R, n)
	errs := make([]error, n)
	if n <= 0 {
		return results, errs
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			case <-start:
			}
			// start 与 ctx.Done 双就绪时 select 随机选支；起跑后复查 ctx，
			// 使「ctx 已取消」确定性以 ctx.Err 退出，不误发 fire。
			if err := ctx.Err(); err != nil {
				errs[i] = err
				return
			}
			results[i], errs[i] = fire(ctx, i)
		}(i)
	}
	close(start)
	wg.Wait()
	return results, errs
}
