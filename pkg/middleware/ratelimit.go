// Package middleware 提供 HTTP 中间件（令牌桶限流等）。
//
// 包含以下中间件：
// - RateLimitMiddleware: IP + 角色双层令牌桶限流
//
// 与 GC17 的偏差说明：GC17 定义了 Redis key 前缀 ratelimit:{type}:{id}（暗示
// 集中式计数），当前实现为进程内令牌桶（M1-M3 未强制 Redis）。多副本部署时
// 实际限额 = 配置值 × 副本数（如 gateway 3 副本）。MVP 阶段可接受；
// 后续如需精确全局限额，应切换为 pkg/redis + Lua 的共享计数实现。
package middleware

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

// limiterEntry 包装 rate.Limiter 及其最后访问时间，IP 和角色限流共用。
// lastAccess 用于过期清理（清理 goroutine 定期扫描，移除超过 cleanupInterval 未访问的条目）。
type limiterEntry struct {
	limiter    *rate.Limiter
	lastAccess atomic.Int64 // unix 秒，无锁更新
}

// roleLimit 记录某角色的速率配置。
type roleLimit struct {
	rps, burst int
}

// roleLimiter 角色限流器存储：key=user_id，value=*limiterEntry。
// 使用 RWMutex+map 而非 sync.Map：角色维度 key 空间小（已认证用户数），
// 且清理逻辑需要遍历 + 删除，map 的直接遍历比 sync.Map.Range 更高效。
type roleLimiter struct {
	sync.RWMutex
	entry map[string]*limiterEntry
}

// config 中间件配置，通过 functional options 模式注入。
type config struct {
	ipLimit         int                  // 每 IP 令牌桶速率（req/s），0 表示禁用 IP 限流
	ipBurst         int                  // 每 IP 令牌桶容量
	roleLimits      map[string]roleLimit // 角色 → 速率配置
	cleanupInterval time.Duration        // 过期清理周期
	now             func() time.Time     // 时钟函数（生产=time.Now，测试可注入假时钟）
}

// Option 函数式配置选项。
type Option func(*config)

// rateLimitMiddleware 实现 IP + 角色双层令牌桶限流。
// IP 限流使用 sync.Map（IP 集合可能极大，sync.Map 针对读多写少且 key 集合动态变化优化）；
// 角色限流使用 RWMutex+map（角色维度 key 空间小，锁竞争低，且需要支持 Delete 操作）。
type rateLimitMiddleware struct {
	ipLimiters   sync.Map    // key=ip, value=*limiterEntry
	roleLimiters roleLimiter // key=user_id, value=*limiterEntry
	cfg          config
	cleanupOnce  sync.Once // 保证清理 goroutine 仅启动一次
}

// cleanupLoop 后台清理 goroutine：定期扫描 IP 和角色限流器集合，
// 移除超过 cleanupInterval 未访问的条目，防止内存泄漏。
// 由 buildHandler 通过 sync.Once 惰性启动（首个请求触发）。
func (m *rateLimitMiddleware) cleanupLoop() {
	ticker := time.NewTicker(m.cfg.cleanupInterval)
	defer ticker.Stop()
	for range ticker.C {
		m.cleanupIPs()
		m.cleanupRoles()
	}
}

// cleanupIPs 清理 IP 限流器中超过 cleanupInterval 未访问的条目。
// 使用 sync.Map.Range 安全遍历并发 Delete。
func (m *rateLimitMiddleware) cleanupIPs() {
	threshold := m.cfg.now().Add(-m.cfg.cleanupInterval)
	m.ipLimiters.Range(func(key, value any) bool {
		ipEntry := value.(*limiterEntry)
		if time.Unix(ipEntry.lastAccess.Load(), 0).Before(threshold) {
			m.ipLimiters.Delete(key)
		}
		return true
	})
}

