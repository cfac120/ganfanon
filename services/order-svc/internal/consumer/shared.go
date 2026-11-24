// Package consumer 承载 order-svc 的两个 Kafka 消费组（GC19 独立位点）：
// order-svc-sourcing ← sourcing-events（EV1 / EV2）与 order-svc-payment ←
// payment-events（PAY13）。幂等 / 死信 / 手动 commit 复用 pkg/outbox（OB7 / GC16）；
// 两组与 service 共用同一个 ProcessedEvents 实例（组件⑨装配单例）。
package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/order-svc/internal/client"
	"go.uber.org/zap"
)

// extractEventID 从 payload 顶层取 event_id（§2.2）。缺 / 坏到无法取得 →
// false（OB7 WARN+Commit 丢弃，不写死信——consumer_dead_letter.event_id NOT NULL）。
func extractEventID(ctx context.Context, value []byte) (string, bool) {
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(value, &meta); err != nil {
		logger.LFromContext(ctx).Warn("consumer: undecodable payload, commit and drop", zap.Error(err))
		return "", false
	}
	eventID := ""
	if raw, ok := meta["event_id"]; ok {
		_ = json.Unmarshal(raw, &eventID)
	}
	if eventID == "" {
		logger.LFromContext(ctx).Warn("consumer: missing event_id, commit and drop")
		return "", false
	}
	return eventID, true
}

func headerValue(headers []*sarama.RecordHeader, key string) string {
	for _, h := range headers {
		if h != nil && string(h.Key) == key {
			return string(h.Value)
		}
	}
	return ""
}

func derefHeaders(headers []*sarama.RecordHeader) []sarama.RecordHeader {
	out := make([]sarama.RecordHeader, 0, len(headers))
	for _, h := range headers {
		if h != nil {
			out = append(out, *h)
		}
	}
	return out
}

// processRunner OB7 消费闭环端口（*outbox.ProcessedEvents.Process 满足）。
type processRunner interface {
	Process(ctx context.Context, p outbox.ProcessParams) error
}

// CleanupWorker processed_events 清理的单实例生命周期组件，由 composition root 装配。
type CleanupWorker struct {
	pe *outbox.ProcessedEvents
}

func NewCleanupWorker(pe *outbox.ProcessedEvents) *CleanupWorker {
	return &CleanupWorker{pe: pe}
}

// Start 启动清理循环并返回可等待 goroutine 退出的停止函数。
func (w *CleanupWorker) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runCleanupLoop(ctx, w.pe)
	}()
	return func() {
		cancel()
		<-done
	}
}

const processedEventsRetention = 7 * 24 * time.Hour
const cleanupInterval = time.Hour

// runCleanupLoop OB9 每小时清理 7 天前 processed_events（幂等、无需 leader）。
func runCleanupLoop(ctx context.Context, pe *outbox.ProcessedEvents) {
	tick := time.NewTicker(cleanupInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if _, err := pe.CleanupProcessedEvents(ctx, processedEventsRetention); err != nil {
				logger.LFromContext(ctx).Warn("consumer: cleanup processed events failed", zap.Error(err))
			}
		}
	}
}

