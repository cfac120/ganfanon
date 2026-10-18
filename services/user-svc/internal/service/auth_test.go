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
	"github.com/cfac120/ganfanon/pkg/locale"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/prometheus/client_golang/prometheus/testutil"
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

// activeUser 构造指定状态的测试用户（密码 hash 共享，默认 customer 角色；
// region 固定 1——J12 要求 region_id 落在 1–9，签发侧会校验，缺省 0 签不出 token）。
func activeUser(id, email, status string) *model.User {
	return &model.User{
		ID:           id,
		Email:        email,
		Name:         id,
		PasswordHash: string(testPasswordHash),
		Language:     locale.LanguageEnglish,
		RegionID:     1,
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
			testEmail: {ID: testUserID, Email: testEmail, PasswordHash: string(testPasswordHash), RegionID: 1, Role: model.RoleSales, Status: model.UserStatusActive, MustChangePassword: true},
		},
	}
	svc, _ := newAuthSvc(t, st)

	tokens := loginOK(t, svc, testEmail)

	// access token 可验证且 claims 正确
	claims, err := jwtx.ValidateAccessToken(tokens.AccessToken, testJWTSecret)
	require.NoError(t, err)
	assert.Equal(t, testUserID, claims.Subject)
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
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "incorrect email or password")
		// 失败审计 WARN 级，user_id 承载邮箱（此时未通过认证）
		requireAudit(t, recorded, "login", logger.Pseudonymize(testEmail), "failure")
	})

	t.Run("邮箱不存在-消息一致", func(t *testing.T) {
		recorded := newObserverLogger(t)
		svc, _ := newAuthSvc(t, st)
		_, err := svc.Login(t.Context(), "nobody@example.com", testPassword)
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "incorrect email or password")
		requireAudit(t, recorded, "login", logger.Pseudonymize("nobody@example.com"), "failure")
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
		assertAppErr(t, err, apperr.ErrForbidden.Code, "account is disabled, please contact your administrator")
		requireAudit(t, recorded, "login", logger.Pseudonymize("disabled@example.com"), "failure")
	})

	t.Run("供应商待审核403", func(t *testing.T) {
		recorded := newObserverLogger(t)
		svc, _ := newAuthSvc(t, st)
		_, err := svc.Login(t.Context(), "pending@example.com", testPassword)
		var appErr *apperr.AppError
		require.ErrorAs(t, err, &appErr)
		assert.Equal(t, apperr.ErrForbidden.Code, appErr.Code)
		assert.Contains(t, appErr.Message, "under review") // E10 ③ 登记文案关键词
		requireAudit(t, recorded, "login", logger.Pseudonymize("pending@example.com"), "failure")
	})
}

// --- Refresh（U6 rotation / U24）---

// 说明：refresh token 为不透明串（J3），条目键为 user:refresh:{user_id}:{token_hash}，
// 而刷新请求只带 token 本身——故 U24 另设 user:refresh_lookup:{token_hash} 反查键
// （GC17 附表 A）。
func TestRefresh_Rotation(t *testing.T) {
	recorded := newObserverLogger(t)
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
		byID:    map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}
	svc, rdb := newAuthSvc(t, st)
	tokens := loginOK(t, svc, testEmail)

	// 登录即建 active 条目（J13 密文 + 反查键 + idx）
	oldHash := jwtx.HashRefreshToken(tokens.RefreshToken)
	assert.Equal(t, int64(1), rdb.Exists(t.Context(), "user:refresh:"+testUserID+":"+oldHash).Val())
	assert.Equal(t, testUserID, rdb.Get(t.Context(), "user:refresh_lookup:"+oldHash).Val())
	assert.True(t, rdb.SIsMember(t.Context(), "user:refresh_idx:"+testUserID, oldHash).Val())

	access, refresh, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)
	assert.NotEmpty(t, access)
	assert.NotEmpty(t, refresh)
	assert.NotEqual(t, tokens.RefreshToken, refresh, "rotation 必须签发新 refresh token")

	// 新 access claims 保持身份（role / region 由 user_id 回读权威行）
	claims, err := jwtx.ValidateAccessToken(access, testJWTSecret)
	require.NoError(t, err)
	assert.Equal(t, testUserID, claims.Subject)

	// 旧条目 active → used（J8：保留至原 TTL，不删除）+ 回填 replaced_by；密文摘除（J13）
	entry := rdb.HGetAll(t.Context(), "user:refresh:"+testUserID+":"+oldHash).Val()
	assert.Equal(t, "used", entry["status"])
	assert.Equal(t, jwtx.HashRefreshToken(refresh), entry["replaced_by"])
	assert.NotEmpty(t, entry["used_at"])
	assert.Empty(t, entry["payload"], "used 条目不得保留 payload 密文（J13）")

	// 新 active 条目已建档（双向可追溯：rotated_from）
	newEntry := rdb.HGetAll(t.Context(), "user:refresh:"+testUserID+":"+jwtx.HashRefreshToken(refresh)).Val()
	assert.Equal(t, "active", newEntry["status"])
	assert.Equal(t, oldHash, newEntry["rotated_from"])
	assert.NotEmpty(t, newEntry["payload"])

	requireAudit(t, recorded, "refresh", testUserID, "success")
}