// cleanupRoles 清理角色限流器中过期条目。RLock 收集候选 key → RUnlock → Lock 删除，
// 二次验证 lastAccess 防止误删（RUnlock 到 Lock 之间条目可能被新请求更新）。
func (m *rateLimitMiddleware) cleanupRoles() {
	m.roleLimiters.RLock()
	expired := make([]string, 0, len(m.roleLimiters.entry))
	threshold := m.cfg.now().Add(-m.cfg.cleanupInterval)
	for userID, entry := range m.roleLimiters.entry {
		if time.Unix(entry.lastAccess.Load(), 0).Before(threshold) {
			expired = append(expired, userID)
		}
	}
	m.roleLimiters.RUnlock()
	m.roleLimiters.Lock()
	defer m.roleLimiters.Unlock()
	for _, userID := range expired {
		entry, ok := m.roleLimiters.entry[userID]
		if !ok {
			continue
		}
		// 再次验证：RUnlock 到 Lock 之间 lastAccess 可能已被更新。
		if time.Unix(entry.lastAccess.Load(), 0).Before(threshold) {
			delete(m.roleLimiters.entry, userID)
		}
	}
}

// buildHandler 构建 Gin handler 函数。首次调用时通过 sync.Once 启动后台清理 goroutine。
// 执行顺序：IP 限流（不依赖认证）→ 角色限流（依赖 Gin context 中的 user_id/role）。
func (m *rateLimitMiddleware) buildHandler() gin.HandlerFunc {
	m.cleanupOnce.Do(func() { go m.cleanupLoop() })

	return func(ctx *gin.Context) {
		// IP 限流（ipLimit <= 0 时跳过）。
		if m.cfg.ipLimit > 0 {
			ip := ctx.ClientIP()
			ipEntry := getIPLimiter(&m.ipLimiters, ip, m.cfg)
			// lastAccess 在 Allow 之前更新，确保被限流的活跃条目不被清理。
			ipEntry.lastAccess.Store(m.cfg.now().Unix())
			if !ipEntry.limiter.Allow() {
				traceID := apperr.TraceIDFromCtx(ctx.Request.Context())
				// R560-1：审计三元组按 L18 / L19 / L20 登记口径——action=ratelimit_exceeded、
				// result=quota_exceeded、resource="-"（无单一实体动作固定占位，不得写自由文本）
				logger.AuditFailure(logger.LFromContext(ctx.Request.Context()), "", "ratelimit_exceeded", "-", "quota_exceeded")
				// R560-3：429 文案属 E10 契约（FW10 直接展示），不携 IP / 角色等内部标识
				ctx.Header("Retry-After", "1")
				ctx.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
					"code":     apperr.ErrRateLimitExceeded.Code,
					"message":  "操作过于频繁，请稍后再试",
					"trace_id": traceID,
				})
				return
			}
		}

		role := ctx.GetString("role")
		userID := ctx.GetString("user_id")
		if role == "" || userID == "" {
			// 未认证请求（如 /health）跳过角色限流，仅 IP 限流生效。
			ctx.Next()
			return
		}

		rl, ok := m.cfg.roleLimits[role]
		if !ok {
			// 未配置的角色（如 sales）跳过角色限流，IP 维度仍生效。
			ctx.Next()
			return
		}
		roleEntry := getRoleLimiter(&m.roleLimiters, userID, rl.rps, rl.burst)
		// lastAccess 在 Allow 之前更新，确保被限流的活跃条目不被清理。
		roleEntry.lastAccess.Store(m.cfg.now().Unix())
		if !roleEntry.limiter.Allow() {
			traceID := apperr.TraceIDFromCtx(ctx.Request.Context())
			// R560-1：同 IP 分支——三元组按 L18 / L19 / L20（resource 固定 "-"）
			logger.AuditFailure(logger.LFromContext(ctx.Request.Context()), userID, "ratelimit_exceeded", "-", "quota_exceeded")
			// R560-3：同 IP 分支文案（E10 ⑥）
			ctx.Header("Retry-After", "1")
			ctx.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"code":     apperr.ErrRateLimitExceeded.Code,
				"message":  "操作过于频繁，请稍后再试",
				"trace_id": traceID,
			})
			return
		}

		ctx.Next()
	}

}

// RateLimitMiddleware 创建 IP + 角色双层限流 Gin handler。
//
// 默认配置：IP 限流 10 req/s burst 20，清理周期 5 分钟。
// 通过 options 覆盖：WithIPLimit 覆盖 IP 维度，WithRoleLimit 覆盖角色维度。
//
// 返回 error 触发条件：ipLimit/burst/rps/role 配置违反约束（rps < 0、burst <= 0、burst < rps）。
// 调用方（如 gateway main）收到 error 应 fail-fast（log.Fatal 或 panic）。
func RateLimitMiddleware(opts ...Option) (gin.HandlerFunc, error) {
	cfg := config{
		ipLimit:         10,
		ipBurst:         20,
		now:             time.Now,
		cleanupInterval: 5 * time.Minute,
	}
	for _, f := range opts {
		f(&cfg)
	}
	if err := validate(&cfg); err != nil {
		return nil, err
	}
	m := rateLimitMiddleware{
		cfg: cfg,
	}

	return m.buildHandler(), nil
}

