package service_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/crypto/bcrypt"
)

// 测试约定：tokenStore（redisTokenStore）经真实 Redis（miniredis）参与流程，
// 但不重复测试其组件级行为（key 格式/TTL 等）；store 用接口 mock，
// 聚焦 AuthService 的编排逻辑：凭证校验/状态闸门/错误映射/审计/时序。

const (
	testJWTSecret = "test-jwt-secret-not-for-prod"
	testPassword  = "Passw0rd123"
	testUserID    = "U-001"
	testEmail     = "buyer@example.com"
)

// testPasswordHash 全测试共享一份 bcrypt hash（MinCost 加速，验证逻辑与 cost 无关）。
var testPasswordHash, _ = bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)

// --- mock store ---

// authStore 仅覆写 AuthService 用到的 4 个方法（未覆写方法被调用即 panic）。
type authStore struct {
	store.Store

	byEmail   map[string]*model.User
	byID      map[string]*model.User
	byIDErr   error
	updateErr error
	updated   map[string]string // userID → 落库的新 hash
	onUpdate  func(userID, newHash string)
}

func (m *authStore) GetUserByEmail(_ context.Context, email string) (*model.User, error) {
	u, ok := m.byEmail[email]
	if !ok {
		return nil, model.ErrUserNotFound
	}
	return u, nil
}

func (m *authStore) GetUserByID(_ context.Context, userID string) (*model.User, error) {
	if m.byIDErr != nil {
		return nil, m.byIDErr
	}
	u, ok := m.byID[userID]
	if !ok {
		return nil, model.ErrUserNotFound
	}
	return u, nil
}

func (m *authStore) UpdatePasswordTx(_ context.Context, _ *sql.Tx, userID, newHash string) error {
	if m.updateErr != nil {
		return m.updateErr
	}
	if m.onUpdate != nil {
		m.onUpdate(userID, newHash)
	}
	if m.updated == nil {
		m.updated = map[string]string{}
	}
	m.updated[userID] = newHash
	return nil
}

// --- 测试助手 ---

// fakeTx 直接执行事务闭包（tx 传 nil），不拖入真实 DB。
func fakeTx(ctx context.Context, fn func(tx *sql.Tx) error) error { return fn(nil) }

// newAuthSvc 用真实 Redis tokenStore 组装被测服务。
func newAuthSvc(t *testing.T, st store.Store) (*service.AuthService, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return service.NewAuthService(st, store.NewRedisTokenStore(rdb), rdb, testJWTSecret, fakeTx), rdb
}

// activeUser 构造指定状态的测试用户（密码 hash 共享，默认 customer 角色）。
func activeUser(id, email, status string) *model.User {
	return &model.User{
		ID:           id,
		Email:        email,
		Name:         id,
		PasswordHash: string(testPasswordHash),
		Language:     model.LanguageEnglish,
		Role:         model.RoleCustomer,
		Status:       status,
	}
}

// loginOK 便捷登录并要求成功。
func loginOK(t *testing.T, svc *service.AuthService, email string) *service.LoginTokens {
	t.Helper()
	tokens, err := svc.Login(t.Context(), email, testPassword)
	require.NoError(t, err)
	require.NotEmpty(t, tokens.AccessToken)
	require.NotEmpty(t, tokens.RefreshToken)
	return tokens
}

// requireAudit 断言存在一条指定 action/user_id/result 的审计记录
// （成功走 info 级 "audit"，失败走 WARN 级 "audit_failure"）。
func requireAudit(t *testing.T, recorded *observer.ObservedLogs, action, userID, result string) {
	t.Helper()
	msg := "audit"
	if result == "failure" {
		msg = "audit_failure"
	}
	for _, e := range recorded.FilterMessage(msg).All() {
		f := e.ContextMap()
		if f["action"] == action && f["user_id"] == userID && f["result"] == result {
			return
		}
	}
	t.Fatalf("缺少审计记录: action=%s user_id=%s result=%s", action, userID, result)
}

// revokedAtRedisKey 与实现保持一致（键名即契约）。
func revokedAtRedisKey(userID string) string { return "user:revoked_at:" + userID }

func loginFailRedisKey(email string) string { return "user:login_fail:" + email }
func pwdFailRedisKey(userID string) string  { return "user:pwd_fail:" + userID }

// --- Login（U5）---

