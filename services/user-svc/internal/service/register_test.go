package service_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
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
	getStatus    string
	// lastVerifyAt 记录 Verify 收到的 as-of 入参（U21 ② 透传断言）。
	lastVerifyAt *time.Time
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

func (f *fakeCA) Verify(_ context.Context, _ string, _, _ []byte, verifyAt *time.Time) (bool, string, error) {
	f.lastVerifyAt = verifyAt
	if f.verifyErr != nil {
		return false, "", f.verifyErr
	}
	return f.verifyValid, f.verifyReason, nil
}

// GetCertificate 默认返 active（compensateRevoke 分类：仍 active → 补偿失败路径）；
// getStatus 非空时以其为准（已 revoked → 幂等跳过路径）。
func (f *fakeCA) GetCertificate(context.Context, string) (string, error) {
	if f.getStatus != "" {
		return f.getStatus, nil
	}
	return "active", nil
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

// fakeOTP 实现注册 Saga 的 otpService 窄接口。
type fakeOTP struct {
	err         error
	verifyCalls int
	lastPurpose string
	gateErr     error // AcquireMailGate 失败注入（模拟闸门命中 429）
	gateCalls   int
}

// AcquireMailGate 闸门 mock（SendRegisterOTP 的「账号已存在」分支用）：
// gateErr 非 nil 时按错误返回（命中闸门不发邮件）；否则返回空回滚关包。
func (f *fakeOTP) AcquireMailGate(context.Context, string) (func(), error) {
	f.gateCalls++
	if f.gateErr != nil {
		return nil, f.gateErr
	}
	return func() {}, nil
}

func (f *fakeOTP) VerifyOTP(_ context.Context, _, _, purpose string) error {
	f.verifyCalls++
	f.lastPurpose = purpose
	return f.err
}

// SendOTP 注册 OTP 发送 mock（SendRegisterOTP 编排用；register 域用例不触发送路径）。
func (f *fakeOTP) SendOTP(_ context.Context, _, _ string) (string, error) {
	return "123456", f.err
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

// fakeChallenge 实现注册/补发的 challengeConsumer 窄接口：
// 默认返回 testNonce 且命中（单次消耗语义由真实现保证，此处只供取数）。
type fakeChallenge struct {
	nonce string
	ok    bool
	err   error
}

func newChallenge() *fakeChallenge { return &fakeChallenge{nonce: testNonce, ok: true} }

func (f *fakeChallenge) Consume(context.Context, string) (string, bool, error) {
	if f.err != nil {
		return "", false, f.err
	}
	return f.nonce, f.ok, nil
}

// PoP 测试材料：真实 RSA-2048 密钥对 + 双重哈希签名（U2/CT3 同款 digest 口径）。
const testNonce = "test-pop-nonce"

var (
	testRSAKey *rsa.PrivateKey
	testPubPEM string
)

func init() {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	testRSAKey = key
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		panic(err)
	}
	testPubPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// popSigFor 按邮箱计算 PoP 签名（U2 双重哈希：SHA256(SHA256(email ‖ pem ‖ nonce))）。
func popSigFor(email string) []byte {
	inner := sha256.Sum256([]byte(email + testPubPEM + testNonce))
	outer := sha256.Sum256(inner[:])
	sig, err := rsa.SignPKCS1v15(rand.Reader, testRSAKey, crypto.SHA256, outer[:])
	if err != nil {
		panic(err)
	}
	return sig
}

// withPop 为请求补齐 PoP 材料（公钥/nonce_id/签名——按请求 email 现算）。
func withPop(req service.RegisterReq) service.RegisterReq {
	req.PublicKeyPem = testPubPEM
	req.NonceID = "nonce-1"
	req.PopSignature = popSigFor(req.Email)
	return req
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

func (m *registerStore) EnsureActiveSalesTx(_ context.Context, _ *sql.Tx, _ string) (bool, error) {
	return true, nil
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

// validRegisterReq 构造全合法的 customer 注册请求（含 PoP 材料，U2）。
func validRegisterReq() service.RegisterReq {
	return withPop(service.RegisterReq{
		Email:    "buyer@example.com",
		Password: "Passw0rd123",
		Name:     "Buyer",
		Country:  "CN",
		RegionID: 1,
		Language: "fr",
		Role:     jwtx.RoleCustomer,
		Code:     "123456",
	})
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
// （argon2id 可验证、cert 三字段随行写入、status=active）→ 响应含 user_id/cert_id/sales_id；
// 写注册成功审计。
func TestRegister_FullFlow(t *testing.T) {
	recorded := newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{salesID: "S-9"}, newChallenge(), nil, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, ms.created.ID, resp.UserID)
	assert.Equal(t, "CERT-1", resp.CertID)
	assert.Equal(t, "S-9", resp.SalesID)
	assert.False(t, resp.SalesBindFallBack)

	u := ms.created
	require.NotNil(t, u)
	assert.Equal(t, jwtx.RoleCustomer, u.Role)
	assert.Equal(t, model.UserStatusActive, u.Status)
	assert.Equal(t, "Buyer", u.Name)
	assert.Equal(t, "CN", u.Country)
	assert.Equal(t, int16(1), u.RegionID)
	assert.True(t, model.VerifyPassword(u.PasswordHash, "Passw0rd123"))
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
	assert.Equal(t, jwtx.RoleCustomer, fields["role"], "附加字段承载注册角色")
}

// TestRegister_SalesAutoAssigned 无 sales_no 时调 assigner 自动分配，
// 候选 ID 随 users INSERT 同事务写入。
func TestRegister_SalesAutoAssigned(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	as := &fakeAssigner{salesID: "S-AUTO"}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, as, newChallenge(), nil, fakeWithTx())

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
	svc := service.NewRegisterService(ms, ca, otp, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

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
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

	for _, role := range []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin, jwtx.RoleSales} {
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
	svc := service.NewRegisterService(ms, ca, otp, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls, "邮箱已存在不得调 CA")
	assert.Zero(t, otp.verifyCalls, "预检查失败不得消耗 OTP")
	assert.Nil(t, ms.created)

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "register", audits[0].ContextMap()["action"])
	assert.Equal(t, "rejected", audits[0].ContextMap()["result"])
}

// TestRegister_InvalidRegion 非法 region_id → 400，无任何副作用。
func TestRegister_InvalidRegion(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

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
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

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
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Nil(t, ms.created, "CA 先行：写入前失败不得残留用户行")
	assert.Equal(t, 1, ca.issueCalls)
	assert.Zero(t, ca.revokeCalls, "未写用户无需补偿吊销")

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "register", audits[0].ContextMap()["action"])
	assert.Equal(t, "failed", audits[0].ContextMap()["result"])
}

// TestRegister_UserWriteFails_CertRevoked 签发成功但事务写入失败 →
// 调 Revoke 补偿吊销，users 表无记录（email 释放可重试）。
func TestRegister_UserWriteFails_CertRevoked(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{createErr: errors.New("insert fail")}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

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
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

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
	svc := service.NewRegisterService(ms, ca, otp, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	require.Error(t, err)
	assert.False(t, errors.As(err, new(*apperr.AppError)), "基础设施错误不得映射为客户端 AppError")
	assert.ErrorContains(t, err, "verify OTP")
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls)
	assert.Nil(t, ms.created)
}

// TestRegister_OTPServiceUnavailable OTP 核验遇 Redis 故障 → fail-closed 503 透传
// （U2「Redis 故障分支」）：审计记 failed 而非 rejected，不调 CA、不写 users。
func TestRegister_OTPServiceUnavailable(t *testing.T) {
	recorded := newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	otp := &fakeOTP{err: apperr.ErrServiceUnavailable.WithMessage("otp service is unavailable")}
	svc := service.NewRegisterService(ms, ca, otp, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

	resp, err := svc.Register(t.Context(), validRegisterReq())
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "otp service is unavailable")
	assert.Nil(t, resp)
	assert.Zero(t, ca.issueCalls, "Redis 故障不得调 CA")
	assert.Nil(t, ms.created)

	audits := recorded.FilterMessage("audit_failure").All()
	require.NotEmpty(t, audits)
	for _, e := range audits {
		assert.NotEqual(t, "rejected", e.ContextMap()["result"], "基础设施失败不得记成客户端拒绝")
	}
	last := audits[len(audits)-1].ContextMap()
	assert.Equal(t, "register", last["action"])
	assert.Equal(t, "failed", last["result"])
}

// TestRegister_ResolveTargetFails_Compensates 供应商注册 target_user_ids 解析失败
// （事务外，证书已签发）→ Revoke 补偿 + 503，users/outbox 均无残留。
func TestRegister_ResolveTargetFails_Compensates(t *testing.T) {
	recorded := newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{adminsErr: errors.New("db down")}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

	req := validRegisterReq()
	req.Role = jwtx.RoleSupplier

	resp, err := svc.Register(t.Context(), req)
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Nil(t, resp)
	assert.Equal(t, 1, ca.revokeCalls, "target 解析失败（证书已签发）须补偿吊销")
	assert.Nil(t, ms.created)

	audits := recorded.FilterMessage("audit_failure").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "failed", audits[0].ContextMap()["result"])
}

// TestRegister_SalesFallbackPassthrough 分配回退标志随响应透传（前端 CL62 提示）；
// 无候选时 sales_id 留空且列 NULL（后台人工后补），不阻塞注册。
func TestRegister_SalesFallbackPassthrough(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}

	t.Run("回退标志透传", func(t *testing.T) {
		ms := &registerStore{}
		as := &fakeAssigner{salesID: "S-AUTO", fallback: true}
		svc := service.NewRegisterService(ms, ca, &fakeOTP{}, as, newChallenge(), nil, fakeWithTx())

		resp, err := svc.Register(t.Context(), validRegisterReq())
		require.NoError(t, err)
		assert.Equal(t, "S-AUTO", resp.SalesID)
		assert.True(t, resp.SalesBindFallBack)
	})

	t.Run("无候选留空", func(t *testing.T) {
		ms := &registerStore{}
		as := &fakeAssigner{}
		svc := service.NewRegisterService(ms, ca, &fakeOTP{}, as, newChallenge(), nil, fakeWithTx())

		resp, err := svc.Register(t.Context(), validRegisterReq())
		require.NoError(t, err)
		assert.Empty(t, resp.SalesID)
		assert.False(t, resp.SalesBindFallBack)
		assert.Nil(t, ms.created.SalesID, "无候选 sales_id 列应为 NULL")
	})
}

