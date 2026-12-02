package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
)

// PollingPaths 是 GW3c / FE4 登记的两个 30–60s 轮询端点（方法恒 GET）。
// 它们以独立 Gin Group 挂载、豁免角色限流，IP 限流与认证照常。
var PollingPaths = [2]string{
	"/api/v1/notifications/unread-count",
	"/api/v1/conversations/unread-count",
}

// NewPair 构造两个**互相独立**的 M3 实例：ipOnly 只带 IP 维度，roleOnly 只带角色维度。
//
// 两个实例都必须传服务根 ctx：各自的清理 goroutine 在构造时即启动，cmd 在 HTTP 排空
// 之后 cancel 根 ctx 收敛它们（GW3 ②③）。ctx 构造前已取消时清理 goroutine 启动即退出，
// 但限流本身照常生效。
//
// roleOnly 显式传 WithIPLimit(0, 0)：M3 未配置 IP 时会落到固定默认 10/20
// （GW3d），不显式禁用就会让第二个实例偷偷把全站有效 IP 配额钉回 10，
// 使 RATELIMIT_IP_RPS > 10 的配置失效。GW3 ⑤ 的实质口径是「IP 桶只在第一个实例」，
// 禁用默认桶正是该口径的唯一实现方式（M3 的 Option 里没有独立的「关闭 IP」开关）。
func NewPair(ctx context.Context, opts Options) (ipOnly, roleOnly gin.HandlerFunc, err error) {
	if ctx == nil {
		return nil, nil, errors.New("ratelimit: NewPair 需要服务根 context（清理 goroutine 的生命周期）")
	}
	if err := opts.validate(); err != nil {
		return nil, nil, err
	}

	ipOnly, err = middleware.RateLimitMiddleware(ctx,
		middleware.WithIPLimit(opts.IPRPS, opts.effectiveIPBurst()))
	if err != nil {
		return nil, nil, fmt.Errorf("ratelimit: IP 维度装配失败: %w", err)
	}

	// 排序遍历只为让装配顺序确定（各角色 option 互不覆盖，语义与顺序无关）。
	roleOpts := []middleware.Option{middleware.WithIPLimit(0, 0)}
	for _, role := range slices.Sorted(maps.Keys(opts.RoleRPS)) {
		rps := opts.RoleRPS[role]
		if burst, ok := opts.RoleBurst[role]; ok {
			roleOpts = append(roleOpts, middleware.WithRoleLimit(role, rps, burst))
			continue
		}
		roleOpts = append(roleOpts, middleware.WithRoleLimitRPS(role, rps))
	}
	roleOnly, err = middleware.RateLimitMiddleware(ctx, roleOpts...)
	if err != nil {
		return nil, nil, fmt.Errorf("ratelimit: 角色维度装配失败: %w", err)
	}
	return ipOnly, roleOnly, nil
}

// IsPollingPath 报告 (method, path) 是否恰为两个轮询端点之一：方法必须 GET、
// 路径必须逐字相等。不做前缀匹配——否则 /api/v1/notifications 下的其他 API 会被误豁免。
func IsPollingPath(method, path string) bool {
	if method != http.MethodGet {
		return false
	}
	return slices.Contains(PollingPaths[:], path)
}

// RegisterPollingGroup 以独立 Gin Group 挂载两个轮询端点。outer 是调用方给定的外层链
// （NormalizeIP → CORSHeaders → SecurityHeaders → ipOnly → CORS 预检 → 认证），
// 本 Group **不挂 roleOnly**——这是它与业务 API 链的唯一差异（GW3c）。
//
// 返回 Group 供 cmd 继续挂载；handler 为两个端点共用的反代终端。
func RegisterPollingGroup(r gin.IRouter, outer []gin.HandlerFunc, handler gin.HandlerFunc) *gin.RouterGroup {
	g := r.Group("", outer...)
	for _, path := range PollingPaths {
		g.GET(path, handler)
	}
	return g
}