func TestLogin_Success(t *testing.T) {
	recorded := newObserverLogger(t)
	st := &authStore{
		byEmail: map[string]*model.User{
			testEmail: {ID: testUserID, Email: testEmail, PasswordHash: string(testPasswordHash), Role: model.RoleSales, Status: model.UserStatusActive, MustChangePassword: true},
		},
	}
	svc, _ := newAuthSvc(t, st)

	tokens := loginOK(t, svc, testEmail)

	// access token 可验证且 claims 正确
	claims, err := jwtx.ValidateAccessToken(tokens.AccessToken, testJWTSecret)
	require.NoError(t, err)
	assert.Equal(t, testUserID, claims.UserID)
	assert.Equal(t, model.RoleSales, claims.Role)
	// 首登改密标记透传（U18 员工账号强制改密）
	assert.True(t, tokens.MustChangePassword)

	requireAudit(t, recorded, "login", testUserID, "success")
}

func TestLogin_WrongPassword(t *testing.T) {
	// 邮箱不存在与密码错误必须返回同一消息（防账号枚举）
	st := &authStore{
		byEmail: map[string]*model.User{
			testEmail: {ID: testUserID, Email: testEmail, PasswordHash: string(testPasswordHash), Status: model.UserStatusActive},
		},
	}

	t.Run("密码错误", func(t *testing.T) {
		recorded := newObserverLogger(t)
		svc, _ := newAuthSvc(t, st)
		_, err := svc.Login(t.Context(), testEmail, "WrongPass1")
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "邮箱或密码错误")
		// 失败审计 WARN 级，user_id 承载邮箱（此时未通过认证）
		requireAudit(t, recorded, "login", testEmail, "failure")
	})

	t.Run("邮箱不存在-消息一致", func(t *testing.T) {
		recorded := newObserverLogger(t)
		svc, _ := newAuthSvc(t, st)
		_, err := svc.Login(t.Context(), "nobody@example.com", testPassword)
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "邮箱或密码错误")
		requireAudit(t, recorded, "login", "nobody@example.com", "failure")
	})
}

func TestLogin_ForbiddenStatus(t *testing.T) {
	st := &authStore{
		byEmail: map[string]*model.User{
			"disabled@example.com": {ID: "U-D", Email: "disabled@example.com", PasswordHash: string(testPasswordHash), Status: model.UserStatusDisabled},
			"pending@example.com":  {ID: "U-P", Email: "pending@example.com", PasswordHash: string(testPasswordHash), Status: model.UserStatusPendingReview},
		},
	}

	t.Run("禁用账号403", func(t *testing.T) {
		recorded := newObserverLogger(t)
		svc, _ := newAuthSvc(t, st)
		_, err := svc.Login(t.Context(), "disabled@example.com", testPassword)
		assertAppErr(t, err, apperr.ErrForbidden.Code, "账号已禁用")
		requireAudit(t, recorded, "login", "disabled@example.com", "failure")
	})

	t.Run("供应商待审核403", func(t *testing.T) {
		recorded := newObserverLogger(t)
		svc, _ := newAuthSvc(t, st)
		_, err := svc.Login(t.Context(), "pending@example.com", testPassword)
		var appErr *apperr.AppError
		require.ErrorAs(t, err, &appErr)
		assert.Equal(t, apperr.ErrForbidden.Code, appErr.Code)
		assert.Contains(t, appErr.Message, "审核")
		requireAudit(t, recorded, "login", "pending@example.com", "failure")
	})
}

// --- Refresh（U6 rotation）---

func TestRefresh_Rotation(t *testing.T) {
	recorded := newObserverLogger(t)
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}
	svc, _ := newAuthSvc(t, st)
	tokens := loginOK(t, svc, testEmail)

	access, refresh, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)
	assert.NotEmpty(t, access)
	assert.NotEmpty(t, refresh)
	assert.NotEqual(t, tokens.RefreshToken, refresh, "rotation 必须签发新 refresh token")

	// 新 access claims 保持身份
	claims, err := jwtx.ValidateAccessToken(access, testJWTSecret)
	require.NoError(t, err)
	assert.Equal(t, testUserID, claims.UserID)

	// 旧 token 已被标记使用：再刷 401（reuse 检测，J8/J9）
	_, _, err = svc.Refresh(t.Context(), tokens.RefreshToken)
	assertAppErr(t, err, apperr.ErrUnauthorized.Code)

	requireAudit(t, recorded, "refresh", testUserID, "success")
}