// TestRegister_PasswordTooLong 口令超过长度上限（U25：10–128 字符）→ 400，
// 且在 CA 签发之前失败（无证书产生，无需补偿）。
func TestRegister_PasswordTooLong(t *testing.T) {
	newObserverLogger(t)
	ca := &fakeCA{certID: "CERT-1"}
	ms := &registerStore{}
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

	req := validRegisterReq()
	// 129 字符且含数字：仅因超长被拒（排除"缺数字"这一旁路原因）
	req.Password = strings.Repeat("a", model.MaxPasswordLen) + "1"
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
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, fakeWithTx())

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
	assert.Equal(t, "failed", audits[0].ContextMap()["result"])
}

// TestRegister_Supplier_PendingReview supplier 注册（同 Saga 含 CA 签发）：
// status=pending_review + cert 三字段随 users INSERT 同事务写入 +
// 同事务 outbox SupplierRegistrationSubmitted（target_user_ids 含全部 admin/senior_admin）；
// sales_id 恒 NULL（assigner 不被调用）。
func TestRegister_Supplier_PendingReview(t *testing.T) {
	recorded := newObserverLogger(t)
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
			int8(2), "US", "en", jwtx.RoleSupplier, model.UserStatusPendingReview,
			"CERT-1", "active", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	pa := &payloadArg{}
	aggArg := &valueArg{}
	// 实际参数 5 个（delivery_attempts 是 SQL 字面量 0，created_at 是 NOW(3)，均非占位符）；
	// event_type 硬编码双轨制契约字面量（表内 PascalCase 名），独立于实现常量防漂移。
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), aggArg, "UserSupplierRegistrationSubmitted", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, as, newChallenge(), nil, withTx)

	req := validRegisterReq()
	req.Email = "supplier@example.com"
	req.Name = "Supplier Co"
	req.Country = "US"
	req.RegionID = 2
	req.Language = "en"
	req.Role = jwtx.RoleSupplier
	req = withPop(req) // PoP 签名按请求 email 现算（U2）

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

	// U11 / L18：供应商注册提交另落一行审计（与 register 行并存）。
	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 2, "register + supplier_registration_submitted 各一行")
	supFields := audits[1].ContextMap()
	assert.Equal(t, "supplier_registration_submitted", supFields["action"])
	assert.Equal(t, "supplier:"+resp.UserID, supFields["resource"])
	assert.Equal(t, "success", supFields["result"])
	assert.Equal(t, resp.UserID, supFields["user_id"], "有内部 UUID 一律传 UUID（L26）")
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
	svc := service.NewRegisterService(ms, ca, &fakeOTP{}, &fakeAssigner{}, newChallenge(), nil, withTx)

	req := validRegisterReq()
	req.Role = jwtx.RoleSupplier

	resp, err := svc.Register(t.Context(), req)
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Equal(t, 1, ca.issueCalls)
	assert.Zero(t, ca.revokeCalls)
	require.NoError(t, mock.ExpectationsWereMet(), "签发失败不得写 users 与 outbox")
}