// TestRefresh_ReuseWithinWindowReturnsSameToken 锁 J9（GC32 必测项）：60s 内复用旧 token
// 视为同一设备的重试/并发刷新——必须返回 replaced_by 指向的**同一条** token（不新发第三条）。
func TestRefresh_ReuseWithinWindowReturnsSameToken(t *testing.T) {
	newObserverLogger(t)
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
		byID:    map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}
	svc, rdb := newAuthSvc(t, st)
	tokens := loginOK(t, svc, testEmail)

	_, first, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)

	// 并发/重试：同一旧 token 再来一次 → 返回同一条 first（不产生第三条条目）
	_, again, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)
	assert.Equal(t, first, again, "窗口内复用必须返回 replaced_by 指向的同一条 token")

	// 条目总数不增：旧 used + first active
	assert.Len(t, rdb.SMembers(t.Context(), "user:refresh_idx:"+testUserID).Val(), 2)
}

// TestRefresh_ReuseChainWalk：token1 → token2 → token3 之后复用 token1，必须沿 replaced_by
// 链回溯到当前 active 的 token3 并原样返回（不新发）。
func TestRefresh_ReuseChainWalk(t *testing.T) {
	newObserverLogger(t)
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
		byID:    map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}
	svc, _ := newAuthSvc(t, st)
	tokens := loginOK(t, svc, testEmail)

	_, t2, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)
	_, t3, err := svc.Refresh(t.Context(), t2)
	require.NoError(t, err)

	_, got, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)
	assert.Equal(t, t3, got, "链式 rotation 后复用最早 token 应返回当前 active 条目")
}

// TestRefresh_ReuseDegradedWhenChainBroken：窗口内复用但 replaced_by 指向的条目已不存在
// → 按 J9 降级为正常 rotation 新发 + WARN + 审计（result=reuse_detected），不计异常、不吊销。
func TestRefresh_ReuseDegradedWhenChainBroken(t *testing.T) {
	newObserverLogger(t)
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
		byID:    map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}
	svc, rdb := newAuthSvc(t, st)
	tokens := loginOK(t, svc, testEmail)

	_, t2, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)
	// 脏数据：删掉 active 条目，使 replaced_by 指向的链断裂
	require.NoError(t, rdb.Del(t.Context(), "user:refresh:"+testUserID+":"+jwtx.HashRefreshToken(t2)).Err())

	_, degraded, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)
	assert.NotEmpty(t, degraded)
	assert.NotEqual(t, t2, degraded)
	assert.Equal(t, int64(0), rdb.Exists(t.Context(), revokedAtRedisKey(testUserID)).Val(),
		"降级路径不计异常、不得吊销")
}

// TestRefresh_ReuseBeyondWindowRevokesAll 锁 J9 / J10：超过 60s 的复用判定凭据泄露——
// **首次即**吊销该用户全部 refresh token（不设累计阈值）+ 指标递增，受害者活 token 同样失效。
func TestRefresh_ReuseBeyondWindowRevokesAll(t *testing.T) {
	newObserverLogger(t)
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
		byID:    map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
	}
	svc, rdb := newAuthSvc(t, st)
	tokens := loginOK(t, svc, testEmail)

	_, victim, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	require.NoError(t, err)

	// 把旧条目 used_at 拨到 60s 之外（miniredis 不推进 Go 时钟，直接改写条目字段）
	oldHash := jwtx.HashRefreshToken(tokens.RefreshToken)
	require.NoError(t, rdb.HSet(t.Context(), "user:refresh:"+testUserID+":"+oldHash,
		"used_at", time.Now().Add(-2*time.Minute).Format(time.RFC3339Nano)).Err())

	before := testutil.ToFloat64(jwtx.RefreshTokenReuseTotal)
	_, _, err = svc.Refresh(t.Context(), tokens.RefreshToken)
	assertAppErr(t, err, apperr.ErrUnauthorized.Code, "invalid refresh token")
	assert.Equal(t, before+1, testutil.ToFloat64(jwtx.RefreshTokenReuseTotal), "泄露判定必须递增指标（J9）")

	// 首次即吊销（J10）：revoked_at 落盘 + 该用户全部条目被删
	assert.Equal(t, int64(1), rdb.Exists(t.Context(), revokedAtRedisKey(testUserID)).Val())
	assert.Equal(t, int64(0), rdb.Exists(t.Context(), "user:refresh:"+testUserID+":"+jwtx.HashRefreshToken(victim)).Val())

	// 受害者持有的活 token 同样失效（条目已删 → 反查即拒绝）
	_, _, err = svc.Refresh(t.Context(), victim)
	assertAppErr(t, err, apperr.ErrUnauthorized.Code)
}

