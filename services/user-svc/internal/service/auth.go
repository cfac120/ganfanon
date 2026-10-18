// Package service 是 user-svc 的业务服务层。
// 分层约定（实施计划 §4.2）：业务逻辑与事务编排只允许出现在本层；
// handler/grpc 入站薄壳只做参数绑定与错误码映射。
package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
)

// 审计 action（§4.2 审计日志约定，auth.go 负责 login/refresh/password_changed/logout）。
const (
	auditActionLogin           = "login"
	auditActionRefresh         = "refresh"
	auditActionPasswordChanged = "password_changed"
	auditActionLogout          = "logout"
)

// refresh 复用判定与状态机常量（J9 / J10 / GC36 / U24）。
const (
	// refreshReuseWindow = 60s（J9）：`used_at` 在此窗口内的复用视为同一设备的重试/并发刷新，
	// 返回 replaced_by 指向的同一条 token（不新发）；超过窗口判定为凭据泄露（J10 首次即吊销）。
	refreshReuseWindow = 60 * time.Second
	// refreshChainMaxHops 为 replaced_by 链回溯上限（J9 链式 rotation 回溯，防脏数据成环）。
	refreshChainMaxHops = 16
)

// dailyFailLimit 自然日输错密码锁定阈值（U5/U6）：登录与改密均为 5 次，
// 当天达到上限即锁定至次日零点（Redis 计数，键过期自然解锁）。
// 仅“邮箱不存在/密码错”计入——状态拒绝（禁用/待审核）不是密码错误，不计数；
// 对存在/不存在的邮箱行为一致，不破坏防枚举。降级策略为 fail-open：
// Redis 故障时仅记日志放行（与 token rotation 的 fail-closed 不同——限频组件
// 故障不应锁死全员登录；gateway IP 限流仍在线免底）。
const dailyFailLimit = 5

// loginFailKey 登录输错计数（按邮箱——登录入口唯一可用标识）。
func loginFailKey(email string) string { return "user:login_fail:" + email }

// pwdFailKey 改密输错计数（按 userID——改密在登录态下，认证身份可得）。
func pwdFailKey(userID string) string { return "user:pwd_fail:" + userID }

// AuthService 登录与令牌生命周期（U5/U6；refresh 侧按 U24 落地）。
type AuthService struct {
	store      store.Store      // MySQL 持久层（与 tokenStore 职责不同，勿混淆）
	tokenStore store.TokenStore // refresh 条目 / 反查键 / 吊销时间戳（Redis，U24）
	rdb        *redis.Client    // 自然日输错计数（与 tokenStore 同源 Redis，见 dailyFailLimit）
	secret     string           // J0：仅构造时从 viper.GetString("jwt.secret") 注入一次，禁止字面量
	// payloadCipher 是 J13 密文封装的复用装配体：在构造期派生一次 HKDF + AES-GCM，
	// 之后每次 rotation / 60s 窗口复用只做 nonce + Seal/Open（见 jwtx.PayloadCipher
	// 注释的实测数据）。派生失败（如空 secret）时为 nil，调用点回落到包级
	// Encrypt/DecryptRefreshPayload——两者错误语义完全一致，仅差派生开销，
	// 故不把「空 secret」升级为构造期 panic（那是 M4 中间件的职责，见其装配期 fail-fast）。
	payloadCipher *jwtx.PayloadCipher
	loc           *time.Location // 业务时区（"次日零点"解锁口径），缺省 time.Local
	withTx        TxFunc
}