func TestRefresh_InvalidToken(t *testing.T) {
	svc, _ := newAuthSvc(t, &authStore{})

	t.Run("过期token", func(t *testing.T) {
		newObserverLogger(t)
		_, _, err := svc.Refresh(t.Context(), expiredRefreshToken(testUserID, model.RoleCustomer))
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)
	})

	t.Run("access token 误用", func(t *testing.T) {
		newObserverLogger(t)
		access, err := jwtx.GenerateAccessToken(testUserID, model.RoleCustomer, testJWTSecret)
		require.NoError(t, err)
		_, _, err = svc.Refresh(t.Context(), access)
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)
	})

	t.Run("签名伪造", func(t *testing.T) {
		newObserverLogger(t)
		forged, err := jwtx.GenerateRefreshToken(testUserID, model.RoleCustomer, "wrong-secret")
		require.NoError(t, err)
		_, _, err = svc.Refresh(t.Context(), forged)
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)
	})

	t.Run("乱串", func(t *testing.T) {
		newObserverLogger(t)
		_, _, err := svc.Refresh(t.Context(), "not-a-jwt")
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)
	})
}

func TestRefresh_StoreDown(t *testing.T) {
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}

	// fail-closed 两路径分别注入：RevokedAt（get）与 MarkUsedIfAbsent（setnx 语义
	// 由 SET ... PX 承载，go-redis 带过期时间的 SetNX 下发命令名为 set）
	for _, cmd := range []string{"get", "set"} {
		t.Run(cmd+"失败-503", func(t *testing.T) {
			newObserverLogger(t)
			mr := miniredis.RunT(t)
			rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = rdb.Close() })
			rdb.AddHook(failCmdHook{names: map[string]bool{cmd: true}})

			svc := service.NewAuthService(st, store.NewRedisTokenStore(rdb), rdb, testJWTSecret, fakeTx)
			// get 路径在标记前查询吊销时间；set 路径需先通过 get——两命令不同时挂
			refresh, err := jwtx.GenerateRefreshToken(testUserID, model.RoleCustomer, testJWTSecret)
			require.NoError(t, err)

			_, _, err = svc.Refresh(t.Context(), refresh)
			assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "token 服务不可用")
		})
	}
}

func TestRefresh_AnomalyRevokesAll(t *testing.T) {
	newObserverLogger(t)
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}
	svc, rdb := newAuthSvc(t, st)
	tokens := loginOK(t, svc, testEmail)

	// 正常轮换一次：受害者（合法用户）持有新 token，旧 token 落入攻击者手中
	_, victimRefresh, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)

	// 攻击者重放旧 token：阈值 3（auth.go anomalyThreshold）内逐次拒绝（reuse），
	// 第 4 次（>3）触发异常吊销
	for i := 1; i <= 3; i++ {
		_, _, err := svc.Refresh(t.Context(), tokens.RefreshToken)
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)
		t.Logf("第 %d 次重放按 reuse 拒绝", i)
	}
	_, _, err = svc.Refresh(t.Context(), tokens.RefreshToken)
	assertAppErr(t, err, apperr.ErrUnauthorized.Code, "refresh token 无效")

	// 吊销已落 Redis（revoked_at 时间戳）
	assert.Equal(t, int64(1), rdb.Exists(t.Context(), revokedAtRedisKey(testUserID)).Val())

	// 受害者持有的活 token（Redis 中无任何 key）刷新 → 401（J10 活 token 同样失效）
	_, _, err = svc.Refresh(t.Context(), victimRefresh)
	assertAppErr(t, err, apperr.ErrUnauthorized.Code)

	// 攻击者继续重放被盗 token → 仍 401（吊销时刻检查先行，不得"解封"）
	_, _, err = svc.Refresh(t.Context(), tokens.RefreshToken)
	assertAppErr(t, err, apperr.ErrUnauthorized.Code)
}

// --- ChangePassword（U6 fail-closed 时序）---