// TestRegister_SendOTP_ExistingEmailAppliesGates 已注册邮箱的「账号已存在」提示邮件
// 同样受 U2 两道闸门约束（§9.1 otp/send 行「重复提交由 60s 冷却 / 每日 10 次两道闸门
// 拦为 429」未按分支豁免）：第二次调用即 429，不得二次投递。
func TestRegister_SendOTP_ExistingEmailAppliesGates(t *testing.T) {
	newObserverLogger(t)
	sender := &testSMTPSender{dst: make(map[string][]string, 1)}
	rdb := newTestRDB(t)
	ms := &registerStore{emailUser: &model.User{ID: "U-1", Email: "taken@example.com", Role: jwtx.RoleCustomer}}
	svc := service.NewRegisterService(ms, &fakeCA{}, service.NewOTPService(rdb, sender),
		&fakeAssigner{}, newChallenge(), sender, fakeWithTx())

	require.NoError(t, svc.SendRegisterOTP(t.Context(), "taken@example.com"))
	assert.Len(t, sender.dst["taken@example.com"], 1, "已注册邮箱发账号已存在提示邮件")

	err := svc.SendRegisterOTP(t.Context(), "taken@example.com")
	assertAppErr(t, err, apperr.ErrRateLimitExceeded.Code, "please try again later")
	assert.Len(t, sender.dst["taken@example.com"], 1, "闸门命中不得二次投递")
}

// TestRegister_SendOTP_ExistingEmailGateHitNoMail 闸门命中时（如日配额耗尽）不发邮件：
// 经 fakeOTP 的 gateErr 注入验证“闸门优先于投递”的频道。
func TestRegister_SendOTP_ExistingEmailGateHitNoMail(t *testing.T) {
	newObserverLogger(t)
	sender := &testSMTPSender{dst: make(map[string][]string, 1)}
	ms := &registerStore{emailUser: &model.User{ID: "U-1", Email: "taken@example.com", Role: jwtx.RoleCustomer}}
	otp := &fakeOTP{gateErr: apperr.ErrRateLimitExceeded.WithMessage("daily send limit reached")}
	svc := service.NewRegisterService(ms, &fakeCA{}, otp, &fakeAssigner{}, newChallenge(), sender, fakeWithTx())

	err := svc.SendRegisterOTP(t.Context(), "taken@example.com")
	assertAppErr(t, err, apperr.ErrRateLimitExceeded.Code, "daily send limit reached")
	assert.Equal(t, 1, otp.gateCalls)
	assert.Empty(t, sender.dst["taken@example.com"], "闸门命中不得投递任何邮件")
}
