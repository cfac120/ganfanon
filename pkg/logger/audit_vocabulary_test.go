package logger_test

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
)

// TestAuditVocabulary 锁定审计字段的固定取值：它们同时是 logs-audit-* 的查询口径，不得漂移。
func TestAuditVocabulary(t *testing.T) {
	assert.Equal(t, "-", logger.AuditResourceNone)
	assert.Equal(t, "-", logger.AuditUserAnonymous)
	assert.Equal(t, "success", logger.ResultSuccess)
	assert.Equal(t, "failed", logger.ResultFailed)
	assert.Equal(t, "rejected", logger.ResultRejected)
}
