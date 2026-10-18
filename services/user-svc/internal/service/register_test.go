package service_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"golang.org/x/crypto/bcrypt"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// --- mock client / otp / assigner ---

// fakeCA 实现 client.Client：记录调用次数，err 非 nil 时模拟 ca-svc 故障。
// seq 非 nil 时按调用顺序追加 "issue"/"revoke"（补发时序断言用）；
// revoked 记录每次 Revoke 的 certID（新证补偿/旧证吊销目标断言用）。
type fakeCA struct {
	certID       string
	certStatus   string // Issue 返回的 status（空 = 缺省 "active"，对齐 CA2 签发即 active）
	issueErr     error
	revokeErr    error
	verifyErr    error
	verifyValid  bool
	verifyReason string
	issueCalls   int
	revokeCalls  int
	seq          *[]string
	revoked      []string
}

func (f *fakeCA) Issue(context.Context, string, string, string) (string, string, error) {
	f.issueCalls++
	if f.seq != nil {
		*f.seq = append(*f.seq, "issue")
	}
	if f.issueErr != nil {
		return "", "", f.issueErr
	}
	status := f.certStatus
	if status == "" {
		status = "active"
	}
	return f.certID, status, nil
}

func (f *fakeCA) Verify(context.Context, string, []byte, []byte) (bool, string, error) {
	if f.verifyErr != nil {
		return false, "", f.verifyErr
	}
	return f.verifyValid, f.verifyReason, nil
}

func (f *fakeCA) Revoke(_ context.Context, certID, _ string) (bool, error) {
	f.revokeCalls++
	f.revoked = append(f.revoked, certID)
	if f.seq != nil {
		*f.seq = append(*f.seq, "revoke")
	}
	if f.revokeErr != nil {
		return false, f.revokeErr
	}
	return true, nil
}

// fakeOTP 实现注册 Saga 的 otpVerifier 窄接口。
type fakeOTP struct {
	err         error
	verifyCalls int
}

func (f *fakeOTP) VerifyOTP(context.Context, string, string) error {
	f.verifyCalls++
	return f.err
}

// fakeAssigner 实现注册 Saga 的 salesAssigner 窄接口。
type fakeAssigner struct {
	salesID  string
	fallback bool
	err      error
	calls    int
}

func (f *fakeAssigner) Assign(context.Context, string, string, string) (string, bool, error) {
	f.calls++
	return f.salesID, f.fallback, f.err
}

// --- mock store ---

// registerStore 内嵌 store.Store（未覆写方法调用即 panic），仅覆写注册 Saga 路径。
type registerStore struct {
	store.Store
	emailUser *model.User // GetUserByEmail 命中（nil → ErrUserNotFound）
	emailErr  error       // 基础设施错误注入
	createErr error       // CreateUserTx 失败注入
	created   *model.User // 记录落库用户（失败时保持 nil，模拟事务回滚）
	admins    []string    // GetUserIDsByRoles 返回（#31 target_user_ids 解析）
	adminsErr error       // target 解析失败注入
}

func (m *registerStore) GetUserByEmail(_ context.Context, _ string) (*model.User, error) {
	if m.emailErr != nil {
		return nil, m.emailErr
	}
	if m.emailUser != nil {
		return m.emailUser, nil
	}
	return nil, model.ErrUserNotFound
}

func (m *registerStore) CreateUserTx(_ context.Context, _ *sql.Tx, u *model.User) error {
	if m.createErr != nil {
		return m.createErr
	}
	m.created = u
	return nil
}

func (m *registerStore) GetUserIDsByRoles(_ context.Context, _ []string, _ bool) ([]string, error) {
	if m.adminsErr != nil {
		return nil, m.adminsErr
	}
	return m.admins, nil
}

// --- 测试助手 ---

// validRegisterReq 构造全合法的 customer 注册请求。
func validRegisterReq() service.RegisterReq {
	return service.RegisterReq{
		Email:        "buyer@example.com",
		Password:     "Passw0rd123",
		Name:         "Buyer",
		Country:      "CN",
		RegionID:     1,
		Language:     "fr",
		PublicKeyPem: "-----BEGIN PUBLIC KEY-----\ntest\n-----END PUBLIC KEY-----",
		Role:         model.RoleCustomer,
		Code:         "123456",
	}
}

