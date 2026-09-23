package jwtx_test

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// allRoles 为 U7 固定的 6 角色全集（跨服务共享词汇的单一事实源）。
var allRoles = []string{
	jwtx.RoleCustomer,
	jwtx.RoleSales,
	jwtx.RoleInspector,
	jwtx.RoleAdmin,
	jwtx.RoleSeniorAdmin,
	jwtx.RoleSupplier,
}

// TestValidRole 全量覆盖 6 角色白名单，并断言白名单外一律被拒——含 U7 明确
// 不存在的 `order_tracker`（跟单员）与大小写 / 空白变体。
func TestValidRole(t *testing.T) {
	for _, role := range allRoles {
		assert.True(t, jwtx.ValidRole(role), "role=%s 应在白名单内", role)
	}

	for _, role := range []string{
		"", " ", "order_tracker", "Customer", "ADMIN", "senior-admin",
		"customer ", "superadmin", "sales,admin",
	} {
		assert.False(t, jwtx.ValidRole(role), "role=%q 必须被拒", role)
	}
}

// TestRoleConstants 锁 6 角色常量互不相同且为员工/客户端 4+2 划分
// （U7：内部员工 4 个 sales / inspector / admin / senior_admin）。
func TestRoleConstants(t *testing.T) {
	require.Len(t, allRoles, 6)
	seen := make(map[string]struct{}, len(allRoles))
	for _, role := range allRoles {
		_, dup := seen[role]
		assert.False(t, dup, "角色常量不得重值：%q", role)
		seen[role] = struct{}{}
	}

	staff := []string{jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin}
	require.Len(t, staff, 4)
	for _, role := range staff {
		assert.True(t, jwtx.ValidRole(role), "员工角色 %s 必须在白名单内", role)
	}
	assert.NotContains(t, staff, jwtx.RoleSupplier, "供应商不属于内部员工角色")
	assert.NotContains(t, staff, jwtx.RoleCustomer, "客户不属于内部员工角色")
}
