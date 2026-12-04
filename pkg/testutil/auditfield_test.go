package testutil_test

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// TestAuditField 锁定取值口径：字符串原样、整数转十进制、其余类型与缺失字段均为空串。
func TestAuditField(t *testing.T) {
	e := observer.LoggedEntry{Context: []zapcore.Field{
		zap.String("result", "rejected"), zap.Int("http_status", 403), zap.Int64("count", 7),
		zap.Bool("ok", true), zap.String("audit_id", "id-1"),
	}}
	assert.Equal(t, "rejected", testutil.AuditField(e, "result"))
	assert.Equal(t, "403", testutil.AuditField(e, "http_status"))
	assert.Equal(t, "7", testutil.AuditField(e, "count"))
	assert.Equal(t, "id-1", testutil.AuditField(e, "audit_id"))
	assert.Equal(t, "", testutil.AuditField(e, "ok"), "非字符串 / 整数字段返回空串")
	assert.Equal(t, "", testutil.AuditField(e, "missing"))
	assert.Equal(t, "", testutil.AuditField(observer.LoggedEntry{}, "result"))
}