// TestRefresh_DisabledUserRejected：账号被禁用后，其持有的 refresh 条目即使仍在
// 也不得再换出新 access token（每次刷新按 user_id 回读权威行）。
func TestRefresh_DisabledUserRejected(t *testing.T) {
	newObserverLogger(t)
	disabled := activeUser(testUserID, testEmail, model.UserStatusDisabled)
	st := &authStore{
		byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
		byID:    map[string]*model.User{testUserID: disabled},
	}
	svc, _ := newAuthSvc(t, st)
	tokens := loginOK(t, svc, testEmail)

	_, _, err := svc.Refresh(t.Context(), tokens.RefreshToken)
	assertAppErr(t, err, apperr.ErrUnauthorized.Code)
}

func TestRefresh_InvalidToken(t *testing.T) {
	svc, _ := newAuthSvc(t, &authStore{})

	t.Run("未签发的不透明串", func(t *testing.T) {
		newObserverLogger(t)
		never, err := jwtx.GenerateRefreshToken()
		require.NoError(t, err)
		_, _, err = svc.Refresh(t.Context(), never)
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)
	})

	t.Run("access token 误用", func(t *testing.T) {
		newObserverLogger(t)
		access, err := jwtx.GenerateAccessToken(testUserID, model.RoleCustomer, 1, testJWTSecret)
		require.NoError(t, err)
		_, _, err = svc.Refresh(t.Context(), access)
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)
	})

	t.Run("空串", func(t *testing.T) {
		newObserverLogger(t)
		_, _, err := svc.Refresh(t.Context(), "")
		assertAppErr(t, err, apperr.ErrUnauthorized.Code)
	})
}

func TestRefresh_StoreDown(t *testing.T) {
	// fail-closed 两条路径分别注入：反查（get）与原子 rotation（eval 脚本）
	t.Run("反查失败-503", func(t *testing.T) {
		newObserverLogger(t)
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		rdb.AddHook(failCmdHook{names: map[string]bool{"get": true}})

		svc := service.NewAuthService(&authStore{}, store.NewRedisTokenStore(rdb), rdb, testJWTSecret, fakeTx)
		tok, err := jwtx.GenerateRefreshToken()
		require.NoError(t, err)
		_, _, err = svc.Refresh(t.Context(), tok)
		assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "token service is unavailable")
	})

	t.Run("rotation 失败-503", func(t *testing.T) {
		newObserverLogger(t)
		st := &authStore{
			byEmail: map[string]*model.User{testEmail: activeUser(testUserID, testEmail, model.UserStatusActive)},
			byID:    map[string]*model.User{testUserID: activeUser(testUserID, testEmail, model.UserStatusActive)},
		}
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		svc := service.NewAuthService(st, store.NewRedisTokenStore(rdb), rdb, testJWTSecret, fakeTx)
		tokens := loginOK(t, svc, testEmail) // 登录不经过 eval，先完成建档

		rdb.AddHook(failCmdHook{names: map[string]bool{"eval": true}})
		_, _, err := svc.Refresh(t.Context(), tokens.RefreshToken)
		assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "token service is unavailable")
	})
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
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "incorrect old password")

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
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "failed to revoke session, please try again later")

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
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "failed to update password, please try again later")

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
			assertAppErr(t, err, apperr.ErrUnauthorized.Code, "incorrect email or password")
		}

		// 锁定闸门先于凭证校验：密码正确也被拒
		_, err := svc.Login(t.Context(), testEmail, testPassword)
		assertAppErr(t, err, apperr.ErrRateLimitExceeded.Code, "too many incorrect password attempts today, please try again tomorrow")

		// 计数键 TTL 指向次日零点（自然日窗口：0 < TTL ≤ 24h，到点自动解锁）
		ttl, err := rdb.TTL(t.Context(), loginFailRedisKey(testEmail)).Result()
		require.NoError(t, err)
		assert.Greater(t, ttl, time.Duration(0))
		assert.LessOrEqual(t, ttl, 24*time.Hour)
		requireAudit(t, recorded, "login", logger.Pseudonymize(testEmail), "failure")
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
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "incorrect email or password")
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
			assertAppErr(t, err, apperr.ErrForbidden.Code, "account is disabled, please contact your administrator")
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
		assertAppErr(t, err, apperr.ErrUnauthorized.Code, "incorrect email or password")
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
			assertAppErr(t, err, apperr.ErrUnauthorized.Code, "incorrect old password")
		}

		err := svc.ChangePassword(t.Context(), testUserID, testPassword, "NewPass456")
		assertAppErr(t, err, apperr.ErrRateLimitExceeded.Code, "too many incorrect password attempts today, please try again tomorrow")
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


