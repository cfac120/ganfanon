package logger

import (
	"go.uber.org/zap"
)

// Audit logs an audit event at info level with user, action, resource, and result.
// The caller provides the *zap.Logger (typically from LFromContext) to avoid
// repeated trace-context extraction.
func Audit(l *zap.Logger, userID, action, resource, result string) {
	l.Info("audit",
		zap.String("user_id", userID),
		zap.String("action", action),
		zap.String("resource", resource),
		zap.String("result", result),
	)
}

// AuditFailure logs a failed audit event at warn level.
func AuditFailure(l *zap.Logger, userID, action, resource, result string) {
	l.Warn("audit_failure",
		zap.String("user_id", userID),
		zap.String("action", action),
		zap.String("resource", resource),
		zap.String("result", result),
	)
}

// AuditWithFields logs an audit event with additional structured fields.
func AuditWithFields(l *zap.Logger, userID, action, resource, result string, fields ...zap.Field) {
	baseFields := []zap.Field{
		zap.String("user_id", userID),
		zap.String("action", action),
		zap.String("resource", resource),
		zap.String("result", result),
	}
	baseFields = append(baseFields, fields...)
	l.Info("audit", baseFields...)
}