func TestChangePassword(t *testing.T) {
	t.Run("成功-先吊销后落库", func(t *testing.T) {
		recorded := newObserverLogger(t)
		var rdb *redis.Client // onUpdate 闭包引用，newAuthSvc 后赋值
		st := &authStore{
			byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
			byID:    map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
			onUpdate: func(userID, _ string) {
				// fail-closed 时序断言：UpdatePasswordTx 被调时吊销时间戳必须已写入
				assert.Equal(t, int64(1), rdb.Exists(t.Context(), revokedAtRedisKey(userID)).Val(),
					"改密落库前必须已完成全部会话吊销")
			},
		}
		var svc *service.AuthService
		svc, rdb = newAuthSvc(t, st)
		tokens := loginOK(t, svc, testEmail)

		require.NoError(t, svc.ChangePassword(t.Context(), testUserID, testPassword, "NewPass456"))

		// 新 hash 已落库且可与旧 hash 区分
		require.NotEqual(t, string(testPasswordHash), st.updated[testUserID])
		assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(st.updated[testUserID]), []byte("NewPass456")))

		// 旧 refresh token 立即失效（活 token 无 key，靠 revoked_at 时间戳拦截）
		_, _, err := svc.Refresh(t.Context(), tokens.RefreshToken)
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)

		requireAudit(t, recorded, "password_changed", testUserID, "success")
	})

	t.Run("旧密码错误", func(t *testing.T) {
		recorded := newObserverLogger(t)
		st := &authStore{
			byID: map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
		}
		svc, rdb := newAuthSvc(t, st)

		err := svc.ChangePassword(t.Context(), testUserID, "WrongOld1", "NewPass456")
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "旧密码错误")

		// 不得吊销会话、不得落库
		assert.Equal(t, int64(0), rdb.Exists(t.Context(), revokedAtRedisKey(testUserID)).Val())
		assert.Empty(t, st.updated)
		requireAudit(t, recorded, "password_changed", testUserID, "failure")
	})
}

func TestChangePassword_RevokeFails(t *testing.T) {
	newObserverLogger(t)
	st := &authStore{
		byID: map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rdb.AddHook(failCmdHook{names: map[string]bool{"set": true}})

	svc := service.NewAuthService(st, store.NewRedisTokenStore(rdb), rdb, testJWTSecret, fakeTx)

	err := svc.ChangePassword(t.Context(), testUserID, testPassword, "NewPass456")
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "会话吊销失败，请稍后重试")

	// fail-closed：吊销失败时新 hash 绝不落库（旧密码仍有效，用户可重试）
	assert.Empty(t, st.updated, "吊销失败不得落新 hash")
}

func TestChangePassword_UpdateFails(t *testing.T) {
	newObserverLogger(t)
	dbDown := errors.New("db down")
	st := &authStore{
		byID:      map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
		updateErr: dbDown,
	}
	svc, rdb := newAuthSvc(t, st)

	err := svc.ChangePassword(t.Context(), testUserID, testPassword, "NewPass456")
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "密码更新失败，请稍后重试")

	// 混合不一致边界（注释声明）：吊销已生效但 DB 未更新——全部会话失效、
	// 旧密码仍可登录，重试改密可恢复，无需人工介入
	assert.Equal(t, int64(1), rdb.Exists(t.Context(), revokedAtRedisKey(testUserID)).Val())
}

// --- Logout（U6）---

func TestLogout(t *testing.T) {
	t.Run("成功-吊销全部会话", func(t *testing.T) {
		recorded := newObserverLogger(t)
		st := &authStore{
			byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
		}
		svc, rdb := newAuthSvc(t, st)
		tokens := loginOK(t, svc, testEmail)

		require.NoError(t, svc.Logout(t.Context(), testUserID))
		assert.Equal(t, int64(1), rdb.Exists(t.Context(), revokedAtRedisKey(testUserID)).Val())

		// 登出后 refresh 语义同改密：吊销时刻之前的 token 全部失效
		_, _, err := svc.Refresh(t.Context(), tokens.RefreshToken)
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)

		requireAudit(t, recorded, "logout", testUserID, "success")
	})

	t.Run("redis故障-503", func(t *testing.T) {
		newObserverLogger(t)
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		rdb.AddHook(failCmdHook{names: map[string]bool{"set": true}})

		svc := service.NewAuthService(&authStore{}, store.NewRedisTokenStore(rdb), rdb, testJWTSecret, fakeTx)
		err := svc.Logout(t.Context(), testUserID)
		assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	})
}

