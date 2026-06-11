package logger

import (
	"context"

	"go.uber.org/zap"
)

// Must invoke the L() after New()/MustNew()/NewFromEnv()
func Audit(ctx context.Context, userID, action, resource, result string) {
	l := LFromContext(ctx)
	l.Info("audit",
		zap.String("user_id", userID),
		zap.String("action", action),
		zap.String("resource", resource),
		zap.String("result", result),
	)
}

func AuditFailure(ctx context.Context, userID, action, resource, result string) {
	l := LFromContext(ctx)
	l.Warn("audit_failure",
		zap.String("user_id", userID),
		zap.String("action", action),
		zap.String("resource", resource),
		zap.String("result", result),
	)
}

func AuditWithFields(ctx context.Context, userID, action, resource, result string, fields ...zap.Field) {
	l := LFromContext(ctx)
	baseFields := []zap.Field{
		zap.String("user_id", userID),
		zap.String("action", action),
		zap.String("resource", resource),
		zap.String("result", result),
	}
	baseFields = append(baseFields, fields...)
	l.Info("audit", baseFields...)
}
