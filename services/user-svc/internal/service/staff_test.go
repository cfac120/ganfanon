package service_test

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// --- mock store / tokenStore ---

type userUpdateCall struct {
	userID   string
	name     string
	language string
}

type roleChangeCall struct {
	userID string
	role   string
}

type statusChangeCall struct {
	userID string
	status string
}

// staffStore 内嵌 store.Store（未覆写方法调用即 panic），仅覆写员工管理路径。
// ops 记录跨依赖调用顺序（与 fakeTokenStore 共享，断言"先吊销后落库"）。
type staffStore struct {
	store.Store
	users        map[string]*model.User
	userErr      error
	getUserCalls int
	ops          *[]string

	listUsers []*model.User
	listTotal int64
	listErr   error
	listCalls int
	gotQuery  store.StaffQuery

	createErr error
	created   []*model.User

	updateErr error
	updates   []userUpdateCall

	roleErr     error
	roleChanges []roleChangeCall

	statusErr     error
	statusChanges []statusChangeCall

	roleIDs    []string
	roleIDsErr error
}

func (m *staffStore) GetUserByID(_ context.Context, userID string) (*model.User, error) {
	m.getUserCalls++
	if m.userErr != nil {
		return nil, m.userErr
	}
	if u, ok := m.users[userID]; ok {
		return u, nil
	}
	return nil, model.ErrUserNotFound
}

func (m *staffStore) ListStaff(_ context.Context, q store.StaffQuery) ([]*model.User, int64, error) {
	m.listCalls++
	m.gotQuery = q
	if m.listErr != nil {
		return nil, 0, m.listErr
	}
	return m.listUsers, m.listTotal, nil
}

func (m *staffStore) CreateUserTx(_ context.Context, _ *sql.Tx, u *model.User) error {
	if m.createErr != nil {
		return m.createErr
	}
	m.created = append(m.created, u)
	return nil
}

func (m *staffStore) UpdateUserTx(_ context.Context, _ *sql.Tx, userID, name, language string) error {
	if m.updateErr != nil {
		return m.updateErr
	}
	m.updates = append(m.updates, userUpdateCall{userID: userID, name: name, language: language})
	return nil
}

func (m *staffStore) UpdateRoleTx(_ context.Context, _ *sql.Tx, userID, role string) error {
	if m.roleErr != nil {
		return m.roleErr
	}
	if m.ops != nil {
		*m.ops = append(*m.ops, "role:"+userID)
	}
	m.roleChanges = append(m.roleChanges, roleChangeCall{userID: userID, role: role})
	return nil
}

func (m *staffStore) UpdateStatus(_ context.Context, userID, status string) error {
	if m.statusErr != nil {
		return m.statusErr
	}
	m.statusChanges = append(m.statusChanges, statusChangeCall{userID: userID, status: status})
	return nil
}

func (m *staffStore) GetUserIDsByRoles(_ context.Context, _ []string, _ bool) ([]string, error) {
	if m.roleIDsErr != nil {
		return nil, m.roleIDsErr
	}
	return m.roleIDs, nil
}

// fakeTokenStore 实现 store.TokenStore，仅 RevokeAll 有意义；
// 调用顺序记入共享 ops 切片（断言 fail-closed 先吊销后落库）。
type fakeTokenStore struct {
	revokeErr error
	ops       *[]string
	revoked   []string
}

// 未使用的方法返回 error（而非静默成功）：StaffService 只应调用 RevokeAll，
// 若将来误用其它方法，测试立即暴露。
func (f *fakeTokenStore) Issue(context.Context, string, string, string, string, time.Time) error {
	return errUnexpectedTokenStoreCall
}

func (f *fakeTokenStore) Rotate(context.Context, string, string, string, string, time.Time) (store.RotateResult, error) {
	return store.RotateResult{}, errUnexpectedTokenStoreCall
}

func (f *fakeTokenStore) Reissue(context.Context, string, string, string, string, time.Time) error {
	return errUnexpectedTokenStoreCall
}

func (f *fakeTokenStore) Entry(context.Context, string, string) (store.RefreshEntry, bool, error) {
	return store.RefreshEntry{}, false, errUnexpectedTokenStoreCall
}

func (f *fakeTokenStore) LookupUser(context.Context, string) (string, bool, error) {
	return "", false, errUnexpectedTokenStoreCall
}

