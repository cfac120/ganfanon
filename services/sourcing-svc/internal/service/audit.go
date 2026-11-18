package service

import (
	"context"

	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
)

// S19 七类审计 action（L18 / L19 登记值；无「寻源发布」与「竞价审批」审计项——
// 无手动发布端点、无审批环节）。
const (
	auditActionCreateSourcing = "create_sourcing"
	auditActionSubmitBid      = "submit_bid"
	auditActionUpdateBid      = "update_bid"
	auditActionCloseBidding   = "close_bidding"
	auditActionSelectSupplier = "select_supplier"
	auditActionCancelSourcing = "cancel_sourcing"
	auditActionOpsReplay      = "ops_replay"
)

// auditSystemUser Kafka 消费 / 定时任务等系统动作的 user_id（REST 用认证用户 UUID）。
const auditSystemUser = "-"

// sourcingResource / deadLetterResource L20 ① 登记的资源取值：
// 六类业务动作 = sourcing:{sourcing_id}；ops_replay = dead_letter:{id}。
func sourcingResource(id string) string   { return "sourcing:" + id }
func deadLetterResource(id string) string { return "dead_letter:" + id }

type auditRecord struct {
	userID, action, resource, result string
	extra                            []zap.Field
}

// AuditBuffer 暂存 OB7 handler 的成功审计，仅在业务事务与 processed/offset 提交后落盘。
// 每次消费尝试前 Reset，避免失败尝试的审计泄漏到后续成功尝试。
type AuditBuffer struct{ records []auditRecord }

type auditBufferKey struct{}

// WithAuditBuffer 为消费或消费死信重放建立提交后审计缓冲区。
func WithAuditBuffer(ctx context.Context) (context.Context, *AuditBuffer) {
	buffer := &AuditBuffer{}
	return context.WithValue(ctx, auditBufferKey{}, buffer), buffer
}

// Reset 丢弃上一次业务尝试暂存的审计。
func (b *AuditBuffer) Reset() { b.records = nil }

// Flush 在提交完成后按原顺序写审计并清空缓冲区。
func (b *AuditBuffer) Flush(ctx context.Context) {
	for _, record := range b.records {
		writeAudit(ctx, record)
	}
	b.Reset()
}

func writeAudit(ctx context.Context, record auditRecord) {
	l := logger.LFromContext(ctx)
	if len(record.extra) == 0 {
		logger.Audit(l, record.userID, record.action, record.resource, record.result)
		return
	}
	logger.AuditWithFields(l, record.userID, record.action, record.resource, record.result, record.extra...)
}

// auditSourcing 六类寻源动作的统一成功审计（Info 级，经 logger.Audit / AuditWithFields）。
func auditSourcing(ctx context.Context, userID, action, resource, result string, extra ...zap.Field) {
	if buffer, ok := ctx.Value(auditBufferKey{}).(*AuditBuffer); ok && buffer != nil {
		buffer.records = append(buffer.records, auditRecord{userID: userID, action: action, resource: resource, result: result, extra: extra})
		return
	}
	writeAudit(ctx, auditRecord{userID: userID, action: action, resource: resource, result: result, extra: extra})
}

// auditSourcingFailure 失败审计（Warn 级 audit_failure，不得以 Info 级代替）。
func auditSourcingFailure(ctx context.Context, userID, action, resource string, extra ...zap.Field) {
	l := logger.LFromContext(ctx)
	if len(extra) == 0 {
		logger.AuditFailure(l, userID, action, resource, "failed")
		return
	}
	logger.AuditFailureWithFields(l, userID, action, resource, "failed", extra...)
}
