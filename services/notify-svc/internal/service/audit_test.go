package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/testutil"
)

// TestAudit — N38 / L18–L20：六个 action 的 resource / result / 附加字段与
// 审计 user_id 语义（Kafka / 系统链路四类恒 "-"；ops_replay 取管理员；
// user_directory_fallback 取发起用户）。失败分支必须 Warn 级，不得以 Info 代替。
func TestAudit(t *testing.T) {
	ctx := context.Background()
	cause := errors.New("upstream exploded")

	t.Run("notify_deliver_success", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		auditDeliver(ctx, deliveryAudit{EventID: "ev-1", TargetUserID: "u-1", Type: "#4",
			Channel: channelInbox, Result: resultSuccess})
		e := single(t, obs, "notify_deliver")
		require.Equal(t, "audit", e.Message)
		require.Equal(t, zapcore.InfoLevel, e.Level)
		require.Equal(t, "-", e.ContextMap()["user_id"], "Kafka 链路无发起人")
		require.Equal(t, "notify:ev-1", e.ContextMap()["resource"])
		require.Equal(t, "success", e.ContextMap()["result"])
		require.Equal(t, "inbox", e.ContextMap()["channel"])
		require.Equal(t, "u-1", e.ContextMap()["target_user_id"])
		require.Equal(t, "#4", e.ContextMap()["type"])
	})

	t.Run("notify_deliver_failure_is_warn", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		auditDeliver(ctx, deliveryAudit{EventID: "ev-1", TargetUserID: "u-1", Type: "#17",
			Channel: channelEmail, Result: resultFailed, Cause: cause})
		e := single(t, obs, "notify_deliver")
		require.Equal(t, "audit_failure", e.Message)
		require.Equal(t, zapcore.WarnLevel, e.Level, "失败审计不得以 Info 级代替")
		require.Equal(t, "failed", e.ContextMap()["result"])
		require.Equal(t, "email", e.ContextMap()["channel"])
		require.Contains(t, e.ContextMap(), "error")
	})

	t.Run("email_attachment_failed", func(t *testing.T) {
		for _, result := range []string{ReasonURLExpired, ReasonDownloadFailed} {
			obs := testutil.ObserverLogger(t)
			auditAttachmentFailed(ctx, "ord-1", "ev-1", result, cause)
			e := single(t, obs, "email_attachment_failed")
			require.Equal(t, "audit_failure", e.Message)
			require.Equal(t, "-", e.ContextMap()["user_id"])
			require.Equal(t, "order:ord-1", e.ContextMap()["resource"])
			require.Equal(t, result, e.ContextMap()["result"])
			require.Equal(t, "ev-1", e.ContextMap()["event_id"])
		}
	})

	t.Run("email_attachment_failed_placeholder", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		auditAttachmentFailed(ctx, "", "ev-1", ReasonDownloadFailed, cause)
		e := single(t, obs, "email_attachment_failed")
		require.Equal(t, "-", e.ContextMap()["resource"], "无 order_id 取占位（L20 ②）")
	})

	t.Run("target_roles_resolve_failed", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		auditRolesResolveFailed(ctx, "src-1", "ev-1", cause)
		e := single(t, obs, "target_roles_resolve_failed")
		require.Equal(t, "-", e.ContextMap()["user_id"])
		require.Equal(t, "sourcing:src-1", e.ContextMap()["resource"])
		require.Equal(t, "failed", e.ContextMap()["result"])
		require.Equal(t, "ev-1", e.ContextMap()["event_id"])
	})

	t.Run("target_roles_resolve_failed_placeholder", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		auditRolesResolveFailed(ctx, "", "ev-1", cause)
		e := single(t, obs, "target_roles_resolve_failed")
		require.Equal(t, "-", e.ContextMap()["resource"])
		require.Equal(t, "ev-1", e.ContextMap()["event_id"])
	})

	t.Run("dead_letter", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		AuditDeadLetter(ctx, "dl-1")
		e := single(t, obs, "dead_letter")
		require.Equal(t, "audit_failure", e.Message)
		require.Equal(t, zapcore.WarnLevel, e.Level)
		require.Equal(t, "-", e.ContextMap()["user_id"])
		require.Equal(t, "dead_letter:dl-1", e.ContextMap()["resource"])
		require.Equal(t, "failed", e.ContextMap()["result"])
	})

	t.Run("ops_replay_actor", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		auditReplay(ctx, "admin-1", "dl-1")
		e := single(t, obs, "ops_replay")
		require.Equal(t, "audit", e.Message)
		require.Equal(t, "admin-1", e.ContextMap()["user_id"], "取操作的管理员")
		require.Equal(t, "dead_letter:dl-1", e.ContextMap()["resource"])
		require.Equal(t, "success", e.ContextMap()["result"])

		obs2 := testutil.ObserverLogger(t)
		auditReplayFailed(ctx, "admin-1", "dl-1", cause)
		e2 := single(t, obs2, "ops_replay")
		require.Equal(t, "audit_failure", e2.Message)
		require.Equal(t, "failed", e2.ContextMap()["result"])
		require.Equal(t, "admin-1", e2.ContextMap()["user_id"])
	})

	t.Run("user_directory_fallback_initiator", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		auditDirectoryFallback(ctx, "u-42", cause)
		e := single(t, obs, "user_directory_fallback")
		require.Equal(t, "audit_failure", e.Message)
		require.Equal(t, "u-42", e.ContextMap()["user_id"], "由用户发起 → 取该用户 UUID")
		require.Equal(t, "-", e.ContextMap()["resource"])
		require.Equal(t, "failed", e.ContextMap()["result"])
		require.Contains(t, e.ContextMap(), "error")
	})
}

