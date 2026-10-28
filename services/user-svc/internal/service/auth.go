// Package service 是 user-svc 的业务服务层。
// 分层约定（GC25）：业务逻辑与事务编排只允许出现在本层；
// handler/grpc 入站薄壳只做参数绑定与错误码映射。
package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// 审计 action（L18 user-svc 组；result 取值收敛 L19：成功 success / 失败 failed /
// 限流 quota_exceeded / 复用 reuse_detected）。
const (
	auditActionLogin          = "login"
	auditActionRefresh        = "refresh"
	auditActionChangePassword = "change_password"
	auditActionLoginLocked    = "login_locked"
	auditActionPasswordReset  = "password_reset"
)

// AccessTokenTTLSeconds access token 寿命（J12：15min）——登录 / 刷新响应的 expires_in。
const AccessTokenTTLSeconds = 900

// refresh 复用判定与状态机常量（J9 / J10 / GC36 / U24）。
const (
	// refreshReuseWindow = 60s（J9）：`used_at` 在此窗口内的复用视为同一设备的重试/并发刷新，
	// 返回 replaced_by 指向的同一条 token（不新发）；超过窗口判定为凭据泄露（J10 首次即吊销）。
	refreshReuseWindow = 60 * time.Second
	// refreshChainMaxHops 为 replaced_by 链回溯上限（J9 链式 rotation 回溯，防脏数据成环）。
	refreshChainMaxHops = 16
	// storeCallBudget U24「store 调用预算」：反查 / rotation / 吊销一律 2s（与 M4 同值），
	// Redis 半死（连接在、不响应）时预算到点即按 store 不可用 fail-closed 终止。
	storeCallBudget = 2 * time.Second
)

// dummyPasswordHash 用于“邮箱不存在”分支执行与真实账号等成本的 Argon2id 校验，
// 避免通过响应耗时差异枚举账号。进程启动时生成一次，不参与认证结果。
var dummyPasswordHash = func() string {
	h, err := model.HashPassword("dummy-password-for-timing-only")
	if err != nil {
		panic("auth: initialize dummy password hash: " + err.Error())
	}
	return h
}()

// dailyFailLimit 自然日输错密码锁定阈值（U5/U6）：登录与改密均为 5 次，
// 当天达到上限即锁定至次日零点（Redis 计数，键过期自然解锁）。
// 仅“邮箱不存在/密码错”计入——状态拒绝（禁用/待审核）不是密码错误，不计数；
// 对存在/不存在的邮箱行为一致，不破坏防枚举。降级策略为 fail-open：
// Redis 故障时仅记日志放行（与 token rotation 的 fail-closed 不同——限频组件
// 故障不应锁死全员登录；gateway IP 限流仍在线兜底）。
const dailyFailLimit = 5

// U5 IP 维度限流常量：20 次/小时计数 + 900s 独立锁键（锁定时长由锁键承载，
// 不得用计数键 TTL 1h 兼任）。
const (
	loginFailIPLimit  = 20
	loginFailIPTTL    = time.Hour
	loginLockIPTTL    = 900 * time.Second
	loginFailIPPrefix = "user:login_fail_ip:"
	loginLockIPPrefix = "user:login_lock_ip:"
)

// loginFailKey 登录输错计数（按邮箱——登录入口唯一可用标识）。
func loginFailKey(email string) string { return "user:login_fail:" + email }

// pwdFailKey 改密输错计数（按 userID——改密在登录态下，认证身份可得）。
func pwdFailKey(userID string) string { return "user:pwd_fail:" + userID }

// resetOTPSender 密码重置的 OTP 能力（*OTPService 满足；窄接口便于 mock）。
type resetOTPSender interface {
	SendOTP(ctx context.Context, email, purpose string) (string, error)
	VerifyOTP(ctx context.Context, email, code, purpose string) error
}

