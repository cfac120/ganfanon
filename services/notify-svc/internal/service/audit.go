package service

import (
	"context"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/logger"
)

// 审计 action（L18 notify-svc 组恰 6 个，不多不少）与 result 取值（L19）。
// 审计 user_id 的语义是**发起人**：Kafka / 系统链路四类恒 "-"（L26 第三情形），
// 目标用户只走附加字段 target_user_id；ops_replay 取操作的管理员；
// user_directory_fallback 两处均由用户发起、取该用户 UUID。
const (
	actionNotifyDeliver       = "notify_deliver"
	actionEmailAttachmentFail = "email_attachment_failed"
	actionTargetRolesFail     = "target_roles_resolve_failed"
	actionDeadLetter          = "dead_letter"
	actionOpsReplay           = "ops_replay"
	actionDirectoryFallback   = "user_directory_fallback"

	resultSuccess     = "success"
	resultFailed      = "failed"
	auditUserSystem   = "-"
	auditResourceNone = "-"
	channelInbox      = "inbox"
	channelWS         = "ws"
	channelEmail      = "email"

	deadLetterResourcePrefix = "dead_letter:"
)

// deliveryAudit 是一次投递结果审计的具名字段：resource=notify:{EventID}（L20 type=notify），
// 附加 Channel / TargetUserID / Type。
type deliveryAudit struct {
	EventID     string
	TargetUserID string
	Type        string
	Channel     string
	Result      string
	Cause       error
}

// auditDeliver 落通知投递结果（N38：inbox / WS / 邮件各通道）。
func auditDeliver(ctx context.Context, a deliveryAudit) {
	l := logger.LFromContext(ctx)
	fields := []zap.Field{
		zap.String("channel", a.Channel),
		zap.String("target_user_id", a.TargetUserID),
		zap.String("type", a.Type),
	}
	resource := "notify:" + a.EventID
	if a.Result == resultSuccess && a.Cause == nil {
		logger.AuditWithFields(l, auditUserSystem, actionNotifyDeliver, resource, a.Result, fields...)
		return
	}
	if a.Cause != nil {
		fields = append(fields, zap.Error(a.Cause))
	}
	logger.AuditFailureWithFields(l, auditUserSystem, actionNotifyDeliver, resource, a.Result, fields...)
}

// auditAttachmentFailed 落 #16 附件失败（N20）：resource=order:{order_id} + 附加 event_id，
// result ∈ url_expired / download_failed。**cause 不得含 bl_download_url**
// （组件③ 已在错误文本中剥离 URL）。
func auditAttachmentFailed(ctx context.Context, orderID, eventID, result string, cause error) {
	resource := auditResourceNone
	if orderID != "" {
		resource = "order:" + orderID
	}
	fields := []zap.Field{zap.String("event_id", eventID)}
	if cause != nil {
		fields = append(fields, zap.Error(cause))
	}
	logger.AuditFailureWithFields(logger.LFromContext(ctx), auditUserSystem,
		actionEmailAttachmentFail, resource, result, fields...)
}

// auditRolesResolveFailed 落 #22 角色解析失败（N21 / N38）：
// resource=sourcing:{sourcing_id}，载荷不可解析时取占位 "-" 并附 event_id（L20 ②）。
func auditRolesResolveFailed(ctx context.Context, sourcingID, eventID string, cause error) {
	resource := auditResourceNone
	if sourcingID != "" {
		resource = "sourcing:" + sourcingID
	}
	fields := []zap.Field{zap.String("event_id", eventID)}
	if cause != nil {
		fields = append(fields, zap.Error(cause))
	}
	logger.AuditFailureWithFields(logger.LFromContext(ctx), auditUserSystem,
		actionTargetRolesFail, resource, resultFailed, fields...)
}

// AuditDeadLetter 落消费死信（N37 / OB7）：resource=dead_letter:{id}，AuditFailure。
// 导出供 internal/consumer 调用（跨包唯一调用点在消费端），保持字段契约单一实现。
func AuditDeadLetter(ctx context.Context, id string) {
	logger.AuditFailure(logger.LFromContext(ctx), auditUserSystem,
		actionDeadLetter, deadLetterResourcePrefix+id, resultFailed)
}

// auditReplay 落人工重放成功（OR20 ④）：user_id 取操作的管理员。
func auditReplay(ctx context.Context, actor, id string) {
	logger.Audit(logger.LFromContext(ctx), actor, actionOpsReplay, deadLetterResourcePrefix+id, resultSuccess)
}

// auditReplayFailed 落人工重放失败：死信行保留、不返 replayed=true。
func auditReplayFailed(ctx context.Context, actor, id string, cause error) {
	logger.AuditFailureWithFields(logger.LFromContext(ctx), actor,
		actionOpsReplay, deadLetterResourcePrefix+id, resultFailed, zap.Error(cause))
}

// auditDirectoryFallback 落 gRPC 出站兜底审计（E11 / N38）：握手 GetUser 与
// 会话列表 ListUsersByIDs 两处无专属业务动作 → resource 取占位 "-"，user_id 取发起用户。
func auditDirectoryFallback(ctx context.Context, userID string, err error) {
	logger.AuditFailureWithFields(logger.LFromContext(ctx), userID,
		actionDirectoryFallback, auditResourceNone, resultFailed, zap.Error(err))
}
