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

// 异常检测参数（J10）：同一用户 5min 内 >3 次已用 token 尝试触发吊销全部。
// 进程内计数的副本限制已在 jwtx.AnomalyDetector 注释声明。
const (
	anomalyWindow    = 5 * time.Minute
	anomalyThreshold = 3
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

// AuthService 登录与令牌生命周期（实施计划 §4.2 U5/U6）。
type AuthService struct {
	store      store.Store     // MySQL 持久层（与 tokenStore 职责不同，勿混淆）
	tokenStore jwtx.TokenStore // refresh 轮换/吊销（Redis）
	rdb        *redis.Client   // 自然日输错计数（与 tokenStore 同源 Redis，见 dailyFailLimit）
	detector   *jwtx.AnomalyDetector
	secret     string         // J0：仅构造时从 viper.GetString("jwt.secret") 注入一次，禁止字面量
	loc        *time.Location // 业务时区（"次日零点"解锁口径），缺省 time.Local
	withTx     TxFunc
}

// NewAuthService 组装 AuthService。tokenStore 传 jwtx.TokenStore 实现
// （NewRedisTokenStore），不得传 MySQL Store——类型不匹配无法编译；
// rdb 与 tokenStore 通常同一 Redis 实例（不同职责不同 key，见 dailyFailLimit 注释）。
// loc 可选：业务时区（L7——部署时区≠业务时区时"次日零点"解锁按业务口径），缺省 time.Local。
func NewAuthService(store store.Store, tokenStore jwtx.TokenStore, rdb *redis.Client, secret string, withTx TxFunc, loc ...*time.Location) *AuthService {
	svc := &AuthService{
		store:      store,
		tokenStore: tokenStore,
		rdb:        rdb,
		detector:   jwtx.NewAnomalyDetector(anomalyWindow, anomalyThreshold),
		secret:     secret,
		loc:        time.Local,
		withTx:     withTx,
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
		return nil, apperr.ErrRateLimitExceeded.WithMessage("密码错误次数已达今日上限，请明日再试")
	}
	u, err := s.store.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			s.recordFail(ctx, loginFailKey(email))
			s.auditLoginFailure(ctx, email)
			return nil, apperr.ErrUnauthorized.WithMessage("邮箱或密码错误")
		}
		return nil, fmt.Errorf("auth: get user by email: %w", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		s.recordFail(ctx, loginFailKey(email))
		s.auditLoginFailure(ctx, email)
		return nil, apperr.ErrUnauthorized.WithMessage("邮箱或密码错误")
	}
	// 状态闸门在凭证验证之后：未验密码前不泄漏账号状态（同样为防枚举）
	if u.Status == model.UserStatusDisabled {
		s.auditLoginFailure(ctx, email)
		return nil, apperr.ErrForbidden.WithMessage("账号已禁用")
	}
	if u.Status == model.UserStatusPendingReview {
		s.auditLoginFailure(ctx, email)
		return nil, apperr.ErrForbidden.WithMessage("供应商账户审核中，请等待管理员审核通过后登录")
	}

	role := u.Role // 单角色模型：users.role 列随用户行直接带出，免二次查询

	access, err := jwtx.GenerateAccessToken(u.ID, role, s.secret)
	if err != nil {
		return nil, fmt.Errorf("auth: generate access token: %w", err)
	}
	refresh, err := jwtx.GenerateRefreshToken(u.ID, role, s.secret)
	if err != nil {
		return nil, fmt.Errorf("auth: generate refresh token: %w", err)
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
	logger.AuditFailure(logger.LFromContext(ctx), email, auditActionLogin, "user:"+email, "failure")
}

// Refresh 刷新 token（U6 rotation）：委托 jwtx.RotateRefreshToken 完成验证、
// 原子标记已用与异常检测，成功返回新双 token。token 无效/复用/已吊销/过期均 401
// （不区分具体原因，避免向攻击者泄漏状态）；token store 不可用 503（fail-closed，
// 绝不在 Redis 故障期间签发新 token）。
func (s *AuthService) Refresh(ctx context.Context, oldRefreshToken string) (string, string, error) {
	// claims 由 RotateRefreshToken 直接返回（成功路径免二次验签——二次验签失败会
	// 丢弃已签发的新 token，客户端重试遇复用 401）
	access, refresh, claims, err := jwtx.RotateRefreshToken(ctx, s.tokenStore, s.detector, oldRefreshToken, s.secret)
	if err != nil {
		switch {
		case errors.Is(err, jwtx.ErrAnomalyDetected):
			logger.LFromContext(ctx).Warn("auth: refresh anomaly detected, all tokens revoked",
				zap.Error(err))
			return "", "", apperr.ErrUnauthorized.WithMessage("refresh token 无效")
		case errors.Is(err, jwtx.ErrTokenReused),
			errors.Is(err, jwtx.ErrTokenRevoked),
			errors.Is(err, jwtx.ErrTokenExpired),
			errors.Is(err, jwtx.ErrTokenTypeMismatch),
			errors.Is(err, jwtx.ErrTokenInvalidSignature),
			errors.Is(err, jwtx.ErrTokenMalformed):
			// 含算法不符/格式错等客户端伪造输入——一律 401，不落入 503 分支
			return "", "", apperr.ErrUnauthorized.WithMessage("refresh token 无效")
		default:
			// 仅 token store 等基础设施故障（"check token revocation failed" 等包装）归 503
			return "", "", apperr.ErrServiceUnavailable.WithMessage("token 服务不可用")
		}
	}

	logger.Audit(logger.LFromContext(ctx), claims.UserID, auditActionRefresh, "user:"+claims.UserID, "success")
	return access, refresh, nil
}

// ChangePassword 改密（U6）：验旧密码 → 先吊销全部 refresh token（fail-closed）→
// 新 hash 落库（事务内 password_hash 覆盖 + must_change_password 置 0）。
// 时序为"先吊销后落库"：吊销失败直接 503 且不落新 hash——旧密码仍有效可重试；
// 反向时序若落库后吊销失败，旧会话 refresh token 将存活至 7d，改密安全意义落空。
func (s *AuthService) ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error {
	// 新密码强度/长度先于一切凭证校验：弱/超长输入直接 400，不落失败计数（不是旧密码错误）
	if !model.ValidPassword(newPassword) {
		return apperr.ErrInvalidParam.WithMessage("密码强度不足：至少 8 位且含字母与数字")
	}
	if len(newPassword) > 72 { // bcrypt 截断上限，与注册/员工创建同款显式拒绝（不得静默截断）
		return apperr.ErrInvalidParam.WithMessage("密码过长（最多 72 字节）")
	}
	if s.failLocked(ctx, pwdFailKey(userID)) {
		s.auditPasswordFailure(ctx, userID)
		return apperr.ErrRateLimitExceeded.WithMessage("密码错误次数已达今日上限，请明日再试")
	}
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			// 与旧密码错误同口径（凭证视角），不泄漏账号存在性
			s.recordFail(ctx, pwdFailKey(userID))
			s.auditPasswordFailure(ctx, userID)
			return apperr.ErrUnauthorized.WithMessage("旧密码错误")
		}
		return fmt.Errorf("auth: get user by id: %w", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(oldPassword)) != nil {
		s.recordFail(ctx, pwdFailKey(userID))
		s.auditPasswordFailure(ctx, userID)
		return apperr.ErrUnauthorized.WithMessage("旧密码错误")
	}

	if err := s.tokenStore.RevokeAll(ctx, userID); err != nil {
		logger.LFromContext(ctx).Error("auth: revoke all before password change failed",
			zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("会话吊销失败，请稍后重试")
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		// 防御性兜底：长度已前置拦截，此处仅能是入参异常——客户端错误不得归 5xx
		return apperr.ErrInvalidParam.WithMessage("密码过长（最多 72 字节）")
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		return s.store.UpdatePasswordTx(ctx, tx, userID, string(newHash))
	}); err != nil {
		// 混合不一致边界：Redis 已写 revoked_at 但 DB 未更新——用户旧密码仍可登录
		// 但全部会话已失效，重试改密可恢复（注释声明，无需人工介入）
		logger.LFromContext(ctx).Error("auth: persist new password failed",
			zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("密码更新失败，请稍后重试")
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
		return apperr.ErrServiceUnavailable.WithMessage("登出失败，请稍后重试")
	}
	logger.Audit(logger.LFromContext(ctx), userID, auditActionLogout, "user:"+userID, "success")
	return nil
}

// redisTokenStore（jwtx.TokenStore 的 Redis 实现）已迁至 internal/store/token_store.go
// （GC25：纯持久化组件归 store 层；本文件聚焦 AuthService 编排——凭证校验、
// 失败计数、审计、错误映射）。