// AuthService 登录与令牌生命周期（U5/U6；refresh 侧按 U24 落地）。
type AuthService struct {
	store      store.Store      // MySQL 持久层（与 tokenStore 职责不同，勿混淆）
	tokenStore store.TokenStore // refresh 条目 / 反查键 / 吊销时间戳（Redis，U24）
	rdb        *redis.Client    // 自然日输错计数 + IP 维度限流（与 tokenStore 同源 Redis）
	otp        resetOTPSender   // 密码重置 OTP 发送（U6：复用 U2 两道闸门，purpose=reset）
	secret     string           // J0：仅构造时从 viper.GetString("jwt.secret") 注入一次，禁止字面量
	// payloadCipher 是 J13 密文封装的复用装配体：在构造期派生一次 HKDF + AES-GCM，
	// 之后每次 rotation / 60s 窗口复用只做 nonce + Seal/Open（见 jwtx.PayloadCipher
	// 注释的实测数据）。派生失败（如空 secret）时为 nil，调用点回落到包级
	// Encrypt/DecryptRefreshPayload——两者错误语义完全一致，仅差派生开销，
	// 故不把「空 secret」升级为构造期 panic（那是 M4 中间件的职责，见其装配期 fail-fast）。
	payloadCipher *jwtx.PayloadCipher
	loc           *time.Location // 业务时区（「次日零点」解锁口径，GC17 附表 A：Asia/Shanghai）
	withTx        TxFunc
	// ipSkipWarn 保证 U5「XFF 取不到 / 格式非法 → 跳过 IP 维度计数」只 WARN 一次
	//（防日志刷屏）；装配层为本服务单例，等同进程一次。
	ipSkipWarn sync.Once
}

// NewAuthService 组装 AuthService。tokenStore 传 store.NewRedisTokenStore 的返回值
// （store.TokenStore），不得传 MySQL Store——类型不匹配无法编译；rdb 与 tokenStore
// 通常同一 Redis 实例（不同职责不同 key）。
// `JWT_SECRET_PREV`（J12 前驱密钥）只用于**验签侧**（M4 中间件 / N2 握手），本服务
// 签发一律用当前密钥，故不注入。
// loc 可选：业务时区（缺省 Asia/Shanghai——GC17 附表 A「次日零点」TTL 族口径，
// 不得缺省 time.Local：容器默认 UTC 会令解锁时刻偏移 8 小时）。
func NewAuthService(store store.Store, tokenStore store.TokenStore, rdb *redis.Client, secret string, otp resetOTPSender, withTx TxFunc, loc ...*time.Location) *AuthService {
	svc := &AuthService{
		store:      store,
		tokenStore: tokenStore,
		rdb:        rdb,
		otp:        otp,
		secret:     secret,
		loc:        shanghaiLoc(),
		withTx:     withTx,
	}
	// J13 密文封装复用装配体：secret 在服务生命周期内固定，故派生只做一次。
	// 失败不 panic（见 payloadCipher 字段注释），留 nil 由调用点回落到包级函数。
	if c, err := jwtx.NewPayloadCipher(secret); err == nil {
		svc.payloadCipher = c
	}
	if len(loc) > 0 && loc[0] != nil {
		svc.loc = loc[0]
	}
	return svc
}

// storeCtx 为单次 store 调用附加 2s 预算（U24；调用方须 defer cancel）。
func storeCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, storeCallBudget)
}

// --- 自然日输错计数（fail-open，Redis 故障仅记日志放行）---

// failLocked 当天输错次数是否已达上限（Redis 故障按未锁定处理，可用性优先）。
func (s *AuthService) failLocked(ctx context.Context, key string) bool {
	val, err := s.rdb.Get(ctx, key).Result()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			logger.LFromContext(ctx).Error("auth: read fail count failed", zap.String("key", logger.MaskEmail(key)), zap.Error(err))
		}
		return false
	}
	n, err := strconv.Atoi(val)
	if err != nil || n < 0 {
		// 计数键损坏不属于 Redis 不可用，不得静默按 0 放行；拒绝并留痕，待 TTL 自然恢复。
		logger.LFromContext(ctx).Error("auth: corrupt fail count, denying login",
			zap.String("key", logger.MaskEmail(key)), zap.String("value", val), zap.Error(err))
		return true
	}
	return n >= dailyFailLimit
}

// recordFail 输错计 1 次；首次计数原子设置过期时刻为次日零点（自然日窗口，
// 到点键自动消失即解锁）。INCR 与 TTL 设置同一 Lua 脚本原子完成：分开执行时
// TTL 设置失败/进程崩溃会留下无 TTL 键——计数永不回落，用户被永久锁定。
func (s *AuthService) recordFail(ctx context.Context, key string) {
	if _, err := incrWithFirstExpireAt(ctx, s.rdb, key, nextDayStart(time.Now().In(s.loc))); err != nil {
		logger.LFromContext(ctx).Error("auth: incr fail count failed", zap.String("key", logger.MaskEmail(key)), zap.Error(err))
	}
}

// clearFail 成功后清零计数（否则正常用户昨日残留计数会累积误锁）。
func (s *AuthService) clearFail(ctx context.Context, key string) {
	if err := s.rdb.Del(ctx, key).Err(); err != nil {
		logger.LFromContext(ctx).Warn("auth: clear fail count failed", zap.String("key", logger.MaskEmail(key)), zap.Error(err))
	}
}