// TestAudit_EmailMasking — GC46：邮箱等 PII 经 pkg/logger 自动脱敏（审计落 365 天索引）。
func TestAudit_EmailMasking(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	auditDeliver(context.Background(), deliveryAudit{EventID: "ev-1", TargetUserID: "alice@example.com",
		Type: "#17", Channel: channelEmail, Result: resultSuccess})
	e := single(t, obs, "notify_deliver")
	got, _ := e.ContextMap()["target_user_id"].(string)
	require.NotEqual(t, "alice@example.com", got, "邮箱不得原样入审计")
	require.Equal(t, logger.MaskEmail("alice@example.com"), got)
	require.Contains(t, got, "***")
}

// TestAudit_ExactlySixActions — L18：notify-svc 组恰 6 个 action，不多不少。
func TestAudit_ExactlySixActions(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	ctx := context.Background()
	cause := errors.New("x")
	auditDeliver(ctx, deliveryAudit{EventID: "e", TargetUserID: "u", Type: "#4",
		Channel: channelInbox, Result: resultSuccess})
	auditAttachmentFailed(ctx, "o", "e", ReasonURLExpired, cause)
	auditRolesResolveFailed(ctx, "s", "e", cause)
	AuditDeadLetter(ctx, "d")
	auditReplay(ctx, "a", "d")
	auditReplayFailed(ctx, "a", "d", cause)
	auditDirectoryFallback(ctx, "u", cause)

	got := map[string]bool{}
	for _, e := range obs.All() {
		if a, ok := e.ContextMap()["action"].(string); ok {
			got[a] = true
		}
	}
	require.Equal(t, map[string]bool{
		"notify_deliver": true, "email_attachment_failed": true,
		"target_roles_resolve_failed": true, "dead_letter": true,
		"ops_replay": true, "user_directory_fallback": true,
	}, got)
	require.Len(t, got, 6)
}

// TestAudit_ResultVocabulary — L19：result 只用已登记值。
func TestAudit_ResultVocabulary(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	ctx := context.Background()
	cause := errors.New("x")
	auditDeliver(ctx, deliveryAudit{EventID: "e", TargetUserID: "u", Type: "#4",
		Channel: channelInbox, Result: resultSuccess})
	auditDeliver(ctx, deliveryAudit{EventID: "e", TargetUserID: "u", Type: "#4",
		Channel: channelWS, Result: resultFailed, Cause: cause})
	auditAttachmentFailed(ctx, "o", "e", ReasonURLExpired, cause)
	auditAttachmentFailed(ctx, "o", "e", ReasonDownloadFailed, cause)
	AuditDeadLetter(ctx, "d")
	auditReplay(ctx, "a", "d")
	allowed := map[string]bool{"success": true, "failed": true, "url_expired": true, "download_failed": true}
	for _, e := range obs.All() {
		r, _ := e.ContextMap()["result"].(string)
		require.True(t, allowed[r], "未登记的 result 取值: %s", r)
	}
}

func single(t *testing.T, obs *observer.ObservedLogs, action string) observer.LoggedEntry {
	t.Helper()
	var found []observer.LoggedEntry
	for _, e := range obs.All() {
		if e.ContextMap()["action"] == action {
			found = append(found, e)
		}
	}
	require.Len(t, found, 1, "action %s 应恰一条", action)
	return found[0]
}