// validate 校验 config 各字段：rps/burst 非负且 burst >= rps（GW3d）。
// ipLimit=0 表示禁用 IP 限流（合法），roleLimits 未配置或为空 map 表示禁用角色限流（合法）。
func validate(cfg *config) error {
	if cfg.ipLimit < 0 {
		return fmt.Errorf("pkg/middleware: ipLimit must be >= 0")
	}
	if cfg.ipLimit > 0 && cfg.ipBurst <= 0 {
		return fmt.Errorf("pkg/middleware: ipBurst must be > 0 when ipLimit > 0")
	}
	if cfg.ipLimit > 0 && cfg.ipBurst < cfg.ipLimit {
		return fmt.Errorf("pkg/middleware: ipBurst must be >= ipLimit (GW3d)")
	}
	for role, rl := range cfg.roleLimits {
		if rl.rps <= 0 || rl.burst <= 0 {
			return fmt.Errorf("pkg/middleware: invalid role limit for %s", role)
		}
		if rl.burst < rl.rps {
			return fmt.Errorf("pkg/middleware: burst must be >= rps for role %s (GW3d)", role)
		}
	}
	return nil
}

// WithIPLimit 配置 IP 维度限流。rps=0 表示禁用 IP 限流（仅角色限流生效）。
func WithIPLimit(rps, burst int) Option {
	return func(c *config) {
		c.ipLimit = rps
		c.ipBurst = burst
	}
}

// WithRoleLimit 配置指定角色的限流。同一角色可多次调用，后调用的覆盖前次。
// 多个角色用多次 WithRoleLimit 配置。未配置的角色不受角色限流。
func WithRoleLimit(role string, rps, burst int) Option {
	return func(c *config) {
		if c.roleLimits == nil {
			c.roleLimits = map[string]roleLimit{}
		}
		c.roleLimits[role] = roleLimit{rps, burst}
	}
}

// WithRoleLimitRPS 配置指定角色的限流，burst 按 GW3d 默认取 rps × 2（2 秒突发窗口）。
// 需要自定义 burst（如 Dashboard 并发场景）时改用 WithRoleLimit。
func WithRoleLimitRPS(role string, rps int) Option {
	return WithRoleLimit(role, rps, rps*2)
}

// getIPLimiter 获取/创建指定 IP 的限流器。使用 sync.Map.LoadOrStore 保证并发安全：
// 并发 miss 时只有第一个 Store 成功的 entry 保留，其余被 GC 回收（正确性不受影响）。
func getIPLimiter(sm *sync.Map, ip string, cfg config) *limiterEntry {
	if v, ok := sm.Load(ip); ok {
		return v.(*limiterEntry)
	}
	entry, _ := sm.LoadOrStore(ip, &limiterEntry{
		limiter:    rate.NewLimiter(rate.Limit(cfg.ipLimit), cfg.ipBurst),
		lastAccess: atomic.Int64{},
	})

	return entry.(*limiterEntry)
}

// getRoleLimiter 获取/创建指定 user_id 的角色限流器。Double-check locking 模式：
// 先 RLock 读路径，miss 后升级为 Lock 写路径，并在 Lock 内二次验证防止并发插入。
func getRoleLimiter(rl *roleLimiter, userID string, rps, burst int) *limiterEntry {
	rl.RLock()
	entry, ok := rl.entry[userID]
	if ok {
		rl.RUnlock()
		return entry
	}

	rl.RUnlock()
	rl.Lock()
	defer rl.Unlock()

	// 再次检查：RUnlock 到 Lock 之间另一 goroutine 可能已插入。
	entry, ok = rl.entry[userID]
	if ok {
		return entry
	}

	if rl.entry == nil {
		rl.entry = map[string]*limiterEntry{}
	}
	rl.entry[userID] = &limiterEntry{
		limiter:    rate.NewLimiter(rate.Limit(rps), burst),
		lastAccess: atomic.Int64{},
	}

	return rl.entry[userID]
}
