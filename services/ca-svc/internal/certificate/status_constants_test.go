package certificate

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestStatusConstants 断言状态常量与 DDL ENUM 逐字一致（防与 000001 迁移漂移，CA7；
// MR103 守护，与合同模块 store_test.go 的 TestStatusConstants 同范式）。
// certificates.status 值域见 migrations/000001_create_certificates.up.sql。
func TestStatusConstants(t *testing.T) {
	assert.Equal(t, "active", statusActive)
	assert.Equal(t, "revoked", statusRevoked)
}