// TestLogin_FailCountTTLSetOnce 计数键 TTL 仅在首次计数时原子设置（H1 修复）：
// 后续失败不得重置 TTL——若重置，攻击者可在临近零点前重放失败把解锁时间推后；
// 且任何时刻键都必须有 TTL（无 TTL 将永久锁定）。
// 注：miniredis 模拟时钟不随真实时间推进（墙钟 sleep 无法让 TTL 递减，
// 两次读落在同秒即相等——审查 M5 假失败根因），须用 FastForward 推进。
func TestLogin_FailCountTTLSetOnce(t *testing.T) {
	newObserverLogger(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	svc := service.NewAuthService(&authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}, store.NewRedisTokenStore(rdb), rdb, testJWTSecret, fakeTx)

	_, err := svc.Login(t.Context(), testEmail, "WrongPass1")
	assertAppErr(t, err, apperr.ErrUnauthorized.Code)

	ttl1, err := rdb.TTL(t.Context(), loginFailRedisKey(testEmail)).Result()
	require.NoError(t, err)
	require.Greater(t, ttl1, time.Duration(0), "首次失败必须设置 TTL")

	// 后续失败不得重置 TTL（若重设，ttl2 会回到 ~24h 而大于 ttl1）
	mr.FastForward(2 * time.Second)
	_, err = svc.Login(t.Context(), testEmail, "WrongPass1")
	assertAppErr(t, err, apperr.ErrUnauthorized.Code)
	ttl2, err := rdb.TTL(t.Context(), loginFailRedisKey(testEmail)).Result()
	require.NoError(t, err)
	assert.Less(t, ttl2, ttl1, "第二次失败不得重置 TTL（应随时间递减而非重设）")
}

// TestLogin_FailCountTTL_UsesBusinessLocation 业务时区注入（L7）：
// "次日零点"按注入时区（UTC+8）计算，TTL ≈ 距该时区次日零点。
func TestLogin_FailCountTTL_UsesBusinessLocation(t *testing.T) {
	newObserverLogger(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	loc := time.FixedZone("CST", 8*3600)
	svc := service.NewAuthService(&authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}, store.NewRedisTokenStore(rdb), rdb, testJWTSecret, fakeTx, loc)

	_, err := svc.Login(t.Context(), testEmail, "WrongPass1")
	assertAppErr(t, err, apperr.ErrUnauthorized.Code)

	ttl, err := rdb.TTL(t.Context(), loginFailRedisKey(testEmail)).Result()
	require.NoError(t, err)
	now := time.Now().In(loc)
	want := time.Until(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1))
	assert.InDelta(t, want.Seconds(), ttl.Seconds(), 2, "TTL 应为注入时区的次日零点（±2s）")
}

// --- 自然日输错锁定（U5/U6 dailyFailLimit，登录/改密均 5 次）---

func TestLogin_DailyFailLockout(t *testing.T) {
	newStore := func() *authStore {
		return &authStore{
			byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
		}
	}

	t.Run("错满5次后正确密码也拒-429", func(t *testing.T) {
		recorded := newObserverLogger(t)
		svc, rdb := newAuthSvc(t, newStore())
		for i := 0; i < 5; i++ {
			_, err := svc.Login(t.Context(), testEmail, "WrongPass1")
			assertAppErr(t, err, apperr.ErrUnauthorized.Code, "邮箱或密码错误")
		}

		// 锁定闸门先于凭证校验：密码正确也被拒
		_, err := svc.Login(t.Context(), testEmail, testPassword)
		assertAppErr(t, err, apperr.ErrRateLimitExceeded.Code, "密码错误次数已达今日上限，请明日再试")

		// 计数键 TTL 指向次日零点（自然日窗口：0 < TTL ≤ 24h，到点自动解锁）
		ttl, err := rdb.TTL(t.Context(), loginFailRedisKey(testEmail)).Result()
		require.NoError(t, err)
		assert.Greater(t, ttl, time.Duration(0))
		assert.LessOrEqual(t, ttl, 24*time.Hour)
		requireAudit(t, recorded, "login", testEmail, "failure")
	})

	t.Run("登录成功清零计数", func(t *testing.T) {
		newObserverLogger(t)
		svc, rdb := newAuthSvc(t, newStore())
		for i := 0; i < 2; i++ {
			_, err := svc.Login(t.Context(), testEmail, "WrongPass1")
			assertAppErr(t, err, apperr.ErrUnauthorized.Code)
		}
		loginOK(t, svc, testEmail)
		assert.Equal(t, int64(0), rdb.Exists(t.Context(), loginFailRedisKey(testEmail)).Val(), "成功后计数应清零")

		// 清零后再错从 1 重新计，不残留误锁
		_, err := svc.Login(t.Context(), testEmail, "WrongPass1")
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "邮箱或密码错误")
	})

	t.Run("邮箱不存在同样计数-防枚举一致", func(t *testing.T) {
		newObserverLogger(t)
		svc, rdb := newAuthSvc(t, newStore())
		for i := 0; i < 5; i++ {
			_, err := svc.Login(t.Context(), "nobody@example.com", testPassword)
			assertAppErr(t, err, apperr.ErrUnauthorized.Code)
		}
		assert.Equal(t, "5", rdb.Get(t.Context(), loginFailRedisKey("nobody@example.com")).Val())
	})

	t.Run("状态拒绝不计数", func(t *testing.T) {
		newObserverLogger(t)
		st := &authStore{
			byEmail: map[string]*model.User{"disabled@example.com": activeUser("U-D", "disabled@example.com", model.UserStatusDisabled)},
		}
		svc, rdb := newAuthSvc(t, st)
		for i := 0; i < 6; i++ {
			_, err := svc.Login(t.Context(), "disabled@example.com", testPassword)
			assertAppErr(t, err, apperr.ErrForbidden.Code, "账号已禁用")
		}
		assert.Equal(t, int64(0), rdb.Exists(t.Context(), loginFailRedisKey("disabled@example.com")).Val(),
			"状态拒绝不是密码错误，不应计数")
	})
}