// nextDayStart 返回 t 所在时区的次日零点（自然日口径；U5「次日零点」按 Asia/Shanghai）。
func nextDayStart(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location()).AddDate(0, 0, 1)
}

// --- U5 IP 维度限流 ---

// ipLocked IP 锁定期间直接拒绝（fail-open：Redis 故障按未锁处理）。
// ip 为空 = U5 口径的「取不到 / 格式非法」，跳过 IP 维度（不得查
// `user:login_lock_ip:` 这一退化键形态——GC17 附表 A 无该键）。
func (s *AuthService) ipLocked(ctx context.Context, ip string) bool {
	if ip == "" {
		return false
	}
	n, err := s.rdb.Exists(ctx, loginLockIPPrefix+ip).Result()
	if err != nil {
		logger.LFromContext(ctx).Warn("auth: read ip lock failed", zap.String("ip", ip), zap.Error(err))
		return false
	}
	return n > 0
}

// recordFailIP 凭证输错计 IP 维度一次；达 20 次/小时写独立锁键（TTL 900s，
// 锁定时长由锁键承载——不得用计数键 TTL 1h 兼任，U5）。fail-open。
// ip 为空时由 Login 入口统一 WARN 一次并跳过本维度（邮箱维度照常，U5）。
func (s *AuthService) recordFailIP(ctx context.Context, email, ip string) {
	if ip == "" {
		return
	}
	n, err := incrWithFirstExpire(ctx, s.rdb, loginFailIPPrefix+ip, loginFailIPTTL)
	if err != nil {
		logger.LFromContext(ctx).Warn("auth: incr ip fail count failed", zap.String("ip", ip), zap.Error(err))
		return
	}
	if n >= loginFailIPLimit {
		if err := s.rdb.Set(ctx, loginLockIPPrefix+ip, "1", loginLockIPTTL).Err(); err != nil {
			logger.LFromContext(ctx).Warn("auth: set ip lock failed", zap.String("ip", ip), zap.Error(err))
			return
		}
		// 审计 login_locked（U5；result 收敛 L19 登记值 quota_exceeded）；user_id 无 UUID 可用 → Pseudonymize（L26）
		pseudo := logger.Pseudonymize(email)
		logger.AuditFailure(logger.LFromContext(ctx), pseudo, auditActionLoginLocked, "user:"+pseudo, "quota_exceeded")
	}
}

// auditLoginLockedIP IP 锁定拒绝审计（锁定期内的每次拒绝）。
func (s *AuthService) auditLoginLockedIP(ctx context.Context, email string) {
	pseudo := logger.Pseudonymize(email)
	logger.AuditFailure(logger.LFromContext(ctx), pseudo, auditActionLoginLocked, "user:"+pseudo, "quota_exceeded")
}

// LoginTokens 登录成功返回的双 token 与首登改密标记（U6 响应字段权威清单）。
// json tag 即 REST 响应契约。
type LoginTokens struct {
	AccessToken        string `json:"access_token"`
	RefreshToken       string `json:"refresh_token"`
	ExpiresIn          int    `json:"expires_in"` // = 900（access token 15min）
	MustChangePassword bool   `json:"must_change_password"`
}