// NewAuthService 组装 AuthService。tokenStore 传 store.NewRedisTokenStore 的返回值
// （store.TokenStore），不得传 MySQL Store——类型不匹配无法编译；rdb 与 tokenStore
// 通常同一 Redis 实例（不同职责不同 key，见 dailyFailLimit 注释）。
// `JWT_SECRET_PREV`（J12 前驱密钥）只用于**验签侧**（M4 中间件 / N2 握手），本服务
// 签发一律用当前密钥，故不注入。
// loc 可选：业务时区（L7——部署时区≠业务时区时"次日零点"解锁按业务口径），缺省 time.Local。
func NewAuthService(store store.Store, tokenStore store.TokenStore, rdb *redis.Client, secret string, withTx TxFunc, loc ...*time.Location) *AuthService {
	svc := &AuthService{
		store:      store,
		tokenStore: tokenStore,
		rdb:        rdb,
		secret:     secret,
		loc:        time.Local,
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

// --- 自然日输错计数（fail-open，Redis 故障仅记日志放行）---

// failLocked 当天输错次数是否已达上限（Redis 故障按未锁定处理，可用性优先）。
func (s *AuthService) failLocked(ctx context.Context, key string) bool {
	val, err := s.rdb.Get(ctx, key).Result()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			logger.LFromContext(ctx).Error("auth: read fail count failed", zap.String("key", key), zap.Error(err))
		}
		return false
	}
	n, _ := strconv.Atoi(val)
	return n >= dailyFailLimit
}

// recordFail 输错计 1 次；首次计数原子设置过期时刻为次日零点（自然日窗口，
// 到点键自动消失即解锁）。INCR 与 TTL 设置同一 Lua 脚本原子完成（H1：分开执行时
// TTL 设置失败/进程崩溃会留下无 TTL 键——计数永不回落，用户被永久锁定）。
func (s *AuthService) recordFail(ctx context.Context, key string) {
	ttl := time.Until(nextDayStart(time.Now().In(s.loc)))
	if _, err := incrWithFirstExpire(ctx, s.rdb, key, ttl); err != nil {
		logger.LFromContext(ctx).Error("auth: incr fail count failed", zap.String("key", key), zap.Error(err))
	}
}

// clearFail 成功后清零计数（否则正常用户昨日残留计数会累积误锁）。
func (s *AuthService) clearFail(ctx context.Context, key string) {
	if err := s.rdb.Del(ctx, key).Err(); err != nil {
		logger.LFromContext(ctx).Warn("auth: clear fail count failed", zap.String("key", key), zap.Error(err))
	}
}

// nextDayStart 返回 t 所在时区的次日零点（自然日口径；部署时区需与业务预期一致）。
func nextDayStart(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location()).AddDate(0, 0, 1)
}

// LoginTokens 登录成功返回的双 token 与首登改密标记（U5/U18）。
// json tag 即 REST 响应契约（登录/刷新共用 access_token/refresh_token 键名）。
type LoginTokens struct {
	AccessToken        string `json:"access_token"`
	RefreshToken       string `json:"refresh_token"`
	MustChangePassword bool   `json:"must_change_password"`
}

// Login 邮箱+密码登录（U5）：锁定检查 → 验证凭证 → 状态闸门 → 取角色 → 签发双 token。
// 邮箱不存在与密码错误返回同一 401 消息（防账号枚举；时序差异 MVP 可接受，不做恒定延时）。
func (s *AuthService) Login(ctx context.Context, email, password string) (*LoginTokens, error) {
	email = model.NormalizeEmail(email) // 与注册/存储同口径，否则大小写差异会绕过限频键与唯一匹配
	if s.failLocked(ctx, loginFailKey(email)) {
		s.auditLoginFailure(ctx, email)
		return nil, apperr.ErrRateLimitExceeded.WithMessage("too many incorrect password attempts today, please try again tomorrow")
	}
	u, err := s.store.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			s.recordFail(ctx, loginFailKey(email))
			s.auditLoginFailure(ctx, email)
			return nil, apperr.ErrUnauthorized.WithMessage("incorrect email or password")
		}
		return nil, fmt.Errorf("auth: get user by email: %w", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		s.recordFail(ctx, loginFailKey(email))
		s.auditLoginFailure(ctx, email)
		return nil, apperr.ErrUnauthorized.WithMessage("incorrect email or password")
	}
	// 状态闸门在凭证验证之后：未验密码前不泄漏账号状态（同样为防枚举）
	if u.Status == model.UserStatusDisabled {
		s.auditLoginFailure(ctx, email)
		return nil, apperr.ErrForbidden.WithMessage("account is disabled, please contact your administrator")
	}
	if u.Status == model.UserStatusPendingReview {
		s.auditLoginFailure(ctx, email)
		return nil, apperr.ErrForbidden.WithMessage("supplier account is under review, please wait for admin approval before signing in")
	}

	role := u.Role // 单角色模型：users.role 列随用户行直接带出，免二次查询

	access, err := jwtx.GenerateAccessToken(u.ID, role, u.RegionID, s.secret)
	if err != nil {
		return nil, fmt.Errorf("auth: generate access token: %w", err)
	}
	// refresh 为不透明串（J3）：生成后立即建条目（J13 密文封装）；建档失败一律不得下发
	// 不可用的 token（fail-closed → 503）。
	refresh, err := s.issueRefresh(ctx, u.ID, "")
	if err != nil {
		logger.LFromContext(ctx).Error("auth: issue refresh token failed",
			zap.String("user_id", u.ID), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}

	// 成功登录清零当日计数（若不清零，昨日/早前失败会累积误锁正常用户）
	s.clearFail(ctx, loginFailKey(email))
	logger.Audit(logger.LFromContext(ctx), u.ID, auditActionLogin, "user:"+u.ID, "success")
	return &LoginTokens{
		AccessToken:        access,
		RefreshToken:       refresh,
		MustChangePassword: u.MustChangePassword,
	}, nil
}

