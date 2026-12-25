package consumer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/IBM/sarama"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/codes"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/store"
)

// OB7 消费侧口径：5 次尝试、退避 1s→30s 含 0–20% 抖动（先抖动后 clamp）。
const (
	maxAttempts   = 5
	backoffBase   = time.Second
	backoffMax    = 30 * time.Second
	backoffJitter = 0.2
)

// Handler 是业务处理入口（service.Service 结构化满足）。
type Handler interface {
	HandleEvent(ctx context.Context, ev service.Event) (bool, error)
}

// Message 是消费到的一条消息（Headers 已去引用并滤 nil，与 pkg 签名一致）。
type Message struct {
	Topic   string
	Value   []byte
	Headers []sarama.RecordHeader
}

// Processor 实现 OB7 的 MongoDB 等效闭环。
type Processor struct {
	st     store.Store
	h      Handler
	cm     *outbox.ConsumerMetrics
	events map[string]map[string]bool
	sleep  func(context.Context, time.Duration) bool
	now    func() time.Time
	rand   func() float64
}

// Option 注入时钟 / 退避 / 事件集（可测性）。
type Option func(*Processor)

// WithSleep 注入可取消的退避等待；返回 false 表示等待被 ctx 中断。
func WithSleep(fn func(context.Context, time.Duration) bool) Option {
	return func(p *Processor) { p.sleep = fn }
}

// WithNow 注入时钟（死信 created_at）。
func WithNow(fn func() time.Time) Option { return func(p *Processor) { p.now = fn } }

// WithRand 注入抖动源（测试固定值以断言退避）。
func WithRand(fn func() float64) Option { return func(p *Processor) { p.rand = fn } }

// WithGroupEvents 注入 group → 事件集；未注入时只按 service 路由表判定。
func WithGroupEvents(m map[string]map[string]bool) Option {
	return func(p *Processor) { p.events = m }
}

// NewProcessor 构造消费闭环。
func NewProcessor(st store.Store, h Handler, cm *outbox.ConsumerMetrics, opts ...Option) *Processor {
	p := &Processor{
		st: st, h: h, cm: cm,
		sleep: sleepCtx, now: time.Now, rand: defaultRand,
	}
	for _, o := range opts {
		o(p)
	}
	return p
}

func defaultRand() float64 { return rand.Float64() }

// Process 是单条消息的闭环，顺序固定（GC16 / OB7）：
// 恢复链路 → 头 event_type 缺失 WARN+commit → 非本组事件 commit →
// event_id 缺失 WARN+commit → consumer span（仅有有效父时）→ IsProcessed 命中 commit →
// handler 重试 5 次 → 成功 MarkProcessed+commit；耗尽 InsertDeadLetter → 指标 → 审计 → commit。
// **终态落盘后才 commit offset**；死信落盘自身失败 → 返回 error 且不 commit（重投后再落）。
func (p *Processor) Process(ctx context.Context, m Message, group string, commit func() error) (retErr error) {
	ctx = outbox.ContextFromTraceHeaders(ctx, m.Headers)
	traceDoc := traceDocument(ctx)

	eventType := headerValue(m.Headers, "event_type")
	if eventType == "" {
		logger.LFromContext(ctx).Warn("consumer: missing event_type header, commit and drop",
			zap.String("topic", m.Topic), zap.String("consumer_group", group))
		return commit()
	}
	if !p.handles(group, eventType) {
		return commit()
	}
	eventID, ok := extractEventID(ctx, m.Value)
	if !ok {
		return commit()
	}
	ctx, span := outbox.StartConsumerSpan(ctx, m.Topic, group, eventType)
	defer func() {
		if retErr != nil {
			span.SetStatus(codes.Error, "consumer processing failed")
		}
		span.End()
	}()

	processed, err := p.st.IsProcessed(ctx, eventID)
	if err != nil {
		return fmt.Errorf("consumer: is processed: %w", err)
	}
	if processed {
		return commit()
	}

	ev := service.Event{
		ID: eventID, Type: eventType, Topic: m.Topic, Group: group,
		Payload: m.Value, Replay: false, // 首次消费恒 false（N20 分流判据）
	}
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		_, lastErr = p.h.HandleEvent(ctx, ev)
		if lastErr == nil {
			if _, err := p.st.MarkProcessed(ctx, eventID, eventType); err != nil {
				return fmt.Errorf("consumer: mark processed: %w", err)
			}
			return commit()
		}
		logger.LFromContext(ctx).Warn("consumer: handler failed, will retry",
			zap.String("event_id", eventID), zap.String("event_type", eventType),
			zap.String("consumer_group", group), zap.String("topic", m.Topic),
			zap.Int("attempt", attempt),
			// 应用日志不经审计 core 的自动脱敏，而 SMTP 应答会回显收件人地址（PII）：
			// 落日志前显式脱敏（GC46）。死信行的 error_message 仍存原文供运维排障。
			zap.String("error", logger.MaskEmail(lastErr.Error())))
		if attempt < maxAttempts && !p.sleep(ctx, backoff(attempt, p.rand)) {
			return fmt.Errorf("consumer: retry interrupted: %w", ctx.Err())
		}
	}

	span.SetStatus(codes.Error, "consumer retry exhausted")
	msg := lastErr.Error()
	dl := &model.DeadLetter{
		ID: uuid.NewString(), EventID: eventID, EventType: eventType,
		Topic: m.Topic, ConsumerGroup: group,
		Payload:      jsonDocument(m.Value),
		ErrorMessage: &msg,
		TraceContext: traceDoc,
		RetryCount:   maxAttempts, CreatedAt: p.now().UTC().Truncate(time.Millisecond),
	}
	if _, err := p.st.InsertDeadLetter(ctx, dl); err != nil {
		// 终态未落盘：不 commit，让该分区重投后再落死信。
		return fmt.Errorf("consumer: insert dead letter: %w", err)
	}
	p.cm.KafkaDLQTotal.WithLabelValues(group, m.Topic).Inc()
	service.AuditDeadLetter(ctx, dl.ID)
	return commit()
}

