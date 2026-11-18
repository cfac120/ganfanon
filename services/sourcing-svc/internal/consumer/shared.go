package consumer

import (
	"context"
	"encoding/json"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"go.uber.org/zap"
)

// extractEventID 从 payload 顶层取 event_id（§2.2：event_id = Outbox 行 id 或直接发布方 UUID）。
// 缺 / 坏到无法取得 event_id → false（调用方按 OB7 WARN+Commit 丢弃，不写死信——
// consumer_dead_letter.event_id NOT NULL 对无 ID 事件无承载面）。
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

// headerValue 取消息头（缺省空串）。
func headerValue(headers []*sarama.RecordHeader, key string) string {
	for _, h := range headers {
		if h != nil && string(h.Key) == key {
			return string(h.Value)
		}
	}
	return ""
}

// derefHeaders []*RecordHeader → []RecordHeader（ContextFromTraceHeaders 的入参口径）。
func derefHeaders(headers []*sarama.RecordHeader) []sarama.RecordHeader {
	out := make([]sarama.RecordHeader, 0, len(headers))
	for _, h := range headers {
		if h != nil {
			out = append(out, *h)
		}
	}
	return out
}

// processedEventsRetention OB9：processed_events 保留 7 天后删除（与 Kafka topic 保留期对齐）。
const processedEventsRetention = 7 * 24 * time.Hour

// cleanupProcessedEvents 删除 7 天前的 processed_events（pe 为真实类型时可用，测试假实现为空操作）。
func cleanupProcessedEvents(ctx context.Context, pe processRunner) {
	if real, ok := pe.(*outbox.ProcessedEvents); ok {
		if _, err := real.CleanupProcessedEvents(ctx, processedEventsRetention); err != nil {
			logger.LFromContext(ctx).Warn("consumer: cleanup processed events failed", zap.Error(err))
		}
	}
}

// runCleanupLoop OB9 周期清理（幂等、无需 leader 选举），阻塞至 ctx 取消。
func runCleanupLoop(ctx context.Context, pe processRunner) {
	tick := time.NewTicker(cleanupInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			cleanupProcessedEvents(ctx, pe)
		}
	}
}