func (f *fakeTokenStore) RevokedAt(context.Context, string) (time.Time, error) {
	return time.Time{}, nil
}

// errUnexpectedTokenStoreCall 标记"测试替身被调用到不该调用的方法"。
var errUnexpectedTokenStoreCall = errors.New("unexpected token store call in staff tests")

func (f *fakeTokenStore) RevokeAll(_ context.Context, userID string) error {
	if f.revokeErr != nil {
		return f.revokeErr
	}
	f.revoked = append(f.revoked, userID)
	if f.ops != nil {
		*f.ops = append(*f.ops, "revoke:"+userID)
	}
	return nil
}

// staffUserSQLRows 构造 sqlmock 的 users 18 列行（销售角色，带工号），
// 供编辑路径的真实 store（newSQLStore）使用。
func staffUserSQLRows() *sqlmock.Rows {
	now := time.Now()
	return sqlmock.NewRows([]string{
		"id", "email", "name", "password_hash", "region_id", "country", "language", "role", "status",
		"sales_id", "employee_no", "cert_id", "cert_status", "cert_issued_at", "must_change_password", "disabled_at", "created_at", "updated_at",
	}).AddRow("ST-1", "sales@example.com", "Bob", "hash", int8(1), "US", "en", model.RoleSales, model.UserStatusActive,
		nil, "E-001", nil, nil, nil, false, nil, now, now)
}

// validSeedCfg 合法的 seed-admin 配置（对应 BOOTSTRAP_ADMIN_* 7 个 env）。
func validSeedCfg() service.SeedAdminConfig {
	return service.SeedAdminConfig{
		Email:      "root@example.com",
		Password:   "RootPass1",
		Name:       "Root Admin",
		EmployeeNo: "E-000",
		RegionID:   1,
		Country:    "CN",
		Language:   "zh",
	}
}

// --- U18 员工列表/详情 ---

// TestStaffList_SearchRolePaginate 搜索/角色过滤串原样透传（LIKE 通配符转义
// 在 store 层 escapeLike 完成）；GC23 分页缺省归一化（1/20）、page_size 超限
// → 400 且不查库。
func TestStaffList_SearchRolePaginate(t *testing.T) {
	newObserverLogger(t)
	now := time.Now().Truncate(time.Second)
	ms := &staffStore{
		listUsers: []*model.User{
			{ID: "ST-1", Email: "sales@example.com", Name: "Bob", Role: model.RoleSales,
				Status: model.UserStatusActive, Country: "US", RegionID: 1, Language: "en",
				EmployeeNo: strPtr("E-001"), CreatedAt: now},
		},
		listTotal: 1,
	}
	svc := service.NewStaffService(ms, nil, fakeWithTx())

	resp, err := svc.ListStaff(t.Context(), store.StaffQuery{Search: "b%ob_", Role: model.RoleSales})
	require.NoError(t, err)
	assert.Equal(t, "b%ob_", ms.gotQuery.Search, "搜索串原样透传，转义由 store 层负责")
	assert.Equal(t, model.RoleSales, ms.gotQuery.Role)
	assert.Equal(t, 1, resp.Page, "page 缺省归一化为 1")
	assert.Equal(t, 20, resp.PageSize, "page_size 缺省归一化为 20")
	assert.Equal(t, int64(1), resp.Total)
	require.Len(t, resp.Items, 1)
	assert.Equal(t, "ST-1", resp.Items[0].ID)
	require.NotNil(t, resp.Items[0].EmployeeNo)
	assert.Equal(t, "E-001", *resp.Items[0].EmployeeNo)

	_, err = svc.ListStaff(t.Context(), store.StaffQuery{PageSize: 101})
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Equal(t, 1, ms.listCalls, "分页参数非法不得查库")
}