// fakeWithTx 单元测试事务桩：直接执行事务闭包（tx 为 nil，配合 registerStore 无真实 SQL）。
func fakeWithTx() service.TxFunc {
	return func(_ context.Context, fn func(*sql.Tx) error) error { return fn(nil) }
}

// newSQLStore 构造 sqlmock 支撑的真实 mysqlStore（供应商路径需真实 tx 承载 outbox INSERT）。
func newSQLStore(t *testing.T) (store.Store, *sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return store.NewMySQLStore(sqlDB), sqlDB, mock
}

// payloadArg 捕获并解析 outbox INSERT 的 payload 参数（[]byte JSON），供断言 target_user_ids 等字段。
type payloadArg struct {
	parsed struct {
		SupplierID    string   `json:"supplier_id"`
		Email         string   `json:"email"`
		Name          string   `json:"name"`
		TargetUserIDs []string `json:"target_user_ids"`
	}
}

func (a *payloadArg) Match(v driver.Value) bool {
	b, ok := v.([]byte)
	if !ok {
		return false
	}
	if err := json.Unmarshal(b, &a.parsed); err != nil {
		return false
	}
	return a.parsed.SupplierID != "" && a.parsed.Email != "" && a.parsed.Name != "" && len(a.parsed.TargetUserIDs) > 0
}

// valueArg 记录首个匹配到的参数值（用于断言 aggregate_id 等）。
type valueArg struct {
	got driver.Value
}

func (a *valueArg) Match(v driver.Value) bool { a.got = v; return true }

// --- U4 注册 Saga ---

// TestRegister_FullFlow 全链路成功：OTP 通过 → 销售分配 → CA 签发 → 单事务写 users
// （bcrypt 可验证、cert 三字段随行写入、status=active）→ 响应含 user_id/cert_id/sales_id；
// 写注册成功审计。
func TestRegister_FullFlow(t *testing.T) {
	recorded := newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{salesID: "S-9"}, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, ms.created.ID, resp.UserID)
	assert.Equal(t, validRegisterReq().Email, resp.Email)
	assert.Equal(t, "CERT-1", resp.CertID)
	assert.Equal(t, "S-9", resp.SalesID)
	assert.False(t, resp.SalesBindFallBack)

	u := ms.created
	require.NotNil(t, u)
	assert.Equal(t, model.RoleCustomer, u.Role)
	assert.Equal(t, model.UserStatusActive, u.Status)
	assert.Equal(t, "Buyer", u.Name)
	assert.Equal(t, "CN", u.Country)
	assert.Equal(t, int8(1), u.RegionID)
	assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("Passw0rd123")))
	require.NotNil(t, u.CertID)
	assert.Equal(t, "CERT-1", *u.CertID)
	require.NotNil(t, u.CertStatus)
	assert.Equal(t, "active", *u.CertStatus)
	require.NotNil(t, u.CertIssuedAt)
	require.NotNil(t, u.SalesID)
	assert.Equal(t, "S-9", *u.SalesID)
	assert.True(t, u.CreatedAt.IsZero(), "created_at 应留零值由数据库 DEFAULT 填充")

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1, "注册成功应恰好写一条审计")
	fields := audits[0].ContextMap()
	assert.Equal(t, "register", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "user:"+u.ID, fields["resource"])
	assert.Equal(t, u.ID, fields["user_id"])
	assert.Equal(t, logger.MaskEmail(u.Email), fields["field"],
		"extra 字段经审计侧 GC46 脱敏，原始邮箱不落审计")
}

// TestRegister_SalesAutoAssigned 无 sales_no 时调 assigner 自动分配，
// 候选 ID 随 users INSERT 同事务写入。
func TestRegister_SalesAutoAssigned(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	as := &fakeAssigner{salesID: "S-AUTO"}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, as, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	require.NoError(t, err)
	assert.Equal(t, "S-AUTO", resp.SalesID)
	assert.False(t, resp.SalesBindFallBack)
	assert.Equal(t, 1, as.calls)
	require.NotNil(t, ms.created.SalesID)
	assert.Equal(t, "S-AUTO", *ms.created.SalesID)
}