// handles 判事件是否属本组；未注入事件集时退回「在路由表内即处理」。
func (p *Processor) handles(group, eventType string) bool {
	if p.events == nil {
		return true
	}
	return p.events[group][eventType]
}

// backoff 计算第 attempt 次重试的退避：1s×2^(attempt-1) × (1 + rand[0,0.2])，
// **先抖动后 clamp** 到 30s（镜像 pkg/outbox.computeNextDelay 的 min(delay+jitter, max)）。
func backoff(attempt int, randFn func() float64) time.Duration {
	base := backoffBase << (attempt - 1)
	jittered := time.Duration(float64(base) * (1 + backoffJitter*randFn()))
	return min(jittered, backoffMax)
}

// extractEventID 从 payload 顶层取 event_id（§2.2）。缺 / 坏到无法取得 → false
// （WARN+commit 丢弃，不写死信——死信行 event_id 非空且是唯一索引键）。
// **不携 payload 原文**：#16 载荷含 bl_download_url（N19）。
func extractEventID(ctx context.Context, value []byte) (string, bool) {
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(value, &meta); err != nil {
		logger.LFromContext(ctx).Warn("consumer: undecodable payload, commit and drop",
			zap.String("error_kind", "json_parse"))
		return "", false
	}
	var eventID string
	if raw, ok := meta["event_id"]; ok {
		_ = json.Unmarshal(raw, &eventID)
	}
	if eventID == "" {
		logger.LFromContext(ctx).Warn("consumer: missing event_id, commit and drop")
		return "", false
	}
	return eventID, true
}

// jsonDocument 把事件 JSON 落为 BSON 子文档（OR20 ④「payload JSON」的 MongoDB 等效形态）。
// UseNumber 保留整数的原始精度（驱动把 json.Number 按内容落 int32 / int64 / double）。
// value 已由 extractEventID 判定为合法 JSON；解码失败落 nil。
func jsonDocument(value []byte) any {
	var v any
	if err := decodeJSONValue(value, &v); err != nil {
		return nil
	}
	return v
}

// traceDocument 取 ctx 的 W3C 链路上下文，落为与 pkg/outbox trace_context 同款的 JSON 子文档；
// 消息无 traceparent 头（或不可解析）时为 nil（NULL）。
func traceDocument(ctx context.Context) any {
	raw := outbox.TraceContextFromCtx(ctx)
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := decodeJSONValue(raw, &v); err != nil {
		return nil
	}
	return v
}

func decodeJSONValue(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(v)
}

func headerValue(headers []sarama.RecordHeader, key string) string {
	for _, h := range headers {
		if string(h.Key) == key {
			return string(h.Value)
		}
	}
	return ""
}

// derefHeaders 把 sarama 原生指针切片去引用并滤 nil（pkg 入参为值切片）。
func derefHeaders(headers []*sarama.RecordHeader) []sarama.RecordHeader {
	out := make([]sarama.RecordHeader, 0, len(headers))
	for _, h := range headers {
		if h != nil {
			out = append(out, *h)
		}
	}
	return out
}
