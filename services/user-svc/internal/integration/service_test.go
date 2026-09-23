//go:build integration
// +build integration

package integration_test

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireAppErr 断言错误为指定业务码的 AppError 并返回（集成测试只关心码级语义，
// 具体文案由单元测试锁定）。
func requireAppErr(t *testing.T, err error, code int) *apperr.AppError {
	t.Helper()
	var ae *apperr.AppError
	require.ErrorAs(t, err, &ae, "expect AppError with code %d, got %v", code, err)
	require.Equal(t, code, ae.Code)
	return ae
}

// outboxRow 供直接查库断言 outbox 行（集成测试验证同事务落行与 payload）。
type outboxRow struct {
	ID          string          `db:"id"`
	AggregateID string          `db:"aggregate_id"`
	EventType   string          `db:"event_type"`
	Payload     json.RawMessage `db:"payload"`
}

func queryOutbox(t *testing.T, database *sql.DB, eventType string) []outboxRow {
	t.Helper()
	rows, err := database.QueryContext(t.Context(),
		"SELECT id, aggregate_id, event_type, payload FROM outbox WHERE event_type = ?", eventType)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var out []outboxRow
	for rows.Next() {
		var r outboxRow
		require.NoError(t, rows.Scan(&r.ID, &r.AggregateID, &r.EventType, &r.Payload))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// =============================================================================
// 注册 Saga — 真实 MySQL + Redis（OTP/限频）+ 假 CA/邮件
// =============================================================================

func TestIntegration_RegisterSaga_Customer(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	rdb := integrationRedis(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()
	txFunc := newTxFunc(database)

	// 预置一名在岗销售：客户注册自动分配的候选集
	sales := baseUser(model.RoleSales, "sales@corp.com")
	salesID := seedUserWithPassword(t, database, st, sales, "SalesPass1")

	mailer := newRecordingMailer()
	ca := newFakeCA()
	otpSvc := service.NewOTPService(rdb, mailer)
	registerSvc := service.NewRegisterService(st, ca, otpSvc, service.NewAssigner(st), txFunc)

	// 大小写混写的邮箱入口：归一化后与落库/限频同口径
	code, err := otpSvc.SendOTP(ctx, "Cust.One@Example.COM")
	require.NoError(t, err)
	require.NotEmpty(t, code)

	resp, err := registerSvc.Register(ctx, service.RegisterReq{
		Email:        "CUST.one@Example.com",
		Password:     "CustPass1",
		Name:         "Cust One",
		Country:      "CN",
		RegionID:     1,
		Language:     "en",
		PublicKeyPem: "-----BEGIN PUBLIC KEY-----\ntest\n-----END PUBLIC KEY-----",
		Code:         code,
	})
	require.NoError(t, err)
	require.NotEmpty(t, resp.UserID)
	assert.Equal(t, "cust.one@example.com", resp.Email, "响应邮箱必须归一化")
	assert.Equal(t, salesID, resp.SalesID, "无显式工号时自动分配唯一在岗销售")
	assert.False(t, resp.SalesBindFallBack)

	// 落库核验：归一化邮箱可查、证书三字段随行直写、客户即时 active
	u, err := st.GetUserByEmail(ctx, "cust.one@example.com")
	require.NoError(t, err)
	assert.Equal(t, resp.UserID, u.ID)
	assert.Equal(t, model.RoleCustomer, u.Role)
	assert.Equal(t, model.UserStatusActive, u.Status)
	require.NotNil(t, u.CertID)
	assert.Equal(t, resp.CertID, *u.CertID)
	require.NotNil(t, u.CertStatus)
	assert.Equal(t, "active", *u.CertStatus)
	require.NotNil(t, u.CertIssuedAt)
	require.NotNil(t, u.SalesID)
	assert.Equal(t, salesID, *u.SalesID)
	assert.Nil(t, u.EmployeeNo)

	// 客户注册不产生 outbox 事件（仅供应商注册写 #31）
	assert.Empty(t, queryOutbox(t, database, "SupplierRegistrationSubmitted"))
}

func TestIntegration_RegisterSaga_Supplier_OutboxRow(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	rdb := integrationRedis(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()
	txFunc := newTxFunc(database)

	// #31 target 解析口径：仅 active 的 admin/senior_admin；禁用管理员不得入选
	activeAdmin := baseUser(model.RoleAdmin, "admin-ok@corp.com")
	activeAdminID := seedUserWithPassword(t, database, st, activeAdmin, "AdminPass1")
	senior := baseUser(model.RoleSeniorAdmin, "senior@corp.com")
	seniorID := seedUserWithPassword(t, database, st, senior, "SeniorPass1")
	disabledAdmin := baseUser(model.RoleAdmin, "admin-off@corp.com")
	disabledAdmin.Status = model.UserStatusDisabled
	seedUserWithPassword(t, database, st, disabledAdmin, "AdminPass2")

	mailer := newRecordingMailer()
	ca := newFakeCA()
	otpSvc := service.NewOTPService(rdb, mailer)
	registerSvc := service.NewRegisterService(st, ca, otpSvc, service.NewAssigner(st), txFunc)

	code, err := otpSvc.SendOTP(ctx, "supplier@example.com")
	require.NoError(t, err)

	resp, err := registerSvc.Register(ctx, service.RegisterReq{
		Email:    "supplier@example.com",
		Password: "SupPass12",
		Name:     "Supplier One",
		Country:  "CN",
		RegionID: 1,
		Language: "en",
		Role:     model.RoleSupplier,
		Code:     code,
	})
	require.NoError(t, err)
	assert.Empty(t, resp.SalesID, "供应商不参与销售分配")

	// 供应商落库为待审核（U20）
	u, err := st.GetUserByEmail(ctx, "supplier@example.com")
	require.NoError(t, err)
	assert.Equal(t, model.UserStatusPendingReview, u.Status)
	assert.Nil(t, u.SalesID)

	// #31 outbox 行与 users 同事务落行：event_type PascalCase、target 仅含在岗管理员
	rows := queryOutbox(t, database, "SupplierRegistrationSubmitted")
	require.Len(t, rows, 1, "供应商注册必须同事务写 #31 事件")
	assert.Equal(t, resp.UserID, rows[0].AggregateID)
	var payload struct {
		SupplierID    string   `json:"supplier_id"`
		Email         string   `json:"email"`
		TargetUserIDs []string `json:"target_user_ids"`
	}
	require.NoError(t, json.Unmarshal(rows[0].Payload, &payload))
	assert.Equal(t, resp.UserID, payload.SupplierID)
	assert.Equal(t, "supplier@example.com", payload.Email)
	assert.ElementsMatch(t, []string{activeAdminID, seniorID}, payload.TargetUserIDs,
		"target 仅含 active 的 admin/senior_admin")
}

func TestIntegration_Register_DuplicateEmail_Conflict(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	rdb := integrationRedis(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()
	txFunc := newTxFunc(database)

	otpSvc := service.NewOTPService(rdb, newRecordingMailer())
	registerSvc := service.NewRegisterService(st, newFakeCA(), otpSvc, service.NewAssigner(st), txFunc)

	register := func(email string) error {
		code, err := otpSvc.SendOTP(ctx, email)
		require.NoError(t, err)
		_, err = registerSvc.Register(ctx, service.RegisterReq{
			Email: email, Password: "DupPass12", Name: "Dup", Country: "CN",
			RegionID: 1, Language: "en", Code: code,
		})
		return err
	}

	require.NoError(t, register("dup@example.com"))

	// 归一化后同一邮箱共用 60s 发送闸门：测试直接清闸门键，聚焦冲突语义本身
	rdb.Del(ctx, "user:otp:send:dup@example.com")

	// 大小写变体与已注册邮箱归一化同值：预检查命中 → 409，不产生孤儿证书
	ca := newFakeCA()
	registerSvc2 := service.NewRegisterService(st, ca, otpSvc, service.NewAssigner(st), txFunc)
	code, err := otpSvc.SendOTP(ctx, "dup@example.com")
	require.NoError(t, err)
	_, err = registerSvc2.Register(ctx, service.RegisterReq{
		Email: "DUP@Example.com", Password: "DupPass12", Name: "Dup", Country: "CN",
		RegionID: 1, Language: "en", Code: code,
	})
	requireAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	assert.Zero(t, ca.issuedCount(), "预检查拦截后不得调用 CA 签发")
}

// =============================================================================
// 认证链路 — 真实 Redis token store（轮换/复用检测/改密全量吊销/登出）
// =============================================================================

func TestIntegration_AuthLifecycle_RealRedis(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	rdb := integrationRedis(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()
	txFunc := newTxFunc(database)

	u := baseUser(model.RoleCustomer, "auth@example.com")
	userID := seedUserWithPassword(t, database, st, u, "OldPass123")

	authSvc := service.NewAuthService(st, store.NewRedisTokenStore(rdb), rdb, "it-secret", txFunc)

	// 登录：双 token 签发
	tokens, err := authSvc.Login(ctx, "AUTH@Example.com", "OldPass123")
	require.NoError(t, err, "大写邮箱入口与存储归一化同值")
	require.NotEmpty(t, tokens.AccessToken)
	require.NotEmpty(t, tokens.RefreshToken)
	assert.False(t, tokens.MustChangePassword)

	// 轮换：旧条目 active → used 并签发新 token（J8 / U24）
	access2, refresh2, err := authSvc.Refresh(ctx, tokens.RefreshToken)
	require.NoError(t, err)
	require.NotEmpty(t, access2)
	require.NotEmpty(t, refresh2)
	require.NotEqual(t, tokens.RefreshToken, refresh2)

	// 窗口内复用旧 refresh（≤60s）：视为并发/重试，返回同一条 refresh2，不新发（J9）
	_, again, err := authSvc.Refresh(ctx, tokens.RefreshToken)
	require.NoError(t, err)
	require.Equal(t, refresh2, again, "60s 内复用必须返回 replaced_by 指向的同一条 token")

	// 改密：先吊销全部会话——改密前取得的 refresh 全部失效
	require.NoError(t, authSvc.ChangePassword(ctx, userID, "OldPass123", "NewPass456"))

	_, _, err = authSvc.Refresh(ctx, refresh2)
	requireAppErr(t, err, apperr.ErrUnauthorized.Code)

	_, err = authSvc.Login(ctx, "auth@example.com", "OldPass123")
	requireAppErr(t, err, apperr.ErrUnauthorized.Code)

	tokens3, err := authSvc.Login(ctx, "auth@example.com", "NewPass456")
	require.NoError(t, err)

	// 登出：全量吊销后最新 refresh 亦失效
	require.NoError(t, authSvc.Logout(ctx, userID))
	_, _, err = authSvc.Refresh(ctx, tokens3.RefreshToken)
	requireAppErr(t, err, apperr.ErrUnauthorized.Code)
}

// =============================================================================
// OTP 限频与作废 — 真实 Redis（Lua 脚本/闸门回滚/失败计数）
// =============================================================================

func TestIntegration_OTP_GateAndRollback_RealRedis(t *testing.T) {
	skipIfShort(t)
	rdb := integrationRedis(t)
	ctx := t.Context()
	const email = "gate@example.com"

	otpOK := service.NewOTPService(rdb, newRecordingMailer())

	_, err := otpOK.SendOTP(ctx, email)
	require.NoError(t, err)

	// 60s 闸门：窗口内第二次直接 429
	_, err = otpOK.SendOTP(ctx, email)
	requireAppErr(t, err, apperr.ErrRateLimitExceeded.Code)

	// 发送失败回滚：闸门 compare-and-del + 日计数 DECR（真实 Lua 路径），
	// 回滚成功后同一邮箱可立即重发（无需等 60s）
	otpFail := service.NewOTPService(rdb, failingMailer{})
	_, err = otpFail.SendOTP(ctx, "rollback@example.com")
	requireAppErr(t, err, apperr.ErrServiceUnavailable.Code)

	_, err = otpOK.SendOTP(ctx, "rollback@example.com")
	require.NoError(t, err, "发送失败回滚后 60s 闸门不得残留")
}

func TestIntegration_OTP_ThreeStrikesInvalidate_RealRedis(t *testing.T) {
	skipIfShort(t)
	rdb := integrationRedis(t)
	ctx := t.Context()
	const email = "strike@example.com"

	otpSvc := service.NewOTPService(rdb, newRecordingMailer())
	code, err := otpSvc.SendOTP(ctx, email)
	require.NoError(t, err)

	// 前两次错误：非消耗读，码仍有效
	require.Error(t, otpSvc.VerifyOTP(ctx, email, "000000"))
	require.Error(t, otpSvc.VerifyOTP(ctx, email, "000001"))

	// 第三次错误即作废该码
	err = otpSvc.VerifyOTP(ctx, email, "000002")
	requireAppErr(t, err, apperr.ErrInvalidParam.Code)

	// 作废后即使正确码也拒绝
	err = otpSvc.VerifyOTP(ctx, email, code)
	requireAppErr(t, err, apperr.ErrInvalidParam.Code)
}

// =============================================================================
// 员工与审核 — seed-admin 幂等 / 首登强制改密 / 供应商审核事件
// =============================================================================

func TestIntegration_SeedAdmin_Idempotent(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	rdb := integrationRedis(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()
	txFunc := newTxFunc(database)

	staffSvc := service.NewStaffService(st, store.NewRedisTokenStore(rdb), txFunc)
	cfg := service.SeedAdminConfig{
		Email: "Root@Boot.com", Password: "BootPass1", Name: "Root Admin",
		EmployeeNo: "E0001", RegionID: 1, Country: "CN", Language: "en",
	}

	require.NoError(t, staffSvc.SeedAdmin(ctx, cfg))

	// 邮箱归一化落库 + senior_admin + 首登强制改密
	u, err := st.GetUserByEmail(ctx, "root@boot.com")
	require.NoError(t, err)
	assert.Equal(t, model.RoleSeniorAdmin, u.Role)
	assert.True(t, u.MustChangePassword)

	// 二次引导幂等：不新建用户（禁用中的不算在岗，但此处无禁用项，行数为 1）
	require.NoError(t, staffSvc.SeedAdmin(ctx, cfg))
	ids, err := st.GetUserIDsByRoles(ctx, []string{model.RoleSeniorAdmin}, false)
	require.NoError(t, err)
	assert.Len(t, ids, 1, "重复引导不得创建第二个 senior_admin")
}

func TestIntegration_StaffCreate_FirstLoginMustChangePassword(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	rdb := integrationRedis(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()
	txFunc := newTxFunc(database)

	operator := baseUser(model.RoleAdmin, "op@corp.com")
	operatorID := seedUserWithPassword(t, database, st, operator, "OpPass123")

	tokenStore := store.NewRedisTokenStore(rdb)
	staffSvc := service.NewStaffService(st, tokenStore, txFunc)

	item, err := staffSvc.Create(ctx, service.StaffCreateReq{
		Email: "New.Sales@Corp.com", Password: "TempPass1", Name: "New Sales",
		EmployeeNo: "S1001", RegionID: 1, Country: "CN", Language: "en",
		Role: model.RoleSales,
	}, operatorID)
	require.NoError(t, err)
	assert.True(t, item.MustChangePassword)
	assert.Equal(t, "new.sales@corp.com", item.Email)

	// 首登返回强制改密标记（真实 bcrypt 校验 + Redis token 签发）
	authSvc := service.NewAuthService(st, tokenStore, rdb, "it-secret", txFunc)
	tokens, err := authSvc.Login(ctx, "new.sales@corp.com", "TempPass1")
	require.NoError(t, err)
	assert.True(t, tokens.MustChangePassword, "员工首登必须携带强制改密标记")

	// 首登强制改密后标记清除
	require.NoError(t, authSvc.ChangePassword(ctx, item.ID, "TempPass1", "RealPass9"))
	tokens2, err := authSvc.Login(ctx, "new.sales@corp.com", "RealPass9")
	require.NoError(t, err)
	assert.False(t, tokens2.MustChangePassword)
}

func TestIntegration_SupplierReview_ApproveEmitsEvent(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	rdb := integrationRedis(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()
	txFunc := newTxFunc(database)

	// 走完整注册 Saga 产出待审核供应商
	otpSvc := service.NewOTPService(rdb, newRecordingMailer())
	registerSvc := service.NewRegisterService(st, newFakeCA(), otpSvc, service.NewAssigner(st), txFunc)
	code, err := otpSvc.SendOTP(ctx, "review-me@example.com")
	require.NoError(t, err)
	resp, err := registerSvc.Register(ctx, service.RegisterReq{
		Email: "review-me@example.com", Password: "SupPass12", Name: "Review Me",
		Country: "CN", RegionID: 1, Language: "en", Role: model.RoleSupplier, Code: code,
	})
	require.NoError(t, err)

	supplierSvc := service.NewSupplierService(st, txFunc)
	require.NoError(t, supplierSvc.Review(ctx, resp.UserID, "approve", "", "admin-1"))

	// 状态翻转为 active
	u, err := st.GetUserByID(ctx, resp.UserID)
	require.NoError(t, err)
	assert.Equal(t, model.UserStatusActive, u.Status)

	// #32 审核结果事件同事务落行，target 为供应商本人
	rows := queryOutbox(t, database, "SupplierReviewCompleted")
	require.Len(t, rows, 1)
	assert.Equal(t, resp.UserID, rows[0].AggregateID)
	var payload struct {
		Result        string   `json:"result"`
		TargetUserIDs []string `json:"target_user_ids"`
	}
	require.NoError(t, json.Unmarshal(rows[0].Payload, &payload))
	assert.Equal(t, "approved", payload.Result)
	assert.Equal(t, []string{resp.UserID}, payload.TargetUserIDs)

	// 重复审核：状态闸门拒绝（409）
	err = supplierSvc.Review(ctx, resp.UserID, "approve", "", "admin-1")
	requireAppErr(t, err, apperr.ErrFailedPrecondition.Code)
}