// TestStaffGet 员工详情字段映射；不存在/非员工角色 → 404（路径对象恒为员工）。
func TestStaffGet(t *testing.T) {
	newObserverLogger(t)
	ms := &staffStore{users: map[string]*model.User{
		"ST-1": {ID: "ST-1", Email: "sales@example.com", Name: "Bob", Role: model.RoleSales,
			Status: model.UserStatusActive, Country: "US", RegionID: 1, Language: "en",
			EmployeeNo: strPtr("E-001"), MustChangePassword: true},
		"C-1": {ID: "C-1", Role: model.RoleCustomer},
	}}
	svc := service.NewStaffService(ms, nil, fakeWithTx())

	item, err := svc.GetStaff(t.Context(), "ST-1")
	require.NoError(t, err)
	require.NotNil(t, item)
	assert.Equal(t, "Bob", item.Name)
	assert.Equal(t, model.RoleSales, item.Role)
	assert.True(t, item.MustChangePassword)

	_, err = svc.GetStaff(t.Context(), "ST-X")
	assertAppErr(t, err, apperr.ErrNotFound.Code)

	_, err = svc.GetStaff(t.Context(), "C-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code) // 非员工角色不得经员工详情端点访问
}

// --- U18 员工创建 ---

// TestStaffCreate 创建成功：断言落库 must_change_password=1（初始密码由创建者
// 指定故首登必换）、角色/状态/工号随行写入、密码为 bcrypt 哈希；
// 审计 staff_created（field=role/operator_id）。
func TestStaffCreate(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &staffStore{}
	svc := service.NewStaffService(ms, nil, fakeWithTx())

	item, err := svc.Create(t.Context(), service.StaffCreateReq{
		Email:      "new@example.com",
		Password:   "Passw0rd1",
		Name:       "  Carol  ",
		EmployeeNo: "E-002",
		RegionID:   2,
		Country:    "DE",
		Language:   "de",
		Role:       model.RoleSales,
	}, "ROOT-1")
	require.NoError(t, err)
	require.Len(t, ms.created, 1)
	u := ms.created[0]
	assert.NotEmpty(t, u.ID)
	assert.Equal(t, "Carol", u.Name, "姓名 trim 后落库")
	assert.Equal(t, model.RoleSales, u.Role)
	assert.Equal(t, model.UserStatusActive, u.Status)
	assert.True(t, u.MustChangePassword, "员工创建必须置 must_change_password=1")
	require.NotNil(t, u.EmployeeNo)
	assert.Equal(t, "E-002", *u.EmployeeNo)
	assert.Nil(t, u.CertID, "员工无 CA 证书")
	require.NotEqual(t, "Passw0rd1", u.PasswordHash, "密码必须哈希落库")
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("Passw0rd1")))
	require.NotNil(t, item)
	assert.Equal(t, u.ID, item.ID)

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1, "创建成功恰好写一条审计")
	fields := audits[0].ContextMap()
	assert.Equal(t, "staff_created", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "user:"+u.ID, fields["resource"])
	assert.Equal(t, "ROOT-1", fields["user_id"], "审计操作者为创建人")
	assert.Equal(t, model.RoleSales, fields["role"])
	assert.Equal(t, "ROOT-1", fields["operator_id"])
}

// TestStaffCreate_Validation 弱密码/缺省必填/禁止角色 → 400 不落库
// （密码强度与注册同款：min 8 位含字母+数字；三列 NOT NULL 无默认值不可缺省；
// 角色限定 5 内部角色，禁止创建 customer/supplier）。
func TestStaffCreate_Validation(t *testing.T) {
	base := func() service.StaffCreateReq {
		return service.StaffCreateReq{
			Email:      "new@example.com",
			Password:   "Passw0rd1",
			Name:       "Carol",
			EmployeeNo: "E-002",
			RegionID:   2,
			Country:    "DE",
			Language:   "de",
			Role:       model.RoleSales,
		}
	}
	cases := []struct {
		name   string
		mutate func(*service.StaffCreateReq)
	}{
		{"密码少于8位", func(r *service.StaffCreateReq) { r.Password = "Pa1" }},
		{"密码纯数字", func(r *service.StaffCreateReq) { r.Password = "12345678" }},
		{"密码纯字母", func(r *service.StaffCreateReq) { r.Password = "abcdefgh" }},
		{"姓名为空", func(r *service.StaffCreateReq) { r.Name = "   " }},
		{"工号为空", func(r *service.StaffCreateReq) { r.EmployeeNo = "" }},
		{"region_id 缺省", func(r *service.StaffCreateReq) { r.RegionID = 0 }},
		{"region_id 非法", func(r *service.StaffCreateReq) { r.RegionID = 10 }},
		{"country 非法", func(r *service.StaffCreateReq) { r.Country = "XX" }},
		{"language 非法", func(r *service.StaffCreateReq) { r.Language = "klingon" }},
		{"禁止创建 customer", func(r *service.StaffCreateReq) { r.Role = model.RoleCustomer }},
		{"禁止创建 supplier", func(r *service.StaffCreateReq) { r.Role = model.RoleSupplier }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			newObserverLogger(t)
			ms := &staffStore{}
			svc := service.NewStaffService(ms, nil, fakeWithTx())

			req := base()
			tc.mutate(&req)
			_, err := svc.Create(t.Context(), req, "ROOT-1")
			assertAppErr(t, err, apperr.ErrInvalidParam.Code)
			assert.Empty(t, ms.created, "校验失败不得落库")
		})
	}
}

