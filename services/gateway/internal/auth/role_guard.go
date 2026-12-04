package auth

import (
	"net/http"

	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
)

// 私有门禁标记：只在本包内读写，供 internal/router 的完整导航适配器区分「本层 M5 拒绝」与
// 「下游/业务 handler 的 403」。绝不复用 middleware.CtxKeyRole 等身份键。
const (
	roleGatePassedKey   = "gateway_role_gate_passed"
	roleGateRejectedKey = "gateway_role_gate_rejected"
)

// AuditRoles 装配角色门禁，返回必须**紧邻注册**的一对中间件：
//
//	router.GET(path, deps.Required, gate, markPassed, handler)
//
// gate 包装 M5 middleware.RequireRole（admin→senior_admin 包含关系复用 M5，不另写角色表），
// 对本层 403 写一次 auth_failed/rejected 审计并置私有拒绝标记；markPassed 只在 gate 放行后
// 执行（gate 拒绝即 abort，后续 handler 不再运行），置私有通过标记。
//
// 通过标记是判定「本层已放行」的唯一依据：M5 放行后会 c.Next() 跑完整条链，
// 下游的 403 在 gate 返回时同样可见，只有本标记能把两者分开。
//
// 挂载范围限 §9.6 页面行、页面表 GET 路径与 gateway 自有端点（GW16①）；
// 其余反代业务路由的角色不符由下游判定并审计，gateway 不越俎代庖。
func AuditRoles(roles ...string) (gate, markPassed gin.HandlerFunc) {
	local := middleware.RequireRole(roles...)
	gate = func(c *gin.Context) {
		local(c)
		if roleGatePassed(c) {
			return
		}
		if c.IsAborted() && c.Writer.Status() == http.StatusForbidden {
			c.Set(roleGateRejectedKey, true)
			auditLocalRejection(c, http.StatusForbidden)
		}
	}
	markPassed = func(c *gin.Context) {
		c.Set(roleGatePassedKey, true)
	}
	return gate, markPassed
}

// RoleRejected 报告本层 M5 是否拒绝了该请求。下游反代或业务 handler 的 403 一律 false，
// 供 internal/router 的完整导航适配器只把本层拒绝转成 403 HTML 错误页。
func RoleRejected(c *gin.Context) bool {
	v, _ := c.Get(roleGateRejectedKey)
	rejected, _ := v.(bool)
	return rejected
}

func roleGatePassed(c *gin.Context) bool {
	v, _ := c.Get(roleGatePassedKey)
	passed, _ := v.(bool)
	return passed
}