// Login 邮箱+密码登录（U5）：邮箱与 IP 双维度锁定检查 → 验证凭证 → 状态闸门 →
// 签发双 token。clientIP 为 gateway 覆盖后的 X-Forwarded-For 首段（GW2），
// 空串 = 取不到或格式非法（跳过 IP 维度计数，邮箱维度照常，U5）。
// 邮箱不存在与密码错误返回同一 401 消息（防账号枚举）。
func (s *AuthService) Login(ctx context.Context, email, password, clientIP string) (*LoginTokens, error) {
	email = model.NormalizeEmail(email) // 与注册/存储同口径，否则大小写差异会绕过限频键与唯一匹配
	if clientIP == "" {
		// U5：gateway 覆盖后的 X-Forwarded-For 取不到或格式非法 → 跳过 IP 维度计数
		//（邮箱维度照常）+ WARN 一次；禁止退化为取 TCP RemoteAddr（会把 gateway
		// Pod IP 锁成全站共锁）。本实例内只 WARN 一次，防日志刷屏。
		s.ipSkipWarn.Do(func() {
			logger.LFromContext(ctx).Warn("auth: X-Forwarded-For missing or malformed, skipping IP-dimension login throttling (U5)")
		})
	}
	if s.ipLocked(ctx, clientIP) {
		s.auditLoginLockedIP(ctx, email)
		return nil, apperr.ErrRateLimitExceeded.WithMessage("too many incorrect password attempts today, please try again tomorrow")
	}
	if s.failLocked(ctx, loginFailKey(email)) {
		s.auditLoginFailure(ctx, email, "")
		return nil, apperr.ErrRateLimitExceeded.WithMessage("too many incorrect password attempts today, please try again tomorrow")
	}
	snapshotAt := time.Now()
	u, err := s.store.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			// 与真实账号执行等成本哈希，消除账号枚举的计时旁路。
			model.VerifyPassword(dummyPasswordHash, password)
			s.recordFail(ctx, loginFailKey(email))
			s.recordFailIP(ctx, email, clientIP)
			s.auditLoginFailure(ctx, email, "")
			return nil, apperr.ErrUnauthorized.WithMessage("incorrect email or password")
		}
		return nil, fmt.Errorf("auth: get user by email: %w", err)
	}
	if !model.VerifyPassword(u.PasswordHash, password) {
		s.recordFail(ctx, loginFailKey(email))
		s.recordFailIP(ctx, email, clientIP)
		s.auditLoginFailure(ctx, email, u.ID)
		return nil, apperr.ErrUnauthorized.WithMessage("incorrect email or password")
	}
	// 状态闸门在凭证验证之后：未验密码前不泄漏账号状态（同样为防枚举）；
	// 状态拒绝不计入输错锁定计数（U5）。
	if u.Status == model.UserStatusDisabled {
		s.auditLoginFailure(ctx, email, u.ID)
		return nil, apperr.ErrForbidden.WithMessage("account is disabled, please contact your administrator")
	}
	if u.Status == model.UserStatusPendingReview {
		s.auditLoginFailure(ctx, email, u.ID)
		return nil, apperr.ErrForbidden.WithMessage("supplier account is under review, please wait for admin approval before signing in")
	}

	role := u.Role // 单角色模型：users.role 列随用户行直接带出，免二次查询

	access, err := jwtx.GenerateAccessToken(u.ID, role, int8(u.RegionID), s.secret)
	if err != nil {
		return nil, fmt.Errorf("auth: generate access token: %w", err)
	}
	// refresh 为不透明串（J3）：生成后立即建条目（J13 密文封装）；建档失败一律不得下发
	// 不可用的 token（fail-closed → 503，U24「U5 登录 fail-closed」）。
	refresh, err := s.issueRefresh(ctx, u.ID, "")
	if err != nil {
		logger.LFromContext(ctx).Error("auth: issue refresh token failed",
			zap.String("user_id", u.ID), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	if err := s.rejectIfRevokedSince(ctx, u.ID, snapshotAt); err != nil {
		return nil, err
	}

	// 成功登录清零当日计数（若不清零，昨日/早前失败会累积误锁正常用户）
	s.clearFail(ctx, loginFailKey(email))
	logger.Audit(logger.LFromContext(ctx), u.ID, auditActionLogin, "user:"+u.ID, "success")
	return &LoginTokens{
		AccessToken:        access,
		RefreshToken:       refresh,
		ExpiresIn:          AccessTokenTTLSeconds,
		MustChangePassword: u.MustChangePassword,
	}, nil
}

func (s *AuthService) auditLoginFailure(ctx context.Context, email, userID string) {
	// 失败审计 WARN 级：不区分邮箱不存在/密码错误/状态拒绝，防审计日志反查账号。
	// 已定位到内部用户行时 user_id/resource 一律传 UUID（L26）；仅未知邮箱在查到
	// 用户前失败时用 Pseudonymize 伪匿名标识。
	id := userID
	if id == "" {
		id = logger.Pseudonymize(email)
	}
	logger.AuditFailure(logger.LFromContext(ctx), id, auditActionLogin, "user:"+id, "failed")
}

// Refresh 刷新 token（U6 rotation，U24 落地）。不透明 refresh token 只作定位键（J3/J4）：
// 经 `user:refresh_lookup:{token_hash}` 反查 user_id → 回读权威用户行（role / region_id /
// status 的唯一来源——token 不承载 claims，故不存在"沿用旧 role"问题）→ 按 U24 状态机处置：
//
//   - active：原子 rotation（脚本内完成 active → used + 新条目建档）；
//   - used 且 now−used_at ≤ 60s：同一设备重试/并发刷新，沿 `replaced_by` 链回溯至当前
//     active 条目并**返回该条目的同一条 token（不新发，J9）**；
//   - used 且链断裂 / `replaced_by` / `used_at` 缺失（脏数据）：降级为窗口内正常 rotation
//     新发 + WARN + 审计（result=reuse_detected），**不计异常**（J9）；
//   - used 且超窗：判定凭据泄露——WARN + `refresh_token_reuse_total` + **首次即 RevokeAll**
//     （J10 不设累计阈值）+ 审计，返回 401。
//
// 401 = 无效 / 复用 / 已吊销（不区分原因，避免向攻击者泄漏状态）；store 不可用 503
// （fail-closed，绝不在 Redis 故障期间签发新 token）。全部 store 调用受 2s 预算约束（U24）。
func (s *AuthService) Refresh(ctx context.Context, oldRefreshToken string) (string, string, error) {
	if oldRefreshToken == "" {
		return "", "", apperr.ErrUnauthorized.WithMessage("invalid refresh token")
	}
	oldHash := jwtx.HashRefreshToken(oldRefreshToken)
	// 快照时刻先于权威用户行读取；期间发生 RevokeAll 时必须在返回新凭据前拒绝。
	snapshotAt := time.Now()
	lctx, cancel := storeCtx(ctx)
	userID, ok, err := s.tokenStore.LookupUser(lctx, oldHash)
	cancel()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: refresh lookup failed", zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	if !ok {
		// J3：不存在即拒绝（被 RevokeAll 删除 / 从未签发 / 乱串均落此分支）；
		// U24：该路径不递增 refresh_token_reuse_total（指标只计「本次检测到泄露」）
		return "", "", apperr.ErrUnauthorized.WithMessage("invalid refresh token")
	}
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return "", "", apperr.ErrUnauthorized.WithMessage("invalid refresh token")
		}
		return "", "", fmt.Errorf("auth: refresh get user: %w", err)
	}
	if u.Status != model.UserStatusActive {
		// 禁用 / 待审核：会话不再可用（401 = 未认证语义，FE8；客户端据此清本地 token）
		return "", "", apperr.ErrUnauthorized.WithMessage("invalid refresh token")
	}

	// access token 必须先于 rotation 签发：若之后发生 RevokeAll，其 iat 早于
	// revoked_at，会被 M4 拒绝；避免“先 rotation、后签发旧权限 token”的窗口。
	access, err := jwtx.GenerateAccessToken(u.ID, u.Role, int8(u.RegionID), s.secret)
	if err != nil {
		return "", "", fmt.Errorf("auth: generate access token: %w", err)
	}
	newToken, newCipher, err := s.newRefreshMaterial()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: generate refresh token failed",
			zap.String("user_id", userID), zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	newHash := jwtx.HashRefreshToken(newToken)
	now := time.Now()
	lctx, cancel = storeCtx(ctx)
	res, err := s.tokenStore.Rotate(lctx, userID, oldHash, newHash, newCipher, now)
	cancel()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: rotate refresh token failed",
			zap.String("user_id", userID), zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}

	switch res.Outcome {
	case store.RotateRotated:
		if err := s.rejectIfRevokedSince(ctx, userID, snapshotAt); err != nil {
			return "", "", err
		}
		return s.finishRefresh(ctx, u, access, newToken)
	case store.RotateMissing:
		return "", "", apperr.ErrUnauthorized.WithMessage("invalid refresh token")
	case store.RotateUsed:
		// 复用分支：继续下方窗口判定
	default:
		logger.LFromContext(ctx).Error("auth: unexpected rotate outcome",
			zap.String("user_id", userID), zap.String("outcome", string(res.Outcome)))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}

	if err := s.rejectIfRevokedSince(ctx, userID, snapshotAt); err != nil {
		return "", "", err
	}
	if !res.HasUsedAt {
		// 脏数据（used_at 缺失）：不得判泄露（J9），按窗口内正常 rotation 降级新发
		return s.degradedRefresh(ctx, u, userID, oldHash, newToken, newCipher, now, access, snapshotAt, "used_at missing")
	}
	if now.Sub(res.UsedAt) > refreshReuseWindow {
		return s.handleTokenLeak(ctx, userID, res)
	}
	token, ok, err := s.activeTokenInChain(ctx, userID, res.ReplacedBy)
	if err != nil {
		logger.LFromContext(ctx).Error("auth: read refresh chain failed",
			zap.String("user_id", userID), zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	if !ok {
		// replaced_by 缺失 / 链断裂 / 整链无 active：降级新发（J9，不计异常）
		return s.degradedRefresh(ctx, u, userID, oldHash, newToken, newCipher, now, access, snapshotAt,
			"replaced_by missing or chain broken")
	}
	// 窗口内复用：返回 replaced_by 链上 active 条目的同一条 token（不新发第三条）
	return s.finishRefresh(ctx, u, access, token)
}

// rejectIfRevokedSince 检查用户是否在本次身份快照后被 RevokeAll。若是，清理本次
// 可能已建立的新 refresh 条目并拒绝返回凭据。access 在调用前已签发，其 iat 不晚于
// 后续吊销时刻，即使吊销发生在检查之后也会被 M4 拒绝。
func (s *AuthService) rejectIfRevokedSince(ctx context.Context, userID string, snapshotAt time.Time) error {
	lctx, cancel := storeCtx(ctx)
	revokedAt, err := s.tokenStore.RevokedAt(lctx, userID)
	cancel()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: check revocation generation failed",
			zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	if revokedAt.IsZero() || snapshotAt.After(revokedAt) {
		return nil
	}
	logger.LFromContext(ctx).Warn("auth: revocation interleaved with credential issuance",
		zap.String("user_id", userID), zap.Time("revoked_at", revokedAt))
	// 本次请求可能已在 RevokeAll 之后建立 refresh 条目，再吊销一次确保不遗留。
	lctx, cancel = storeCtx(ctx)
	if err := s.tokenStore.RevokeAll(lctx, userID); err != nil {
		logger.LFromContext(ctx).Error("auth: cleanup after revocation race failed",
			zap.String("user_id", userID), zap.Error(err))
	}
	cancel()
	return apperr.ErrUnauthorized.WithMessage("invalid refresh token")
}

// issueRefresh 生成不透明 refresh token（J3）、封装密文（J13）并建档（U24）；
// rotatedFrom 为空表示非 rotation 来源（登录新发）。
func (s *AuthService) issueRefresh(ctx context.Context, userID, rotatedFrom string) (string, error) {
	token, cipherText, err := s.newRefreshMaterial()
	if err != nil {
		return "", err
	}
	lctx, cancel := storeCtx(ctx)
	err = s.tokenStore.Issue(lctx, userID, jwtx.HashRefreshToken(token), cipherText, rotatedFrom, time.Now())
	cancel()
	if err != nil {
		return "", err
	}
	return token, nil
}

// newRefreshMaterial 生成 token 及其 J13 密文（不落库）。
func (s *AuthService) newRefreshMaterial() (token, payloadCipher string, err error) {
	token, err = jwtx.GenerateRefreshToken()
	if err != nil {
		return "", "", fmt.Errorf("auth: generate refresh token: %w", err)
	}
	payloadCipher, err = s.sealRefreshPayload(token)
	if err != nil {
		return "", "", fmt.Errorf("auth: seal refresh payload: %w", err)
	}
	return token, payloadCipher, nil
}

// sealRefreshPayload 封装 J13 密文。优先走装配期派生好的 payloadCipher；其不可用
// （构造期派生失败，如空 secret）时回落到包级函数——两者错误语义相同，仅差
// HKDF + AEAD 的派生开销。
func (s *AuthService) sealRefreshPayload(token string) (string, error) {
	if s.payloadCipher != nil {
		return s.payloadCipher.Encrypt(token)
	}
	return jwtx.EncryptRefreshPayload(s.secret, token)
}

// decryptRefreshPayload 解开 J13 密文（J9「60s 窗口内返回同一条 token」的前提）。
// 优先走装配期派生好的 payloadCipher；其不可用（构造期派生失败，如空 secret）时回落
// 到包级函数——两者错误语义相同，仅差 HKDF + AEAD 的派生开销。
// 明文属凭据材料：**禁止入日志**（GC46），调用方只能原样回传客户端。
func (s *AuthService) decryptRefreshPayload(ciphertext string) (string, error) {
	if s.payloadCipher != nil {
		return s.payloadCipher.Decrypt(ciphertext)
	}
	return jwtx.DecryptRefreshPayload(s.secret, ciphertext)
}

// finishRefresh 返回已在 rotation 前签发的 access token，并落成功审计。
func (s *AuthService) finishRefresh(ctx context.Context, u *model.User, access, refreshToken string) (string, string, error) {
	logger.Audit(logger.LFromContext(ctx), u.ID, auditActionRefresh, "user:"+u.ID, "success")
	return access, refreshToken, nil
}

// activeTokenInChain 沿 `replaced_by` 链回溯到当前 active 条目并解出它的 token 明文（J9）：
// 窗口内的链式 rotation（token1 → token2 → token3 后复用 token1）必须返回 active 那一条。
// 链断裂 / 整链无 active / 密文不可解 → ok=false，由调用方降级新发。
func (s *AuthService) activeTokenInChain(ctx context.Context, userID, start string) (string, bool, error) {
	hash := start
	for range refreshChainMaxHops {
		if hash == "" {
			return "", false, nil
		}
		lctx, cancel := storeCtx(ctx)
		entry, ok, err := s.tokenStore.Entry(lctx, userID, hash)
		cancel()
		if err != nil {
			return "", false, err
		}
		if !ok {
			return "", false, nil // 链断裂：replaced_by 指向的条目已不存在
		}
		switch entry.Status {
		case store.RefreshStatusActive:
			token, err := s.decryptRefreshPayload(entry.Payload)
			if err != nil {
				logger.LFromContext(ctx).Warn("auth: decrypt active refresh payload failed",
					zap.String("user_id", userID), zap.Error(err))
				return "", false, nil
			}
			return token, true, nil
		case store.RefreshStatusUsed:
			hash = entry.ReplacedBy
		default:
			return "", false, nil // 脏数据（状态不在 active / used 两态内）
		}
	}
	return "", false, nil // 超过回溯上限（异常长链 / 成环），按链断裂降级
}

// degradedRefresh 降级路径（J9：链断裂或脏数据）：按窗口内正常 rotation 新发 + WARN + 审计，
// 不计异常、不吊销。旧条目回填 `replaced_by`（已有 `used_at` 不覆盖）。
func (s *AuthService) degradedRefresh(ctx context.Context, u *model.User, userID, oldHash, newToken, newCipher string, now time.Time, access string, snapshotAt time.Time, reason string) (string, string, error) {
	logger.LFromContext(ctx).Warn("auth: refresh reuse degraded to new issue",
		zap.String("user_id", userID), zap.String("reason", reason))
	lctx, cancel := storeCtx(ctx)
	err := s.tokenStore.Reissue(lctx, userID, oldHash, jwtx.HashRefreshToken(newToken), newCipher, now)
	cancel()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: reissue refresh token failed",
			zap.String("user_id", userID), zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	if err := s.rejectIfRevokedSince(ctx, userID, snapshotAt); err != nil {
		return "", "", err
	}
	logger.Audit(logger.LFromContext(ctx), userID, auditActionRefresh, "user:"+userID, "reuse_detected")
	return s.finishRefresh(ctx, u, access, newToken)
}

// handleTokenLeak 处置超过窗口的复用（J9 / J10）：WARN + `refresh_token_reuse_total` 递增 +
// 首次判定即 `RevokeAll`（不设累计阈值）+ 审计（result=reuse_detected），随后 401。
func (s *AuthService) handleTokenLeak(ctx context.Context, userID string, res store.RotateResult) (string, string, error) {
	jwtx.RefreshTokenReuseTotal.Inc()
	logger.LFromContext(ctx).Warn("auth: refresh token reused beyond window, possible token theft",
		zap.String("user_id", userID), zap.Time("used_at", res.UsedAt))
	lctx, cancel := storeCtx(ctx)
	err := s.tokenStore.RevokeAll(lctx, userID)
	cancel()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: revoke all after token reuse failed",
			zap.String("user_id", userID), zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	logger.Audit(logger.LFromContext(ctx), userID, auditActionRefresh, "user:"+userID, "reuse_detected")
	return "", "", apperr.ErrUnauthorized.WithMessage("invalid refresh token")
}

// ChangePassword 改密（U6）：验旧密码 → 先吊销全部 refresh token（fail-closed）→
// 新 hash 落库（事务内 password_hash 覆盖 + must_change_password 置 0）。
// 时序为"先吊销后落库"：吊销失败直接 503 且不落新 hash——旧密码仍有效可重试；
// 反向时序若落库后吊销失败，旧会话 refresh token 将存活至 7d，改密安全意义落空。
func (s *AuthService) ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error {
	// 新密码强度先于一切凭证校验：弱输入直接 400，不落失败计数（不是旧密码错误）
	if !model.ValidPassword(newPassword) {
		return apperr.ErrInvalidParam.WithMessage("password too weak: at least 10 characters containing letters and digits")
	}
	if s.failLocked(ctx, pwdFailKey(userID)) {
		s.auditPasswordFailure(ctx, userID)
		return apperr.ErrRateLimitExceeded.WithMessage("too many incorrect password attempts today, please try again tomorrow")
	}
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			// 与旧密码错误同口径（凭证视角），不泄漏账号存在性
			s.recordFail(ctx, pwdFailKey(userID))
			s.auditPasswordFailure(ctx, userID)
			return apperr.ErrInvalidParam.WithMessage("incorrect old password")
		}
		return fmt.Errorf("auth: get user by id: %w", err)
	}
	if !model.VerifyPassword(u.PasswordHash, oldPassword) {
		s.recordFail(ctx, pwdFailKey(userID))
		s.auditPasswordFailure(ctx, userID)
		return apperr.ErrInvalidParam.WithMessage("incorrect old password")
	}

	lctx, cancel := storeCtx(ctx)
	err = s.tokenStore.RevokeAll(lctx, userID)
	cancel()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: revoke all before password change failed",
			zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to revoke session, please try again later")
	}

	newHash, err := model.HashPassword(newPassword)
	if err != nil {
		return fmt.Errorf("auth: hash new password: %w", err)
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		return s.store.UpdatePasswordTx(ctx, tx, userID, newHash, false, time.Now())
	}); err != nil {
		// 混合不一致边界：Redis 已写 revoked_at 但 DB 未更新——用户旧密码仍可登录
		// 但全部会话已失效，重试改密可恢复（注释声明，无需人工介入）
		logger.LFromContext(ctx).Error("auth: persist new password failed",
			zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to update password, please try again later")
	}

	// 成功改密清零当日输错计数
	s.clearFail(ctx, pwdFailKey(userID))
	logger.Audit(logger.LFromContext(ctx), userID, auditActionChangePassword, "user:"+userID, "success")
	return nil
}

