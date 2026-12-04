package proxy

import (
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/gin-gonic/gin"
)

// HealthPath / ReadyPath 是 §9.6 登记的两个探针路径：实际 handler 只注册在 admin 端口，
// 业务端口上一律 404（GW17）。路由表、业务链与 admin 路由共用这两个常量。
const (
	HealthPath = "/health"
	ReadyPath  = "/ready"
)

// NewAdminRouter 构造独立 admin 监听器（ADMIN_PORT，当前 9080）的路由。
//
// 只注册两个探针（GW4 / GW17 / GC1）：
//   - GET /health → health.HealthHandler()（H1 恒 200）
//   - GET /ready  → health.ReadyHandler()（**空调用，不传任何 checker**）
//
// gateway 的自有依赖（Redis 吊销检查、ES 只读查询）均为可降级项且无自有 DB，
// 按 §3.4 H 表 gateway 行「可降级依赖不进 readiness」不传 checker；
// 限流为进程内令牌桶、不依赖 Redis。readiness 仅经 ReadyGate 的关停门闸非 200。
//
// 不注册 metrics、SSR、反代或任何业务路由。
func NewAdminRouter() *gin.Engine {
	r := gin.New()
	r.GET(HealthPath, health.HealthHandler())
	r.GET(ReadyPath, health.ReadyHandler())
	return r
}
