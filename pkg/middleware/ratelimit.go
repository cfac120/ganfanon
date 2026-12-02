// Package middleware 提供 HTTP 中间件与身份取用契约。
//
// 包含：
// - JWTAuth / JWTAuthWithRevocation: REST 身份中间件（自行验签 + 吊销检查）
// - NewTokenAuthenticator / AuthenticateToken: token 级认证入口（M4 完整口径，供 WS 握手等无法携带 Authorization 头的入站）
// - CtxUserID / CtxUserRole / CtxRegionID: 认证身份取用
// - RequireRole: 角色门禁
// - RateLimitMiddleware: IP + 角色双层令牌桶限流
// - PagingQuery: 统一分页入参
//
// 限流为进程内令牌桶：多副本部署时实际限额 = 配置值 × 副本数（如 gateway 3 副本），
// MVP 阶段可接受；后续如需精确全局限额，应切换为 Redis + Lua 的共享计数实现。
package middleware

import (
	"context"
	"fmt"
	"net"
	"strings"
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

// defaultCleanupInterval 为未显式配置时的清理周期。
const defaultCleanupInterval = 5 * time.Minute

// maxIPKeyLen 为限流键的长度上限：XFF 首段由客户端可控，超长串一律视为非法并
// 回退 RemoteAddr，避免任意长头值直接成为 map key（桶表内存放大）。
const maxIPKeyLen = 64

// unknownIPKey 为 RemoteAddr 完全缺失时的固定占位键（不为空串，避免与 XFF
// 归一化后的合法 IP 混淆、也避免所有无来源请求共用空串桶）。
const unknownIPKey = "unknown"

// config 中间件配置，通过 functional options 模式注入。
type config struct {
	ipLimit         int                  // 每 IP 令牌桶速率（req/s），0 表示禁用 IP 限流
	ipBurst         int                  // 每 IP 令牌桶容量
	roleLimits      map[string]roleLimit // 角色 → 速率配置
	cleanupInterval time.Duration        // 过期清理周期（>0）
	now             func() time.Time     // 时钟函数（生产=time.Now，测试可注入假时钟）
	ctx             context.Context      // 清理 goroutine 的生命周期：cancel 即退出，nil 视为 Background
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
// 由 buildHandler 在返回请求 handler 前经 sync.Once 启动；ctx 被取消（或进程
// 关停信号下传）时立即返回，不留下无法收敛的常驻 goroutine。
func (m *rateLimitMiddleware) cleanupLoop() {
	ctx := m.cfg.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ticker := time.NewTicker(m.cfg.cleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.cleanupIPs()
			m.cleanupRoles()
		}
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

// clientIP 提取限流用客户端 IP：优先取 `X-Forwarded-For` 首段（gateway 覆盖该头为
// Ingress 已校验的客户端 IP），首段缺失 / 空白 / 非法时
// 回退 RemoteAddr（直连 / 本地调试与单测）。
//
// 首段须经 net.ParseIP 校验并以 ip.String() 归一化：同一客户端存在多种文本形式
// （`::1` / `0:0:0:0:0:0:0:1` / `::ffff:1.2.3.4`），不归一化会让每种写法各占
// 一个桶——换写法即重置配额，IP 限流形同虚设；非法首段（含超长串）一律回退，
// 不让客户端可控头值直接成为桶键。
//
// 不用 gin 的 ClientIP()：它依赖引擎的可信代理配置——调用方一旦按安全建议
// SetTrustedProxies(nil) 收敛，ClientIP() 恒返 RemoteAddr（= Ingress Pod IP，
// 全站流量算进同一个桶），正是本限流要禁止的模式；且其 X-Real-IP 回退分支
// 为文档未登记口径（伪造该头可换桶）。本函数只按上述口径实现，跨配置稳定。
func clientIP(ctx *gin.Context) string {
	if xff := ctx.GetHeader("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i >= 0 {
			xff = xff[:i]
		}
		if seg := strings.TrimSpace(xff); seg != "" && len(seg) <= maxIPKeyLen {
			if ip := net.ParseIP(seg); ip != nil {
				return ip.String()
			}
		}
	}
	// RemoteIP() 在 RemoteAddr 非 host:port 形式（裸 IPv6 / unix socket / 空）时
	// 返回空串——此时若直接把空串当键，所有这类请求会共用一个 "" 桶（互相牵连
	// 429）；故退化时取原始 RemoteAddr，彻底无来源信息才用固定占位键。
	if remote := ctx.RemoteIP(); remote != "" {
		if ip := net.ParseIP(remote); ip != nil {
			return ip.String()
		}
		return remote
	}
	if ra := ctx.Request.RemoteAddr; ra != "" {
		return ra
	}
	return unknownIPKey
}

// buildHandler 构建 Gin handler 函数，并在返回请求 handler 前经 sync.Once 启动后台清理 goroutine。
// 执行顺序：IP 限流（不依赖认证）→ 角色限流（依赖 Gin context 中的 user_id/role）。
func (m *rateLimitMiddleware) buildHandler() gin.HandlerFunc {
	// 全维度禁用（ipLimit<=0 且未配置任何角色）时无任何限流状态可清理，
	// 返回纯转发 handler，不启动后台 goroutine。
	if m.cfg.ipLimit <= 0 && len(m.cfg.roleLimits) == 0 {
		return func(ctx *gin.Context) { ctx.Next() }
	}

	m.cleanupOnce.Do(func() { go m.cleanupLoop() })

	return func(ctx *gin.Context) {
		// 身份先取一次：IP 分支的审计 user_id 与角色分支同口径——已认证取 UUID、
		// 未认证取固定占位 "-"（L26 禁留空；GW16 ②）。
		userID := ctx.GetString(CtxKeyUserID)
		auditUserID := userID
		if auditUserID == "" {
			auditUserID = "-"
		}

		// IP 限流（ipLimit <= 0 时跳过）。
		if m.cfg.ipLimit > 0 {
			ip := clientIP(ctx)
			ipEntry := getIPLimiter(&m.ipLimiters, ip, m.cfg)
			// lastAccess 在 Allow 之前更新，确保被限流的活跃条目不被清理。
			ipEntry.lastAccess.Store(m.cfg.now().Unix())
			if !ipEntry.limiter.Allow() {
				// 审计三元组——action=ratelimit_exceeded、
				// result=quota_exceeded、resource="-"（无单一实体动作固定占位，不得写自由文本）
				//
				// 取 logger 走 logger.LFromContext（携带请求 span 的 trace_id）：
				// 中间件运行于请求路径，logger 已由 main 侧 MustNew 初始化
				// （L13 未初始化即 panic）；JWTAuth 侧（吊销降级 WARN、开发模式
				// 提示）同样直连 logger.LFromContext，口径一致。
				logger.AuditFailure(logger.LFromContext(ctx.Request.Context()), auditUserID, "ratelimit_exceeded", "-", "quota_exceeded")
				// 错误响应体唯一出口 NewErrorResponse（文案为哨兵默认值）；
				// Retry-After 头由本中间件另行设置，不进构造函数。
				ctx.Header("Retry-After", "1")
				abortWithAppErr(ctx, apperr.ErrRateLimitExceeded.WithMessage("too many requests, please try again later"))
				return
			}
		}

		role := ctx.GetString(CtxKeyRole)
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
			// 同 IP 分支——三元组（resource 固定 "-"）
			// 同上：logger.LFromContext 未初始化时回退 no-op，不再让 429 退化为 panic。
			logger.AuditFailure(logger.LFromContext(ctx.Request.Context()), userID, "ratelimit_exceeded", "-", "quota_exceeded")
			// 同 IP 分支——NewErrorResponse 唯一出口 + Retry-After 另行设置
			ctx.Header("Retry-After", "1")
			abortWithAppErr(ctx, apperr.ErrRateLimitExceeded.WithMessage("too many requests, please try again later"))
			return
		}

		ctx.Next()
	}

}

// RateLimitMiddleware 创建 IP + 角色双层限流 Gin handler。
//
// 默认配置：IP 限流 10 req/s burst 20，清理周期 5 分钟。
// 通过 options 覆盖：WithIPLimit 覆盖 IP 维度，WithRoleLimit 覆盖角色维度，
// WithCleanupInterval / WithNow 覆盖清理周期与时钟（测试注入）。
//
// ctx 决定后台清理 goroutine 的生命周期：cancel 后 goroutine 立即退出，调用方
// 应把服务关停用的 context 传进来（进程关停序列收敛，无残留 goroutine）。
//
// 返回 error 触发条件：ipLimit/burst/rps/role/cleanupInterval 配置违反约束
// （rps < 0、burst <= 0、burst < rps、cleanupInterval <= 0）。
// 调用方（如 gateway main）收到 error 应 fail-fast（log.Fatal 或 panic）。
func RateLimitMiddleware(ctx context.Context, opts ...Option) (gin.HandlerFunc, error) {
	cfg := config{
		ipLimit:         10,
		ipBurst:         20,
		now:             time.Now,
		cleanupInterval: defaultCleanupInterval,
		ctx:             ctx,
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

// validate 校验 config 各字段：rps/burst 非负且 burst >= rps、
// cleanupInterval > 0（time.NewTicker 不接受非正周期）。
// ipLimit=0 表示禁用 IP 限流（合法），roleLimits 未配置或为空 map 表示禁用角色限流（合法）。
func validate(cfg *config) error {
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.cleanupInterval <= 0 {
		return fmt.Errorf("pkg/middleware: cleanupInterval must be > 0")
	}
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

// WithRoleLimitRPS 配置指定角色的限流，burst 默认取 rps × 2（2 秒突发窗口）。
// 需要自定义 burst（如 Dashboard 并发场景）时改用 WithRoleLimit。
func WithRoleLimitRPS(role string, rps int) Option {
	return WithRoleLimit(role, rps, rps*2)
}

// WithCleanupInterval 覆盖过期条目的清理周期（默认 5 分钟）。必须 > 0：
// 周期越短桶表内存越紧、越长则过期条目驻留越久。测试可注入极小周期以覆盖清理路径。
func WithCleanupInterval(d time.Duration) Option {
	return func(c *config) { c.cleanupInterval = d }
}

// WithNow 注入时钟函数（默认 time.Now）。测试注入假时钟后，令牌恢复与过期清理
// 均可在不 sleep 的前提下确定性断言。
func WithNow(now func() time.Time) Option {
	return func(c *config) { c.now = now }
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
//
// 桶只以 user_id 为键（per-user 单桶），命中即返回，**不比较 rps/burst 是否变化**
// ——即会话内角色变更（如 sales → admin）后仍按旧 rps 放行，直至该条目被
// cleanupLoop 清理重建（最长一个 cleanupInterval，默认 5 分钟）。这是**有意取舍**：
// ① 漂移方向为 fail-closed（提权后仍受旧低 rps 约束，不会因提权而放宽限流）；
// ② 替代方案「命中时 rps/burst 不一致即重建」会在提权瞬间**重置令牌桶**，使提权者
// 立刻获得满 burst，是放大而非收紧；
// ③ per-user 单桶本就不期待按角色重建。若将来要求角色变更即刻生效，
// 须同时决定旧桶剩余令牌如何处置（当前实现无此钩子）。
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