func (s *AuthService) auditLoginFailure(ctx context.Context, email string) {
	// 失败审计 WARN 级：不区分邮箱不存在/密码错误/状态拒绝，防审计日志反查账号
	// user_id/resource 传 Pseudonymize 伪匿名标识（L26）：无内部 UUID 可用（邮箱可能
	// 不存在），确定性哈希保住按账号聚合失败次数（U5 锁定统计）与跨时间关联；
	// 原始邮箱不进审计（GC46 / L21）。
	pseudo := logger.Pseudonymize(email)
	logger.AuditFailure(logger.LFromContext(ctx), pseudo, auditActionLogin, "user:"+pseudo, "failure")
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
// （fail-closed，绝不在 Redis 故障期间签发新 token）。
func (s *AuthService) Refresh(ctx context.Context, oldRefreshToken string) (string, string, error) {
	if oldRefreshToken == "" {
		return "", "", apperr.ErrUnauthorized.WithMessage("invalid refresh token")
	}
	oldHash := jwtx.HashRefreshToken(oldRefreshToken)
	userID, ok, err := s.tokenStore.LookupUser(ctx, oldHash)
	if err != nil {
		logger.LFromContext(ctx).Error("auth: refresh lookup failed", zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	if !ok {
		// J3：不存在即拒绝（被 RevokeAll 删除 / 从未签发 / 乱串均落此分支）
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

	newToken, newCipher, err := s.newRefreshMaterial()
	if err != nil {
		logger.LFromContext(ctx).Error("auth: generate refresh token failed",
			zap.String("user_id", userID), zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	newHash := jwtx.HashRefreshToken(newToken)
	now := time.Now()
	res, err := s.tokenStore.Rotate(ctx, userID, oldHash, newHash, newCipher, now)
	if err != nil {
		logger.LFromContext(ctx).Error("auth: rotate refresh token failed",
			zap.String("user_id", userID), zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}

	switch res.Outcome {
	case store.RotateRotated:
		return s.finishRefresh(ctx, u, newToken)
	case store.RotateMissing:
		return "", "", apperr.ErrUnauthorized.WithMessage("invalid refresh token")
	case store.RotateUsed:
		// 复用分支：继续下方窗口判定
	default:
		logger.LFromContext(ctx).Error("auth: unexpected rotate outcome",
			zap.String("user_id", userID), zap.String("outcome", string(res.Outcome)))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}

	if !res.HasUsedAt {
		// 脏数据（used_at 缺失）：不得判泄露（J9），按窗口内正常 rotation 降级新发
		return s.degradedRefresh(ctx, u, userID, oldHash, newToken, newCipher, now, "used_at missing")
	}
	if now.Sub(res.UsedAt) > refreshReuseWindow {
		return s.handleTokenLeak(ctx, userID, res)
	}
	token, ok := s.activeTokenInChain(ctx, userID, res.ReplacedBy)
	if !ok {
		// replaced_by 缺失 / 链断裂 / 整链无 active：降级新发（J9，不计异常）
		return s.degradedRefresh(ctx, u, userID, oldHash, newToken, newCipher, now,
			"replaced_by missing or chain broken")
	}
	// 窗口内复用：返回 replaced_by 链上 active 条目的同一条 token（不新发第三条）
	return s.finishRefresh(ctx, u, token)
}

// issueRefresh 生成不透明 refresh token（J3）、封装密文（J13）并建档（U24）；
// rotatedFrom 为空表示非 rotation 来源（登录新发）。
func (s *AuthService) issueRefresh(ctx context.Context, userID, rotatedFrom string) (string, error) {
	token, cipherText, err := s.newRefreshMaterial()
	if err != nil {
		return "", err
	}
	if err := s.tokenStore.Issue(ctx, userID, jwtx.HashRefreshToken(token), cipherText, rotatedFrom, time.Now()); err != nil {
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
// 优先走装配期派生好的 payloadCipher；其不可用（构造期派生失败，如空 secret）时
// 回落到包级函数——两者错误语义相同，仅差HKDF + AEAD 的派生开销。
// 明文属凭据材料：**禁止入日志**（GC46），调用方只能原样回传客户端。
func (s *AuthService) decryptRefreshPayload(ciphertext string) (string, error) {
	if s.payloadCipher != nil {
		return s.payloadCipher.Decrypt(ciphertext)
	}
	return jwtx.DecryptRefreshPayload(s.secret, ciphertext)
}

// finishRefresh 为既有活跃条目签发新的 access token 并落成功审计（refresh 值原样回传）。
func (s *AuthService) finishRefresh(ctx context.Context, u *model.User, refreshToken string) (string, string, error) {
	access, err := jwtx.GenerateAccessToken(u.ID, u.Role, u.RegionID, s.secret)
	if err != nil {
		return "", "", fmt.Errorf("auth: generate access token: %w", err)
	}
	logger.Audit(logger.LFromContext(ctx), u.ID, auditActionRefresh, "user:"+u.ID, "success")
	return access, refreshToken, nil
}

// activeTokenInChain 沿 `replaced_by` 链回溯到当前 active 条目并解出它的 token 明文（J9）：
// 窗口内的链式 rotation（token1 → token2 → token3 后复用 token1）必须返回 active 那一条。
// 链断裂 / 整链无 active / 密文不可解 → ok=false，由调用方降级新发。
func (s *AuthService) activeTokenInChain(ctx context.Context, userID, start string) (string, bool) {
	hash := start
	for hop := 0; hop < refreshChainMaxHops; hop++ {
		if hash == "" {
			return "", false
		}
		entry, ok, err := s.tokenStore.Entry(ctx, userID, hash)
		if err != nil {
			logger.LFromContext(ctx).Error("auth: read refresh chain entry failed",
				zap.String("user_id", userID), zap.Error(err))
			return "", false
		}
		if !ok {
			return "", false // 链断裂：replaced_by 指向的条目已不存在
		}
		switch entry.Status {
		case store.RefreshStatusActive:
			token, err := s.decryptRefreshPayload(entry.Payload)
			if err != nil {
				logger.LFromContext(ctx).Warn("auth: decrypt active refresh payload failed",
					zap.String("user_id", userID), zap.Error(err))
				return "", false
			}
			return token, true
		case store.RefreshStatusUsed:
			hash = entry.ReplacedBy
		default:
			return "", false // 脏数据（状态不在 active / used 两态内）
		}
	}
	return "", false // 超过回溯上限（异常长链 / 成环），按链断裂降级
}

// degradedRefresh 降级路径（J9：链断裂或脏数据）：按窗口内正常 rotation 新发 + WARN + 审计，
// 不计异常、不吊销。旧条目回填 `replaced_by`（已有 `used_at` 不覆盖）。
func (s *AuthService) degradedRefresh(ctx context.Context, u *model.User, userID, oldHash, newToken, newCipher string, now time.Time, reason string) (string, string, error) {
	logger.LFromContext(ctx).Warn("auth: refresh reuse degraded to new issue",
		zap.String("user_id", userID), zap.String("reason", reason))
	if err := s.tokenStore.Reissue(ctx, userID, oldHash, jwtx.HashRefreshToken(newToken), newCipher, now); err != nil {
		logger.LFromContext(ctx).Error("auth: reissue refresh token failed",
			zap.String("user_id", userID), zap.Error(err))
		return "", "", apperr.ErrServiceUnavailable.WithMessage("token service is unavailable")
	}
	logger.Audit(logger.LFromContext(ctx), userID, auditActionRefresh, "user:"+userID, "reuse_detected")
	return s.finishRefresh(ctx, u, newToken)
}

// handleTokenLeak 处置超过窗口的复用（J9 / J10）：WARN + `refresh_token_reuse_total` 递增 +
// 首次判定即 `RevokeAll`（不设累计阈值）+ 审计（result=reuse_detected），随后 401。
func (s *AuthService) handleTokenLeak(ctx context.Context, userID string, res store.RotateResult) (string, string, error) {
	jwtx.RefreshTokenReuseTotal.Inc()
	logger.LFromContext(ctx).Warn("auth: refresh token reused beyond window, possible token theft",
		zap.String("user_id", userID), zap.Time("used_at", res.UsedAt))
	if err := s.tokenStore.RevokeAll(ctx, userID); err != nil {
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
	// 新密码强度/长度先于一切凭证校验：弱/超长输入直接 400，不落失败计数（不是旧密码错误）
	if !model.ValidPassword(newPassword) {
		return apperr.ErrInvalidParam.WithMessage("password too weak: at least 8 characters containing letters and digits")
	}
	if len(newPassword) > 72 { // bcrypt 截断上限，与注册/员工创建同款显式拒绝（不得静默截断）
		return apperr.ErrInvalidParam.WithMessage("password is too long (72 bytes max)")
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
			return apperr.ErrUnauthorized.WithMessage("incorrect old password")
		}
		return fmt.Errorf("auth: get user by id: %w", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(oldPassword)) != nil {
		s.recordFail(ctx, pwdFailKey(userID))
		s.auditPasswordFailure(ctx, userID)
		return apperr.ErrUnauthorized.WithMessage("incorrect old password")
	}

	if err := s.tokenStore.RevokeAll(ctx, userID); err != nil {
		logger.LFromContext(ctx).Error("auth: revoke all before password change failed",
			zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to revoke session, please try again later")
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		// 防御性兜底：长度已前置拦截，此处仅能是入参异常——客户端错误不得归 5xx
		return apperr.ErrInvalidParam.WithMessage("password is too long (72 bytes max)")
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		return s.store.UpdatePasswordTx(ctx, tx, userID, string(newHash))
	}); err != nil {
		// 混合不一致边界：Redis 已写 revoked_at 但 DB 未更新——用户旧密码仍可登录
		// 但全部会话已失效，重试改密可恢复（注释声明，无需人工介入）
		logger.LFromContext(ctx).Error("auth: persist new password failed",
			zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to update password, please try again later")
	}

	// 成功改密清零当日输错计数
	s.clearFail(ctx, pwdFailKey(userID))
	logger.Audit(logger.LFromContext(ctx), userID, auditActionPasswordChanged, "user:"+userID, "success")
	return nil
}

func (s *AuthService) auditPasswordFailure(ctx context.Context, userID string) {
	logger.AuditFailure(logger.LFromContext(ctx), userID, auditActionPasswordChanged, "user:"+userID, "failure")
}

// Logout 登出（U6，全角色可用）：吊销该用户全部 refresh token，无需传 token。
// Redis 失败 503（客户端本地 token 清理由前端完成，服务端尽力吊销）。
func (s *AuthService) Logout(ctx context.Context, userID string) error {
	if err := s.tokenStore.RevokeAll(ctx, userID); err != nil {
		logger.LFromContext(ctx).Error("auth: logout revoke failed",
			zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to log out, please try again later")
	}
	logger.Audit(logger.LFromContext(ctx), userID, auditActionLogout, "user:"+userID, "success")
	return nil
}

// redisTokenStore（jwtx.TokenStore 的 Redis 实现）已迁至 internal/store/token_store.go
// （GC25：纯持久化组件归 store 层；本文件聚焦 AuthService 编排——凭证校验、
// 失败计数、审计、错误映射）。