// TestRegister_OTPMissing OTP 核验失败 → 400（透传 apperr），不调 ca-svc、不写 users。
func TestRegister_OTPMissing(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	otp := &fakeOTP{err: apperr.ErrInvalidParam.WithMessage("验证码已过期或未发送")}
	svc := service.NewRegisterService(ms, ca, otp, &fakeAssigner{}, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)
	assert.Equal(t, 1, otp.verifyCalls)
	assert.Zero(t, ca.issueCalls, "OTP 失败不得调 CA")
	assert.Nil(t, ms.created)
}

// TestRegister_InvalidRole 内部角色（admin/senior_admin/sales 等）→ 400：
// 公开端点禁止自注册内部角色（提权防线）。
func TestRegister_InvalidRole(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, fakeWithTx())

	for _, role := range []string{model.RoleAdmin, model.RoleSeniorAdmin, model.RoleSales} {
		t.Run(role, func(t *testing.T) {
			req := validRegisterReq()
			req.Role = role
			resp, err := svc.Register(t.Context(), req)
			assertAppErr(t, err, apperr.ErrInvalidParam.Code)
			assert.Nil(t, resp)
		})
	}
	assert.Zero(t, ca.issueCalls)
	assert.Nil(t, ms.created)
}

// TestRegister_EmailDuplicate 预检查命中 → 409，快速失败：
// 不调 CA、不核验 OTP（未消耗，二次验证仍可过）、不写 users。
func TestRegister_EmailDuplicate(t *testing.T) {
	recorded := newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{emailUser: &model.User{ID: "U-EXIST", Email: validRegisterReq().Email}}
	otp := &fakeOTP{}
	svc := service.NewRegisterService(ms, ca, otp, &fakeAssigner{}, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls, "邮箱已存在不得调 CA")
	assert.Zero(t, otp.verifyCalls, "预检查失败不得消耗 OTP")
	assert.Nil(t, ms.created)

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "register", audits[0].ContextMap()["action"])
	assert.Equal(t, "email_already_exists", audits[0].ContextMap()["result"])
}

// TestRegister_InvalidRegion 非法 region_id → 400，无任何副作用。
func TestRegister_InvalidRegion(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, fakeWithTx())

	for _, regionID := range []int{0, 10} {
		req := validRegisterReq()
		req.RegionID = regionID
		resp, err := svc.Register(t.Context(), req)
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Nil(t, resp)
	}
	assert.Zero(t, ca.issueCalls)
	assert.Nil(t, ms.created)
}

// TestRegister_InvalidCountry 非法国家码 → 400，无任何副作用。
func TestRegister_InvalidCountry(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, fakeWithTx())

	req := validRegisterReq()
	req.Country = "XX"
	resp, err := svc.Register(t.Context(), req)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls)
	assert.Nil(t, ms.created)
}

// TestRegister_CAIssueFails_NoUserWritten CA 先行：签发失败 → 直接失败，
// users 无记录、无需补偿（未写任何行无残留），写失败审计。
func TestRegister_CAIssueFails_NoUserWritten(t *testing.T) {
	recorded := newObserverLogger(t)
	ca := &fakeCA{issueErr: errors.New("ca down")}
	ms := &registerStore{}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Nil(t, ms.created, "CA 先行：写入前失败不得残留用户行")
	assert.Equal(t, 1, ca.issueCalls)
	assert.Zero(t, ca.revokeCalls, "未写用户无需补偿吊销")

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "register", audits[0].ContextMap()["action"])
	assert.Equal(t, "issue_certificate_failed", audits[0].ContextMap()["result"])
}

// TestRegister_UserWriteFails_CertRevoked 签发成功但事务写入失败 →
// 调 Revoke 补偿吊销，users 表无记录（email 释放可重试）。
func TestRegister_UserWriteFails_CertRevoked(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{createErr: errors.New("insert fail")}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Nil(t, resp)
	assert.Nil(t, ms.created)
	assert.Equal(t, 1, ca.revokeCalls, "写入失败必须补偿吊销已签发证书")
}