func (s *AuthService) auditPasswordFailure(ctx context.Context, userID string) {
	logger.AuditFailure(logger.LFromContext(ctx), userID, auditActionChangePassword, "user:"+userID, "failed")
}

// Logout 登出（U6，全角色可用）：吊销该用户全部 refresh token，无需传 token。
// Redis 失败 503（客户端本地 token 清理由前端完成，服务端尽力吊销）。
func (s *AuthService) Logout(ctx context.Context, userID string) error {
	lctx, cancel := storeCtx(ctx)
	err := s.tokenStore.RevokeAll(lctx, userID)
	cancel()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: logout revoke failed",
			zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to log out, please try again later")
	}
	return nil
}

// SendResetOTP 发送密码重置 OTP（U6：复用 U2 两道闸门与 user:otp:{email}，
// purpose=reset）。已注册邮箱才发信；未注册邮箱同样返回成功（204）不发信——
// 防枚举口径与注册 OTP 一致，由 handler 统一 204。
func (s *AuthService) SendResetOTP(ctx context.Context, email string) error {
	email = model.NormalizeEmail(email)
	if _, err := s.store.GetUserByEmail(ctx, email); err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil // 未注册：静默成功（防枚举，U6）
		}
		return fmt.Errorf("auth: reset otp lookup: %w", err)
	}
	_, err := s.otp.SendOTP(ctx, email, OTPPurposeReset)
	return err
}