func TestLogin_FailOpenOnRedisDown(t *testing.T) {
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}
	// 挂 get/incr/del：限频组件 Redis 故障（fail-open，仅记日志放行，可用性优先）。
	// Login 本身不查 tokenStore，登录不受影响。
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rdb.AddHook(failCmdHook{names: map[string]bool{"get": true, "incr": true, "del": true}})
	svc := service.NewAuthService(st, store.NewRedisTokenStore(rdb), rdb, testJWTSecret, fakeTx)

	t.Run("正确密码照常登录", func(t *testing.T) {
		newObserverLogger(t)
		loginOK(t, svc, testEmail)
	})

	t.Run("错误密码仍401不误报锁定", func(t *testing.T) {
		newObserverLogger(t)
		_, err := svc.Login(t.Context(), testEmail, "WrongPass1")
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "邮箱或密码错误")
	})
}

func TestChangePassword_DailyFailLockout(t *testing.T) {
	newStore := func() *authStore {
		return &authStore{
			byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
			byID:    map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
		}
	}

	t.Run("错满5次后旧密码正确也拒-429且不吊销不落库", func(t *testing.T) {
		recorded := newObserverLogger(t)
		st := newStore()
		svc, rdb := newAuthSvc(t, st)
		for i := 0; i < 5; i++ {
			err := svc.ChangePassword(t.Context(), testUserID, "WrongOld1", "NewPass456")
			assertAppErr(t, err, apperr.ErrUnauthorized.Code, "旧密码错误")
		}

		err := svc.ChangePassword(t.Context(), testUserID, testPassword, "NewPass456")
		assertAppErr(t, err, apperr.ErrRateLimitExceeded.Code, "密码错误次数已达今日上限，请明日再试")
		// 锁定拒绝不产生副作用：不吊销会话、不落新 hash
		assert.Equal(t, int64(0), rdb.Exists(t.Context(), revokedAtRedisKey(testUserID)).Val())
		assert.Empty(t, st.updated)
		requireAudit(t, recorded, "password_changed", testUserID, "failure")
	})

	t.Run("成功改密清零计数", func(t *testing.T) {
		newObserverLogger(t)
		svc, rdb := newAuthSvc(t, newStore())
		for i := 0; i < 2; i++ {
			err := svc.ChangePassword(t.Context(), testUserID, "WrongOld1", "NewPass456")
			assertAppErr(t, err, apperr.ErrUnauthorized.Code)
		}
		require.NoError(t, svc.ChangePassword(t.Context(), testUserID, testPassword, "NewPass456"))
		assert.Equal(t, int64(0), rdb.Exists(t.Context(), pwdFailRedisKey(testUserID)).Val(), "成功后计数应清零")
	})
}

// expiredRefreshToken 用测试密钥手签一枚已过期的 refresh token（jwtx 生成器固定 7d TTL，无法直接造过期样本）。
func expiredRefreshToken(userID, role string) string {
	claims := jwtx.CustomClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(-8 * 24 * time.Hour)),
			Issuer:    "ceramic-trade",
			ID:        "expired-token-id",
		},
		UserID:    userID,
		Role:      role,
		TokenType: "refresh",
	}
	s, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, &claims).SignedString([]byte(testJWTSecret))
	return s
}