// TestRegister_EmailConflictRace_RevokeThen409 预检查通过但并发同邮箱注册
// 在步骤⑤ 触发 1062（预检查无法消除的竞态）→ Revoke 补偿吊销后映射 409
// （email 未占用可重试）。
func TestRegister_EmailConflictRace_RevokeThen409(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{createErr: fmt.Errorf("store: create user: %w", model.ErrEmailDuplicate)}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	assert.Nil(t, resp)
	assert.Equal(t, 1, ca.revokeCalls, "1062 冲突同样须补偿吊销已签发证书")
	assert.Nil(t, ms.created)
}

// TestRegister_OTPInfraError OTP 核验遇基础设施故障（Redis 宕）→ 包装 5xx，
// 不调 CA、不写 users（非 AppError 不得当作客户端 400）。
func TestRegister_OTPInfraError(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	otp := &fakeOTP{err: errors.New("redis down")}
	svc := service.NewRegisterService(ms, ca, otp, &fakeAssigner{}, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	require.Error(t, err)
	assert.False(t, errors.As(err, new(*apperr.AppError)), "基础设施错误不得映射为客户端 AppError")
	assert.ErrorContains(t, err, "verify OTP")
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls)
	assert.Nil(t, ms.created)
}

// TestRegister_ResolveTargetFails_Compensates 供应商注册 target_user_ids 解析失败
// （事务外，证书已签发）→ Revoke 补偿 + 503，users/outbox 均无残留。
func TestRegister_ResolveTargetFails_Compensates(t *testing.T) {
	recorded := newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{adminsErr: errors.New("db down")}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, fakeWithTx())

	req := validRegisterReq()
	req.Role = model.RoleSupplier

	resp, err := svc.Register(t.Context(), req)
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Nil(t, resp)
	assert.Equal(t, 1, ca.revokeCalls, "target 解析失败（证书已签发）须补偿吊销")
	assert.Nil(t, ms.created)

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "resolve_target_failed", audits[0].ContextMap()["result"])
}

// TestRegister_SalesFallbackPassthrough 分配回退标志随响应透传（前端 CL62 提示）；
// 无候选时 sales_id 留空且列 NULL（后台人工后补），不阻塞注册。
func TestRegister_SalesFallbackPassthrough(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}

	t.Run("回退标志透传", func(t *testing.T) {
		ms := &registerStore{}
		as := &fakeAssigner{salesID: "S-AUTO", fallback: true}
		svc := service.NewRegisterService(ms, ca, &fakeOTP{}, as, fakeWithTx())

		resp, err := svc.Register(t.Context(), validRegisterReq())
		require.NoError(t, err)
		assert.Equal(t, "S-AUTO", resp.SalesID)
		assert.True(t, resp.SalesBindFallBack)
	})

	t.Run("无候选留空", func(t *testing.T) {
		ms := &registerStore{}
		as := &fakeAssigner{}
		svc := service.NewRegisterService(ms, ca, &fakeOTP{}, as, fakeWithTx())

		resp, err := svc.Register(t.Context(), validRegisterReq())
		require.NoError(t, err)
		assert.Empty(t, resp.SalesID)
		assert.False(t, resp.SalesBindFallBack)
		assert.Nil(t, ms.created.SalesID, "无候选 sales_id 列应为 NULL")
	})
}

// TestRegister_PasswordTooLong 密码超过 bcrypt 72 字节上限 → 400，
// 且在 CA 签发之前失败（无证书产生，无需补偿）。
func TestRegister_PasswordTooLong(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, fakeWithTx())

	req := validRegisterReq()
	req.Password = strings.Repeat("a", 73)
	resp, err := svc.Register(t.Context(), req)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls, "密码校验失败不得先行签发证书")
	assert.Nil(t, ms.created)
}

// TestRegister_CompensationFails_MetricInc 写入失败且补偿吊销也失败 →
// user_ca_compensation_failure_total +1 + ERROR 日志 + 失败审计，接口仍返 5xx
// （孤儿证书二期定时清理，requirements.md §4.1 崩溃边界）。
func TestRegister_CompensationFails_MetricInc(t *testing.T) {
	recorded := newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1", revokeErr: errors.New("revoke down")}
	ms := &registerStore{createErr: errors.New("insert fail")}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, fakeWithTx())

	before := testutil.ToFloat64(service.UserCACompensationFailureTotal)
	resp, err := svc.Register(t.Context(), validRegisterReq())
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Nil(t, resp)
	assert.Equal(t, 1, ca.revokeCalls)
	assert.Equal(t, before+1, testutil.ToFloat64(service.UserCACompensationFailureTotal))

	errLogs := recorded.FilterMessage("register: compensation revoke failed").All()
	require.Len(t, errLogs, 1, "补偿失败必须记 ERROR 日志")
	assert.Equal(t, zapcore.ErrorLevel, errLogs[0].Level)

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "compensation_revoke_failed", audits[0].ContextMap()["result"])
}