// TestStaffCreate_DuplicateEmail 邮箱唯一键冲突（store 1062 哨兵）→ 409。
func TestStaffCreate_DuplicateEmail(t *testing.T) {
	newObserverLogger(t)
	ms := &staffStore{createErr: model.ErrEmailDuplicate}
	svc := service.NewStaffService(ms, nil, fakeWithTx())

	_, err := svc.Create(t.Context(), service.StaffCreateReq{
		Email:      "dup@example.com",
		Password:   "Passw0rd1",
		Name:       "Carol",
		EmployeeNo: "E-002",
		RegionID:   2,
		Country:    "DE",
		Language:   "de",
		Role:       model.RoleSales,
	}, "ROOT-1")
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
}

// TestStaffCreate_DuplicateEmployeeNo 工号唯一键冲突（store 1062 哨兵）→ 409。
func TestStaffCreate_DuplicateEmployeeNo(t *testing.T) {
	newObserverLogger(t)
	ms := &staffStore{createErr: model.ErrEmployeeNoDuplicate}
	svc := service.NewStaffService(ms, nil, fakeWithTx())

	_, err := svc.Create(t.Context(), service.StaffCreateReq{
		Email:      "new@example.com",
		Password:   "Passw0rd1",
		Name:       "Carol",
		EmployeeNo: "E-001",
		RegionID:   2,
		Country:    "DE",
		Language:   "de",
		Role:       model.RoleSales,
	}, "ROOT-1")
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
}

// --- U18 员工编辑 ---

// TestStaffUpdate_Basic 编辑 name/language（无角色变更）：不吊销会话、
// 不变更角色；审计 staff_updated。
func TestStaffUpdate_Basic(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &staffStore{users: map[string]*model.User{
		"ST-1": {ID: "ST-1", Name: "Bob", Role: model.RoleSales, Language: "en"},
	}}
	ts := &fakeTokenStore{}
	svc := service.NewStaffService(ms, ts, fakeWithTx())

	// name 未变（仅 trim）不触发 UserNameChanged 事件（事件路径由
	// TestStaffUpdate_NameChanged_EmitsEvent 的 sqlmock 真实事务覆盖）
	err := svc.Update(t.Context(), "ST-1", service.StaffUpdateReq{
		Name:     "  Bob  ",
		Language: "zh",
	}, "ROOT-1")
	require.NoError(t, err)
	require.Len(t, ms.updates, 1)
	assert.Equal(t, userUpdateCall{userID: "ST-1", name: "Bob", language: "zh"}, ms.updates[0])
	assert.Empty(t, ts.revoked, "无角色变更不得吊销会话")
	assert.Empty(t, ms.roleChanges)

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "staff_updated", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "user:ST-1", fields["resource"])
	assert.Equal(t, "ROOT-1", fields["user_id"])
}

// TestStaffUpdate_NameChanged_EmitsEvent 编辑含 name 变更时同事务写
// UserNameChanged outbox（事件为审计账——订单冗余名称列为下单时一次性快照，
// 不随事件回写，ganfanon.md S4/S5 快照口径；与 U16 本人改名同口径）。
func TestStaffUpdate_NameChanged_EmitsEvent(t *testing.T) {
	recorded := newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)

	mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
		WithArgs("ST-1").
		WillReturnRows(staffUserSQLRows())
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET name = ?, language = ? WHERE id = ?")).
		WithArgs("Bob Lee", "zh", "ST-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	pa := &userNameChangedPayloadArg{}
	aggArg := &valueArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), aggArg, "UserNameChanged", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewStaffService(ms, nil, withTx)

	err := svc.Update(t.Context(), "ST-1", service.StaffUpdateReq{
		Name:     "  Bob Lee  ",
		Language: "zh",
	}, "ROOT-1")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet(), "name/language UPDATE 与 outbox INSERT 必须同事务")
	assert.Equal(t, "ST-1", aggArg.got, "outbox aggregate_id = user_id")
	assert.Equal(t, "ST-1", pa.parsed.UserID)
	assert.Equal(t, "Bob Lee", pa.parsed.NewName)

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	assert.Equal(t, "staff_updated", audits[0].ContextMap()["action"])
}