// groupHandler 实现 sarama.ConsumerGroupHandler（双 consumer 共用；
// GC53 ③ 取消后仍处理已拉取缓冲消息，DB 与 offset 不继承已取消 ctx）。
// lastErr 记住结束会话的 handler 错误：sarama 不把 ConsumeClaim 的返回值回传给
// Consume（只打印到默认 Logger），会话循环须经它才知道上一轮为何结束。
type groupHandler struct {
	handle  func(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error
	errMu   sync.Mutex
	lastErr error
}

func (h *groupHandler) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (h *groupHandler) Cleanup(sarama.ConsumerGroupSession) error { return nil }

func (h *groupHandler) ConsumeClaim(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	err := h.consume(session, claim)
	if err != nil {
		h.errMu.Lock()
		h.lastErr = err
		h.errMu.Unlock()
	}
	return err
}

// takeErr 取走并清空上一轮会话的 handler 错误（没有则 nil）。
func (h *groupHandler) takeErr() error {
	h.errMu.Lock()
	defer h.errMu.Unlock()
	err := h.lastErr
	h.lastErr = nil
	return err
}

func (h *groupHandler) consume(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	ctx := session.Context()
	for {
		select {
		case msg, ok := <-claim.Messages():
			if !ok {
				return nil
			}
			if err := h.handle(context.WithoutCancel(ctx), session, msg); err != nil {
				return err
			}
		case <-ctx.Done():
			return h.drainBuffered(context.WithoutCancel(ctx), session, claim)
		}
	}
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

// 会话失败重入退避（参数沿用 OB7：1s 起指数翻倍、上限 30s、0~20% 抖动后 clamp）。
const (
	sessionRetryBaseDelay = time.Second
	sessionRetryMaxDelay  = 30 * time.Second
)

// sessionBackoff 连续第 failures 次会话失败后的等待时长。
func sessionBackoff(failures int) time.Duration {
	base := sessionRetryBaseDelay << min(failures-1, 5) // 1s<<5 已超上限，更大的位移无意义
	if base > sessionRetryMaxDelay {
		base = sessionRetryMaxDelay
	}
	jitter := time.Duration(rand.Int64N(int64(base) / 5))
	return min(base+jitter, sessionRetryMaxDelay)
}

// consumeLoop 两个消费组共用的会话循环。会话正常结束（rebalance / ctx 取消 / 消费组
// 已关闭）立即重入或返回；其余失败——元数据刷新 / 加入组失败，或 handler 报错经
// ConsumeClaim 结束会话——记 WARN 并按 sessionBackoff 退避后重入，不退出进程：
// Kafka 故障不摘 Pod（探针口径），REST 面不随消费组会话中断下线；错误也不得只
// 留在 sarama 的 stderr 默认 Logger。
func consumeLoop(ctx context.Context, group sarama.ConsumerGroup, topic, groupID string, handler *groupHandler) error {
	failures := 0
	for {
		err := group.Consume(ctx, []string{topic}, handler)
		if ctx.Err() != nil {
			return nil // 关停竞态下的会话错误不作为失败
		}
		if err == nil {
			err = handler.takeErr()
		}
		if errors.Is(err, sarama.ErrClosedConsumerGroup) {
			return nil
		}
		if err == nil {
			failures = 0
			continue
		}
		failures++
		delay := sessionBackoff(failures)
		logger.LFromContext(ctx).Warn("consumer: session failed, retrying", zap.String("group", groupID),
			zap.String("topic", topic), zap.Int("failures", failures), zap.Duration("backoff", delay), zap.Error(err))
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// payloadOrderID 从 payload 取 order_id（审计资源串用）。
func payloadOrderID(value []byte) string {
	var meta struct {
		OrderID string `json:"order_id"`
	}
	_ = json.Unmarshal(value, &meta)
	return meta.OrderID
}

// auditOutcome EV10 / L18：Process 成功提交 → event_consumed；handler 跑过但未
// 提交（重试耗尽落死信）→ dead_letter（Warn）；纯幂等重放（handler 未跑）不重复审计。
func auditOutcome(ctx context.Context, eventType, orderID string, handlerRan, committed bool) {
	if !handlerRan {
		return
	}
	res := "order:" + orderID
	if committed {
		logger.Audit(logger.LFromContext(ctx), "-", "event_consumed", res, "success")
	} else {
		logger.AuditFailure(logger.LFromContext(ctx), "-", "dead_letter", res, "failed")
	}
}

func auditProcessError(ctx context.Context, value []byte, err error) {
	client.AuditFallback(ctx, err, "-", "event_consumed", "order:"+payloadOrderID(value), "failed")
}

// newGroupConfig OB10 / GC44：V4_2_0_0、OffsetOldest、手动 commit。
func newGroupConfig() *sarama.Config {
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Consumer.Offsets.AutoCommit.Enable = false
	cfg.Consumer.Offsets.Initial = sarama.OffsetOldest
	return cfg
}