// TestRegister_Supplier_PendingReview supplier 注册（同 Saga 含 CA 签发）：
// status=pending_review + cert 三字段随 users INSERT 同事务写入 +
// 同事务 outbox SupplierRegistrationSubmitted（target_user_ids 含全部 admin/senior_admin）；
// sales_id 恒 NULL（assigner 不被调用）。
func TestRegister_Supplier_PendingReview(t *testing.T) {
	newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)
	ca := &fakeCA{certID: "CERT-1"}
	as := &fakeAssigner{}

	// ① 邮箱预检查未命中
	mock.ExpectQuery("SELECT .+ FROM users WHERE email").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	// ② target_user_ids 事务外解析
	mock.ExpectQuery("SELECT id FROM users WHERE role IN").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("A-1").AddRow("A-2"))
	// ③ 单事务：INSERT users（cert 三字段随行，sales_id/created_at 零值跳过）→ outbox #31 → commit
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(
		"INSERT INTO users (id, email, name, password_hash, region_id, country, language, role, status, cert_id, cert_status, cert_issued_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)")).
		WithArgs(sqlmock.AnyArg(), "supplier@example.com", "Supplier Co", sqlmock.AnyArg(),
			int8(2), "US", "en", model.RoleSupplier, model.UserStatusPendingReview,
			"CERT-1", "active", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	pa := &payloadArg{}
	aggArg := &valueArg{}
	// 实际参数 5 个（delivery_attempts 是 SQL 字面量 0，created_at 是 NOW(3)，均非占位符）；
	// event_type 硬编码双轨制契约字面量（表内 PascalCase 名），独立于实现常量防漂移。
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), aggArg, "SupplierRegistrationSubmitted", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, as, withTx)

	req := validRegisterReq()
	req.Email = "supplier@example.com"
	req.Name = "Supplier Co"
	req.Country = "US"
	req.RegionID = 2
	req.Language = "en"
	req.Role = model.RoleSupplier

	resp, err := svc.Register(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "CERT-1", resp.CertID)
	assert.Empty(t, resp.SalesID, "supplier 不参与销售分配")
	assert.False(t, resp.SalesBindFallBack)
	assert.Zero(t, as.calls, "supplier 不得调用 assigner")
	require.NoError(t, mock.ExpectationsWereMet(), "users INSERT 与 outbox INSERT 必须同事务")

	assert.Equal(t, resp.UserID, aggArg.got, "outbox aggregate_id = 供应商 user_id")
	assert.Equal(t, resp.UserID, pa.parsed.SupplierID)
	assert.Equal(t, "supplier@example.com", pa.parsed.Email)
	assert.Equal(t, "Supplier Co", pa.parsed.Name)
	assert.Equal(t, []string{"A-1", "A-2"}, pa.parsed.TargetUserIDs)
}

// TestRegister_Supplier_CAIssueFails_NoOutbox CA 先行：签发失败 →
// users 表无该用户且 outbox 表无 SupplierRegistrationSubmitted 行
// （sqlmock 未登记任何 INSERT/Begin 期望，实现若写库会立即报错）。
func TestRegister_Supplier_CAIssueFails_NoOutbox(t *testing.T) {
	newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)
	ca := &fakeCA{issueErr: errors.New("ca down")}

	mock.ExpectQuery("SELECT .+ FROM users WHERE email").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, withTx)

	req := validRegisterReq()
	req.Role = model.RoleSupplier

	resp, err := svc.Register(t.Context(), req)
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Equal(t, 1, ca.issueCalls)
	assert.Zero(t, ca.revokeCalls)
	require.NoError(t, mock.ExpectationsWereMet(), "签发失败不得写 users 与 outbox")
}