// ResetPassword 自助重置口令（U6：校验 OTP + 新口令 → 落新 hash 并 RevokeAll
// 吊销全部会话，fail-closed 同改密时序——吊销失败返 503 且不落新 hash）。
// purpose=reset 的 OTP 单次消费（VerifyOTP 内部一致即删）；校验失败按 U2 同款口径
// （失败不作废、3 次后作废）。未注册邮箱与验证码错误同文案（防枚举）。
func (s *AuthService) ResetPassword(ctx context.Context, email, code, newPassword string) error {
	email = model.NormalizeEmail(email)
	if !model.ValidPassword(newPassword) {
		return apperr.ErrInvalidParam.WithMessage("password too weak: at least 10 characters containing letters and digits")
	}
	u, err := s.store.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			// 未注册邮箱：与验证码错误同文案，不泄漏账号存在性
			return apperr.ErrInvalidParam.WithMessage("verification code has expired or was never sent")
		}
		return fmt.Errorf("auth: reset password lookup: %w", err)
	}
	if err := s.otp.VerifyOTP(ctx, email, code, OTPPurposeReset); err != nil {
		if _, ok := errors.AsType[*apperr.AppError](err); ok {
			return err
		}
		return fmt.Errorf("auth: reset password verify otp: %w", err)
	}

	// fail-closed：先吊销全部会话，失败 503 且不落新 hash（U6 同款时序）
	lctx, cancel := storeCtx(ctx)
	err = s.tokenStore.RevokeAll(lctx, u.ID)
	cancel()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: revoke all before password reset failed",
			zap.String("user_id", u.ID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to reset password, please try again later")
	}

	newHash, err := model.HashPassword(newPassword)
	if err != nil {
		return fmt.Errorf("auth: hash reset password: %w", err)
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		return s.store.UpdatePasswordTx(ctx, tx, u.ID, newHash, false, time.Now())
	}); err != nil {
		logger.LFromContext(ctx).Error("auth: persist reset password failed",
			zap.String("user_id", u.ID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to reset password, please try again later")
	}

	logger.Audit(logger.LFromContext(ctx), u.ID, auditActionPasswordReset, "user:"+u.ID, "success")
	return nil
}

// redisTokenStore（jwtx.TokenStore 的 Redis 实现）已迁至 internal/store/token_store.go
// （GC25：纯持久化组件归 store 层；本文件聚焦 AuthService 编排——凭证校验、
// 失败计数、审计、错误映射）。
