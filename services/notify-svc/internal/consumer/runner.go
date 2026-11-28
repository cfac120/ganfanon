package consumer

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/IBM/sarama"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/logger"
)

// 会话出错后的重入退避（与 service.Hub 的重订退避同口径）：ConsumeClaim 返回 error（IsProcessed /
// MarkProcessed / InsertDeadLetter 的 Mongo 错误）会让 Consume 立即以错返回；不退避地重入，
// Mongo 故障期间每组每秒就是多次「重新入组 + WARN」，刷日志并持续冲击 broker 与协调器。
const (
	reenterBackoffBase = time.Second
	reenterBackoffMax  = 30 * time.Second
)

// newGroupConfig GC44 / OB10：V4_2_0_0、OffsetOldest、手动 commit。
func newGroupConfig() *sarama.Config {
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Consumer.Offsets.AutoCommit.Enable = false
	cfg.Consumer.Offsets.Initial = sarama.OffsetOldest
	return cfg
}

// Runner 管理五个消费组的生命周期（每组一个 sarama.ConsumerGroup，独立位点）。
type Runner struct {
	brokers []string
	specs   []GroupSpec
	p       *Processor

	// newGroup / sleep 可注入：生产为 sarama.NewConsumerGroup 与真实计时等待，
	// 测试注入假消费组与记录型等待（不依赖 broker、不真实等待）。
	newGroup func(brokers []string, group string, cfg *sarama.Config) (sarama.ConsumerGroup, error)
	sleep    func(ctx context.Context, d time.Duration) bool

	mu          sync.Mutex
	groups      []sarama.ConsumerGroup
	cancel      context.CancelFunc
	drainCancel context.CancelFunc
	wg          sync.WaitGroup
}

// NewRunner 构造消费 runner（不连接；Start 时才建组）。
func NewRunner(brokers []string, specs []GroupSpec, p *Processor) (*Runner, error) {
	if len(brokers) == 0 {
		return nil, errors.New("consumer: brokers are required")
	}
	if len(specs) == 0 {
		return nil, errors.New("consumer: group specs are required")
	}
	return &Runner{
		brokers: brokers, specs: specs, p: p,
		newGroup: sarama.NewConsumerGroup, sleep: sleepCtx,
	}, nil
}

// sleepCtx 等待 d；ctx 先结束即返回 false（关停时不被退避睡眠拖住）。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Start 为每组建立消费组并启动会话循环。Consume 的返回分三种处置：
// 正常结束（再均衡等）立即重入；ErrClosedConsumerGroup 退出；其他错误按指数退避后再入
// （各组互不影响，GC19）。
func (r *Runner) Start(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	drainCtx, drainCancel := context.WithCancel(context.WithoutCancel(ctx))
	r.cancel = cancel
	r.drainCancel = drainCancel
	cfg := newGroupConfig()
	for _, spec := range r.specs {
		group, err := r.newGroup(r.brokers, spec.Group, cfg)
		if err != nil {
			cancel()
			drainCancel()
			return err
		}
		r.mu.Lock()
		r.groups = append(r.groups, group)
		r.mu.Unlock()

		r.wg.Add(1)
		go func(spec GroupSpec, group sarama.ConsumerGroup) {
			defer r.wg.Done()
			handler := &groupHandler{p: r.p, spec: spec, drainCtx: drainCtx}
			reenterDelay := reenterBackoffBase
			for ctx.Err() == nil {
				err := group.Consume(ctx, []string{spec.Topic}, handler)
				if err == nil {
					reenterDelay = reenterBackoffBase // 会话正常结束：立即重入
					continue
				}
				if errors.Is(err, sarama.ErrClosedConsumerGroup) {
					return
				}
				logger.LFromContext(ctx).Warn("consumer: session ended with error, will re-enter after backoff",
					zap.String("consumer_group", spec.Group), zap.Duration("backoff", reenterDelay), zap.Error(err))
				if !r.sleep(ctx, reenterDelay) {
					return
				}
				reenterDelay = min(reenterDelay*2, reenterBackoffMax)
			}
		}(spec, group)
	}
	return nil
}

// Stop 取消会话并等各组 ConsumeClaim 退出（GC53 ③：处理完已拉取批次并 commit 后退出）。
func (r *Runner) Stop() {
	if r.cancel != nil {
		r.cancel()
	}
	r.wg.Wait()
	if r.drainCancel != nil {
		r.drainCancel()
	}
	r.mu.Lock()
	groups := r.groups
	r.groups = nil
	r.mu.Unlock()
	for _, g := range groups {
		_ = g.Close()
	}
}

// Abort 只取消在途处理与重试，不在这里等待或关闭消费组，避免与并发执行的 Stop 重复收尾。
func (r *Runner) Abort() {
	if r.drainCancel != nil {
		r.drainCancel()
	}
}

// groupHandler 实现 sarama.ConsumerGroupHandler。
// commit 闭包 = MarkMessage + Commit（手动 commit，GC44）。
type groupHandler struct {
	p        *Processor
	spec     GroupSpec
	drainCtx context.Context
}

func (h *groupHandler) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (h *groupHandler) Cleanup(sarama.ConsumerGroupSession) error { return nil }

func (h *groupHandler) ConsumeClaim(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	ctx := session.Context()
	for {
		select {
		case msg, ok := <-claim.Messages():
			if !ok {
				return nil
			}
			if err := h.handle(h.drainCtx, session, msg); err != nil {
				return err
			}
		case <-ctx.Done():
			// 正常 Stop 不取消 drainCtx，已拉取的缓冲消息仍处理并 commit；硬超时 Abort 才取消它。
			return h.drainBuffered(h.drainCtx, session, claim)
		}
	}
}

func (h *groupHandler) handle(ctx context.Context, session sarama.ConsumerGroupSession, msg *sarama.ConsumerMessage) error {
	m := Message{
		Topic: msg.Topic, Value: msg.Value, Headers: derefHeaders(msg.Headers),
	}
	commit := func() error {
		session.MarkMessage(msg, "")
		session.Commit()
		return nil
	}
	return h.p.Process(ctx, m, h.spec.Group, commit)
}

func (h *groupHandler) drainBuffered(ctx context.Context, session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	for {
		select {
		case msg, ok := <-claim.Messages():
			if !ok {
				return nil
			}
			if err := h.handle(ctx, session, msg); err != nil {
				return err
			}
		default:
			return nil
		}
	}
}