// TestStaffUpdate_RoleChange 带 role 更新 → RevokeAll 先被调（fail-closed
// 先吊销后落库）→ 事务内 UpdateUserTx + UpdateRoleTx → 审计 role_changed
// （AD65 角色分配经编辑端点完成，无独立端点）。
func TestStaffUpdate_RoleChange(t *testing.T) {
	recorded := newObserverLogger(t)
	var ops []string
	ms := &staffStore{
		users: map[string]*model.User{
			"ST-1": {ID: "ST-1", Name: "Bob", Role: model.RoleSales, Language: "en"},
		},
		ops: &ops,
	}
	ts := &fakeTokenStore{ops: &ops}
	svc := service.NewStaffService(ms, ts, fakeWithTx())

	err := svc.Update(t.Context(), "ST-1", service.StaffUpdateReq{
		Name:     "Bob",
		Language: "en",
		Role:     model.RoleAdmin,
	}, "ROOT-1")
	require.NoError(t, err)
	require.Len(t, ms.roleChanges, 1)
	assert.Equal(t, roleChangeCall{userID: "ST-1", role: model.RoleAdmin}, ms.roleChanges[0])
	require.Len(t, ops, 2)
	assert.Equal(t, "revoke:ST-1", ops[0], "RevokeAll 必须先于落库（fail-closed）")
	assert.Equal(t, "role:ST-1", ops[1])

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1, "role 变更审计一条（action=role_changed）")
	fields := audits[0].ContextMap()
	assert.Equal(t, "role_changed", fields["action"])
	assert.Equal(t, "user:ST-1", fields["resource"])
	assert.Equal(t, "ROOT-1", fields["user_id"])
}

// TestStaffUpdate_RoleChange_RevokeFails RevokeAll 失败 → 503 且角色不变更
// （未落库，重试可恢复）。
func TestStaffUpdate_RoleChange_RevokeFails(t *testing.T) {
	newObserverLogger(t)
	ms := &staffStore{users: map[string]*model.User{
		"ST-1": {ID: "ST-1", Name: "Bob", Role: model.RoleSales, Language: "en"},
	}}
	ts := &fakeTokenStore{revokeErr: assert.AnError}
	svc := service.NewStaffService(ms, ts, fakeWithTx())

	err := svc.Update(t.Context(), "ST-1", service.StaffUpdateReq{
		Name:     "Bob",
		Language: "en",
		Role:     model.RoleAdmin,
	}, "ROOT-1")
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Empty(t, ms.roleChanges, "吊销失败角色不得变更")
	assert.Empty(t, ms.updates, "吊销失败基本信息也不得落库")
}

// TestStaffUpdate_InvalidRole 角色变更仅限 5 内部角色（禁止改为
// customer/supplier）→ 400，不吊销不落库；目标不存在 → 404。
func TestStaffUpdate_InvalidRole(t *testing.T) {
	t.Run("改为 customer 拒绝", func(t *testing.T) {
		newObserverLogger(t)
		ms := &staffStore{users: map[string]*model.User{
			"ST-1": {ID: "ST-1", Name: "Bob", Role: model.RoleSales, Language: "en"},
		}}
		ts := &fakeTokenStore{}
		svc := service.NewStaffService(ms, ts, fakeWithTx())

		err := svc.Update(t.Context(), "ST-1", service.StaffUpdateReq{
			Name: "Bob", Language: "en", Role: model.RoleCustomer,
		}, "ROOT-1")
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Empty(t, ts.revoked)
		assert.Empty(t, ms.roleChanges)
	})

	t.Run("目标不存在", func(t *testing.T) {
		newObserverLogger(t)
		ms := &staffStore{}
		svc := service.NewStaffService(ms, nil, fakeWithTx())

		err := svc.Update(t.Context(), "ST-X", service.StaffUpdateReq{
			Name: "Bob", Language: "en",
		}, "ROOT-1")
		assertAppErr(t, err, apperr.ErrNotFound.Code)
	})
}

// --- U18 禁用/启用 ---

// TestStaffSetStatus 禁用：先吊销全部会话（fail-closed，refresh 不校验
// status，不吊销则被禁用者既有 refresh 可持续续期 7d）再置 disabled，
// 审计 staff_disabled；启用：不吊销，审计 staff_enabled；
// 吊销失败 → 503 且状态不变；目标不存在 → 404。
func TestStaffSetStatus(t *testing.T) {
	t.Run("禁用成功", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms := &staffStore{users: map[string]*model.User{
			"ST-1": {ID: "ST-1", Role: model.RoleSales, Status: model.UserStatusActive},
		}}
		ts := &fakeTokenStore{}
		svc := service.NewStaffService(ms, ts, fakeWithTx())

		err := svc.SetStatus(t.Context(), "ST-1", "disable", "ROOT-1")
		require.NoError(t, err)
		assert.Equal(t, []string{"ST-1"}, ts.revoked, "禁用必须吊销全部会话")
		require.Len(t, ms.statusChanges, 1)
		assert.Equal(t, statusChangeCall{userID: "ST-1", status: model.UserStatusDisabled}, ms.statusChanges[0])

		audits := recorded.FilterMessage("audit").All()
		require.Len(t, audits, 1)
		fields := audits[0].ContextMap()
		assert.Equal(t, "staff_disabled", fields["action"])
		assert.Equal(t, "user:ST-1", fields["resource"])
	})

	t.Run("启用不吊销", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms := &staffStore{users: map[string]*model.User{
			"ST-1": {ID: "ST-1", Role: model.RoleSales, Status: model.UserStatusDisabled},
		}}
		ts := &fakeTokenStore{}
		svc := service.NewStaffService(ms, ts, fakeWithTx())

		err := svc.SetStatus(t.Context(), "ST-1", "enable", "ROOT-1")
		require.NoError(t, err)
		assert.Empty(t, ts.revoked, "启用不得吊销会话")
		require.Len(t, ms.statusChanges, 1)
		assert.Equal(t, model.UserStatusActive, ms.statusChanges[0].status)

		audits := recorded.FilterMessage("audit").All()
		require.Len(t, audits, 1)
		assert.Equal(t, "staff_enabled", audits[0].ContextMap()["action"])
	})

	t.Run("禁用吊销失败则状态不变", func(t *testing.T) {
		newObserverLogger(t)
		ms := &staffStore{users: map[string]*model.User{
			"ST-1": {ID: "ST-1", Role: model.RoleSales, Status: model.UserStatusActive},
		}}
		ts := &fakeTokenStore{revokeErr: assert.AnError}
		svc := service.NewStaffService(ms, ts, fakeWithTx())

		err := svc.SetStatus(t.Context(), "ST-1", "disable", "ROOT-1")
		assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
		assert.Empty(t, ms.statusChanges, "吊销失败状态不得变更")
	})

	t.Run("目标不存在", func(t *testing.T) {
		newObserverLogger(t)
		ms := &staffStore{}
		svc := service.NewStaffService(ms, nil, fakeWithTx())

		err := svc.SetStatus(t.Context(), "ST-X", "disable", "ROOT-1")
		assertAppErr(t, err, apperr.ErrNotFound.Code)
	})
}

// --- U18 seed-admin 引导 ---

// TestSeedAdmin_CreatesWhenAbsent 无 senior_admin → 事务创建
// （role=senior_admin、must_change_password=1、cert 三字段 NULL、
// region/country/language 经注册同款常量校验）；审计 staff_created
// field=bootstrap。seed-admin 最小装配传 nil tokenStore（不触碰会话）。
func TestSeedAdmin_CreatesWhenAbsent(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &staffStore{roleIDs: nil}
	svc := service.NewStaffService(ms, nil, fakeWithTx())

	err := svc.SeedAdmin(t.Context(), validSeedCfg())
	require.NoError(t, err)
	require.Len(t, ms.created, 1)
	u := ms.created[0]
	assert.Equal(t, model.RoleSeniorAdmin, u.Role)
	assert.Equal(t, model.UserStatusActive, u.Status)
	assert.True(t, u.MustChangePassword, "初始密码带外交付首登必换")
	assert.Nil(t, u.CertID, "员工无 CA 证书")
	assert.Nil(t, u.CertStatus)
	assert.Nil(t, u.CertIssuedAt)
	require.NotNil(t, u.EmployeeNo)
	assert.Equal(t, "E-000", *u.EmployeeNo)
	assert.Equal(t, int8(1), u.RegionID)
	assert.Equal(t, "CN", u.Country)
	assert.Equal(t, "zh", u.Language)
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("RootPass1")))

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "staff_created", fields["action"])
	assert.Equal(t, "user:"+u.ID, fields["resource"])
	assert.Equal(t, "bootstrap", fields["field"])
}

// TestSeedAdmin_Idempotent 已存在 senior_admin → 跳过，不创建不报错。
func TestSeedAdmin_Idempotent(t *testing.T) {
	newObserverLogger(t)
	ms := &staffStore{roleIDs: []string{"ROOT-0"}}
	svc := service.NewStaffService(ms, nil, fakeWithTx())

	err := svc.SeedAdmin(t.Context(), validSeedCfg())
	require.NoError(t, err)
	assert.Empty(t, ms.created, "已存在 senior_admin 不得重复创建")
}

// TestSeedAdmin_MissingEnv BOOTSTRAP_ADMIN_* 任一缺失 → fail-fast
// （env 读取在 cmd 层，service 层以配置字段缺省等价校验）。
func TestSeedAdmin_MissingEnv(t *testing.T) {
	fields := []struct {
		name   string
		mutate func(*service.SeedAdminConfig)
	}{
		{"EMAIL 缺失", func(c *service.SeedAdminConfig) { c.Email = "" }},
		{"PASSWORD 缺失", func(c *service.SeedAdminConfig) { c.Password = "" }},
		{"NAME 缺失", func(c *service.SeedAdminConfig) { c.Name = "" }},
		{"EMPLOYEE_NO 缺失", func(c *service.SeedAdminConfig) { c.EmployeeNo = "" }},
		{"REGION_ID 缺失", func(c *service.SeedAdminConfig) { c.RegionID = 0 }},
		{"COUNTRY 缺失", func(c *service.SeedAdminConfig) { c.Country = "" }},
		{"LANGUAGE 缺失", func(c *service.SeedAdminConfig) { c.Language = "" }},
	}
	for _, f := range fields {
		t.Run(f.name, func(t *testing.T) {
			newObserverLogger(t)
			ms := &staffStore{}
			svc := service.NewStaffService(ms, nil, fakeWithTx())

			cfg := validSeedCfg()
			f.mutate(&cfg)
			err := svc.SeedAdmin(t.Context(), cfg)
			require.Error(t, err, "任一引导凭证缺失必须 fail-fast")
			assert.Empty(t, ms.created)
		})
	}
}

// TestSeedAdmin_InvalidRegion BOOTSTRAP_ADMIN_REGION_ID 非法值（0/10/负数）
// → fail-fast（与注册同款常量校验）。
func TestSeedAdmin_InvalidRegion(t *testing.T) {
	for _, regionID := range []int{0, 10, -1} {
		newObserverLogger(t)
		ms := &staffStore{}
		svc := service.NewStaffService(ms, nil, fakeWithTx())

		cfg := validSeedCfg()
		cfg.RegionID = regionID
		err := svc.SeedAdmin(t.Context(), cfg)
		require.Error(t, err, "region_id=%d 必须 fail-fast", regionID)
		assert.Empty(t, ms.created)
	}
}

// TestSeedAdmin_InvalidCountry BOOTSTRAP_ADMIN_COUNTRY 非法值（"XX"/超长/空）
// → fail-fast（ISO 3166-1 alpha-2 白名单校验）。
func TestSeedAdmin_InvalidCountry(t *testing.T) {
	for _, country := range []string{"XX", "TOOLONG", ""} {
		newObserverLogger(t)
		ms := &staffStore{}
		svc := service.NewStaffService(ms, nil, fakeWithTx())

		cfg := validSeedCfg()
		cfg.Country = country
		err := svc.SeedAdmin(t.Context(), cfg)
		require.Error(t, err, "country=%q 必须 fail-fast", country)
		assert.Empty(t, ms.created)
	}
}
