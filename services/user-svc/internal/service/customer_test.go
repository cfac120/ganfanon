package service_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// --- mock store ---

// salesBind 记录一次成功的 UpdateSalesID 调用。
type salesBind struct {
	customerID string
	salesID    string
}

// nameUpdate 记录一次成功的 UpdateUserNameTx 调用。
type nameUpdate struct {
	userID  string
	newName string
}

// customerStore 内嵌 store.Store（未覆写方法调用即 panic），仅覆写客户管理路径。
// users 按用户 ID 索引：详情查询承载客户行，换绑目标校验承载销售行。
type customerStore struct {
	store.Store
	users         map[string]*model.User
	userErr       error
	getUserCalls  int
	listUsers     []*model.User
	listTotal     int64
	listErr       error
	listCalls     int
	gotQuery      store.CustomerQuery
	bindErr       error
	binds         []salesBind
	nameUpdateErr error
	nameUpdates   []nameUpdate
}

func (m *customerStore) GetUserByID(_ context.Context, userID string) (*model.User, error) {
	m.getUserCalls++
	if m.userErr != nil {
		return nil, m.userErr
	}
	if u, ok := m.users[userID]; ok {
		return u, nil
	}
	return nil, model.ErrUserNotFound
}

func (m *customerStore) ListCustomers(_ context.Context, q store.CustomerQuery) ([]*model.User, int64, error) {
	m.listCalls++
	m.gotQuery = q
	if m.listErr != nil {
		return nil, 0, m.listErr
	}
	return m.listUsers, m.listTotal, nil
}

func (m *customerStore) UpdateSalesID(_ context.Context, _ *sql.Tx, userID, salesID string, _ time.Time) (bool, error) {
	if m.bindErr != nil {
		return false, m.bindErr
	}
	m.binds = append(m.binds, salesBind{customerID: userID, salesID: salesID})
	if u, ok := m.users[userID]; ok {
		u.SalesID = &salesID
		now := time.Now()
		u.SalesBoundAt = &now
	}
	return true, nil
}

func (m *customerStore) UpdateUserNameTx(_ context.Context, _ *sql.Tx, userID, newName string, _ time.Time) error {
	if m.nameUpdateErr != nil {
		return m.nameUpdateErr
	}
	m.nameUpdates = append(m.nameUpdates, nameUpdate{userID: userID, newName: newName})
	return nil
}

// customerUserSQLRows 构造 sqlmock 的 users 19 列行（客户角色，带销售绑定），
// 供改名路径的真实 store（newSQLStore）使用。
func customerUserSQLRows() *sqlmock.Rows {
	now := time.Now()
	return sqlmock.NewRows([]string{
		"id", "email", "name", "password_hash", "region_id", "country", "language", "role", "status",
		"sales_id", "sales_bound_at", "employee_no", "cert_id", "cert_status", "cert_issued_at", "must_change_password", "disabled_at", "created_at", "updated_at",
	}).AddRow("U-1", "alice@example.com", "Alice", "hash", int8(1), "US", "en", jwtx.RoleCustomer, model.UserStatusActive,
		"S-1", now, nil, nil, nil, nil, false, nil, now, now)
}

// userNameChangedPayloadArg 捕获 outbox INSERT 的 payload 参数（[]byte JSON），
// 供断言 user_id/new_name（GC18）。
type userNameChangedPayloadArg struct {
	parsed struct {
		UserID  string `json:"user_id"`
		NewName string `json:"new_name"`
	}
}

func (a *userNameChangedPayloadArg) Match(v driver.Value) bool {
	b, ok := v.([]byte)
	if !ok {
		return false
	}
	return json.Unmarshal(b, &a.parsed) == nil && a.parsed.UserID != "" && a.parsed.NewName != ""
}

// --- U16 客户列表 ---

// TestCustomerList_SearchFilterPaginate 邮箱/姓名模糊搜索串原样透传（LIKE 通配
// 符转义在 store 层 escapeLike 完成）；GC23 分页缺省归一化（1/20）、显式透传、
// page_size 超限 → 400 且不查库。
func TestCustomerList_SearchFilterPaginate(t *testing.T) {
	newObserverLogger(t)
	now := time.Now().Truncate(time.Second)
	ms := &customerStore{
		listUsers: []*model.User{
			{ID: "C-1", Email: "alice@example.com", Name: "Alice", Role: jwtx.RoleCustomer,
				Status: model.UserStatusActive, Country: "US", RegionID: 1, Language: "en",
				SalesID: new("S-1"), CreatedAt: now},
		},
		listTotal: 1,
	}
	svc := service.NewCustomerService(ms, fakeWithTx())

	resp, err := svc.ListCustomers(t.Context(), store.CustomerQuery{Search: "ali%ce_"}, "ADMIN-1", jwtx.RoleAdmin)
	require.NoError(t, err)
	assert.Equal(t, "ali%ce_", ms.gotQuery.Search, "搜索串原样透传，转义由 store 层负责")
	assert.Equal(t, 1, resp.Page, "page 缺省归一化为 1")
	assert.Equal(t, 20, resp.PageSize, "page_size 缺省归一化为 20")
	assert.Equal(t, int64(1), resp.Total)
	require.Len(t, resp.Items, 1)
	assert.Equal(t, "C-1", resp.Items[0].UserID)
	assert.Equal(t, "alice@example.com", resp.Items[0].Email)

	_, err = svc.ListCustomers(t.Context(), store.CustomerQuery{Page: 2, PageSize: 50}, "ADMIN-1", jwtx.RoleAdmin)
	require.NoError(t, err)
	assert.Equal(t, 2, ms.gotQuery.Page)
	assert.Equal(t, 50, ms.gotQuery.PageSize)

	resp, err = svc.ListCustomers(t.Context(), store.CustomerQuery{PageSize: 101}, "ADMIN-1", jwtx.RoleAdmin)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)
	assert.Equal(t, 2, ms.listCalls, "分页参数非法不得查库")
}

// TestCustomerList_SalesScoped sales 角色强制注入 q.SalesID=operatorID——
// 仅见本人名下客户（U16 修订口径，与 AD24 订单侧一致）；admin 不受限。
func TestCustomerList_SalesScoped(t *testing.T) {
	newObserverLogger(t)
	ms := &customerStore{listTotal: 0}
	svc := service.NewCustomerService(ms, fakeWithTx())

	_, err := svc.ListCustomers(t.Context(), store.CustomerQuery{}, "S-1", jwtx.RoleSales)
	require.NoError(t, err)
	assert.Equal(t, "S-1", ms.gotQuery.SalesID, "sales 仅查本人名下客户")

	_, err = svc.ListCustomers(t.Context(), store.CustomerQuery{}, "ADMIN-1", jwtx.RoleAdmin)
	require.NoError(t, err)
	assert.Empty(t, ms.gotQuery.SalesID, "admin/senior_admin 不受限")
}

// --- U16 客户详情 ---

// TestCustomerDetail_BasicOnly 返回基础信息 + sales_id + 国家/区域，
// 响应不含订单统计字段（user-svc 无 order-svc 调用路径，requirements.md U16）。
func TestCustomerDetail_BasicOnly(t *testing.T) {
	newObserverLogger(t)
	now := time.Now().Truncate(time.Second)
	ms := &customerStore{users: map[string]*model.User{
		"C-1": {ID: "C-1", Email: "alice@example.com", Name: "Alice", Role: jwtx.RoleCustomer,
			Status: model.UserStatusActive, Country: "US", RegionID: 1, Language: "en",
			SalesID: new("S-1"), CreatedAt: now},
	}}
	svc := service.NewCustomerService(ms, fakeWithTx())

	item, err := svc.GetCustomer(t.Context(), "C-1", "ADMIN-1", jwtx.RoleAdmin)
	require.NoError(t, err)
	require.NotNil(t, item)
	assert.Equal(t, "C-1", item.UserID)
	assert.Equal(t, "alice@example.com", item.Email)
	assert.Equal(t, "Alice", item.Name)
	assert.Equal(t, model.UserStatusActive, item.Status)
	assert.Equal(t, "US", item.Country)
	assert.Equal(t, int16(1), item.RegionID)
	assert.Equal(t, "en", item.Language)
	require.NotNil(t, item.SalesID)
	assert.Equal(t, "S-1", *item.SalesID)

	raw, err := json.Marshal(item)
	require.NoError(t, err)
	assert.NotContains(t, strings.ToLower(string(raw)), "order", "客户详情不得含订单统计字段")
}

// TestCustomerDetail_SalesNotOwner sales 查非本人名下客户 → 403（U16 数据范围）；
// 本人名下正常放行；不存在/非客户角色 → 404。
func TestCustomerDetail_SalesNotOwner(t *testing.T) {
	newObserverLogger(t)
	ms := &customerStore{users: map[string]*model.User{
		"C-1":   {ID: "C-1", Role: jwtx.RoleCustomer, SalesID: new("S-OTHER")},
		"SUP-1": {ID: "SUP-1", Role: jwtx.RoleSupplier},
	}}
	svc := service.NewCustomerService(ms, fakeWithTx())

	item, err := svc.GetCustomer(t.Context(), "C-1", "S-1", jwtx.RoleSales)
	assertAppErr(t, err, apperr.ErrForbidden.Code)
	assert.Nil(t, item)

	item, err = svc.GetCustomer(t.Context(), "C-1", "S-OTHER", jwtx.RoleSales)
	require.NoError(t, err, "sales 查本人名下客户应放行")
	assert.Equal(t, "C-1", item.UserID)

	_, err = svc.GetCustomer(t.Context(), "C-X", "ADMIN-1", jwtx.RoleAdmin)
	assertAppErr(t, err, apperr.ErrNotFound.Code)

	_, err = svc.GetCustomer(t.Context(), "SUP-1", "ADMIN-1", jwtx.RoleAdmin)
	assertAppErr(t, err, apperr.ErrNotFound.Code) // 非客户角色不得经客户详情端点访问
}

// --- U17 销售换绑 ---

// TestBindSales 管理员为客户换绑销售（旧值简单覆盖）+ 审计 sales_assign
// （resource=user:{customerID}，附 sales_id/operator_id 字段）。
func TestBindSales(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &customerStore{users: map[string]*model.User{
		"C-1": {ID: "C-1", Role: jwtx.RoleCustomer, Status: model.UserStatusActive},
		"S-2": {ID: "S-2", Role: jwtx.RoleSales, Status: model.UserStatusActive},
		"S-3": {ID: "S-3", Role: jwtx.RoleSales, Status: model.UserStatusActive},
	}}
	svc := service.NewCustomerService(ms, fakeWithTx())

	first, err := svc.BindSales(t.Context(), "C-1", "S-2", "ADMIN-1", jwtx.RoleAdmin)
	require.NoError(t, err)
	require.NotNil(t, first.SalesID)
	assert.Equal(t, "S-2", *first.SalesID)
	second, err := svc.BindSales(t.Context(), "C-1", "S-3", "ROOT-1", jwtx.RoleSeniorAdmin)
	require.NoError(t, err, "senior_admin 同样可换绑")
	require.NotNil(t, second.SalesID)
	assert.Equal(t, "S-3", *second.SalesID)

	// 同值重放：不刷新 sales_bound_at、不写库、不写审计（§九⑧②）
	boundAt := ms.users["C-1"].SalesBoundAt
	third, err := svc.BindSales(t.Context(), "C-1", "S-3", "ADMIN-1", jwtx.RoleAdmin)
	require.NoError(t, err)
	assert.Equal(t, boundAt, ms.users["C-1"].SalesBoundAt)
	require.NotNil(t, third.SalesID)
	assert.Equal(t, "S-3", *third.SalesID)

	require.Len(t, ms.binds, 2)
	assert.Equal(t, "C-1", ms.binds[0].customerID)
	assert.Equal(t, "S-2", ms.binds[0].salesID)

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 2, "实际变更才写审计，同值重放不写")
	fields := audits[0].ContextMap()
	assert.Equal(t, "sales_assign", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "user:C-1", fields["resource"])
	assert.Equal(t, "ADMIN-1", fields["user_id"])
	assert.Equal(t, "S-2", fields["sales_id"])
	assert.Equal(t, "ADMIN-1", fields["operator_id"])
}

// TestBindSales_SalesForbidden 换绑仅 admin/senior_admin：sales 角色（含本人
// 名下客户）与其他非管理角色一律 403，直接拒绝不做目标校验。
func TestBindSales_SalesForbidden(t *testing.T) {
	newObserverLogger(t)
	ms := &customerStore{users: map[string]*model.User{
		"S-2": {ID: "S-2", Role: jwtx.RoleSales, Status: model.UserStatusActive},
	}}
	svc := service.NewCustomerService(ms, fakeWithTx())

	_, err := svc.BindSales(t.Context(), "C-1", "S-2", "S-1", jwtx.RoleSales)
	assertAppErr(t, err, apperr.ErrForbidden.Code)
	assert.Zero(t, ms.getUserCalls, "换绑拒绝不得走到目标校验")
	assert.Empty(t, ms.binds)

	_, err = svc.BindSales(t.Context(), "C-1", "S-2", "C-9", jwtx.RoleCustomer)
	assertAppErr(t, err, apperr.ErrForbidden.Code)
	assert.Empty(t, ms.binds)
}

// TestBindSales_InvalidTarget salesID 指向不存在/非销售/已禁用用户 → 400
// （与 U3 注册显式绑定同口径），不得落库。
func TestBindSales_InvalidTarget(t *testing.T) {
	validCustomer := func() map[string]*model.User {
		return map[string]*model.User{
			"C-1": {ID: "C-1", Role: jwtx.RoleCustomer, Status: model.UserStatusActive},
		}
	}

	t.Run("目标不存在", func(t *testing.T) {
		newObserverLogger(t)
		ms := &customerStore{users: validCustomer()}
		svc := service.NewCustomerService(ms, fakeWithTx())

		_, err := svc.BindSales(t.Context(), "C-1", "S-X", "ADMIN-1", jwtx.RoleAdmin)
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Empty(t, ms.binds)
	})

	t.Run("目标非销售角色", func(t *testing.T) {
		newObserverLogger(t)
		ms := &customerStore{users: map[string]*model.User{
			"C-1": {ID: "C-1", Role: jwtx.RoleCustomer, Status: model.UserStatusActive},
			"C-2": {ID: "C-2", Role: jwtx.RoleCustomer, Status: model.UserStatusActive},
		}}
		svc := service.NewCustomerService(ms, fakeWithTx())

		_, err := svc.BindSales(t.Context(), "C-1", "C-2", "ADMIN-1", jwtx.RoleAdmin)
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Empty(t, ms.binds)
	})

	t.Run("目标已禁用", func(t *testing.T) {
		newObserverLogger(t)
		ms := &customerStore{users: map[string]*model.User{
			"C-1": {ID: "C-1", Role: jwtx.RoleCustomer, Status: model.UserStatusActive},
			"S-3": {ID: "S-3", Role: jwtx.RoleSales, Status: model.UserStatusDisabled},
		}}
		svc := service.NewCustomerService(ms, fakeWithTx())

		_, err := svc.BindSales(t.Context(), "C-1", "S-3", "ADMIN-1", jwtx.RoleAdmin)
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Empty(t, ms.binds)
	})
}

// TestBindSales_InvalidCustomer customerID 不存在或非客户角色 → 404（与
// GetCustomer 同口径，审查 H1）：不得把 sales_id 写到非客户行，也不得静默假成功。
func TestBindSales_InvalidCustomer(t *testing.T) {
	t.Run("客户不存在", func(t *testing.T) {
		newObserverLogger(t)
		ms := &customerStore{users: map[string]*model.User{
			"S-2": {ID: "S-2", Role: jwtx.RoleSales, Status: model.UserStatusActive},
		}}
		svc := service.NewCustomerService(ms, fakeWithTx())

		_, err := svc.BindSales(t.Context(), "C-X", "S-2", "ADMIN-1", jwtx.RoleAdmin)
		assertAppErr(t, err, apperr.ErrNotFound.Code)
		assert.Empty(t, ms.binds)
	})

	t.Run("目标非客户角色", func(t *testing.T) {
		newObserverLogger(t)
		ms := &customerStore{users: map[string]*model.User{
			"SUP-1": {ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive},
			"S-2":   {ID: "S-2", Role: jwtx.RoleSales, Status: model.UserStatusActive},
		}}
		svc := service.NewCustomerService(ms, fakeWithTx())

		_, err := svc.BindSales(t.Context(), "SUP-1", "S-2", "ADMIN-1", jwtx.RoleAdmin)
		assertAppErr(t, err, apperr.ErrNotFound.Code) // 非客户行不得被写入 sales_id
		assert.Empty(t, ms.binds)
	})
}

// --- U16 本人改名 ---

// TestUpdateMyName_EmitsEvent 编辑姓名同事务写 UserNameChanged outbox（U12
// 事件配套，GC18 payload：user_id+new_name；事件为审计账——订单冗余名称列
// 为下单时一次性快照，不随事件回写，ganfanon.md S4/S5 快照口径）+ 审计
// user_name_changed；返回 trim 后的新姓名。
func TestUpdateMyName_EmitsEvent(t *testing.T) {
	recorded := newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)

	mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
		WithArgs("U-1").
		WillReturnRows(customerUserSQLRows())
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET name = ?, updated_at = ? WHERE id = ?")).
		WithArgs("Alice Wang", sqlmock.AnyArg(), "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	pa := &userNameChangedPayloadArg{}
	aggArg := &valueArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), aggArg, "UserNameChanged", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewCustomerService(ms, withTx)

	name, err := svc.UpdateUserName(t.Context(), "U-1", "  Alice Wang  ")
	require.NoError(t, err)
	assert.Equal(t, "Alice Wang", name, "返回 trim 后的新姓名")
	require.NoError(t, mock.ExpectationsWereMet(), "改名 UPDATE 与 outbox INSERT 必须同事务")

	assert.Equal(t, "U-1", aggArg.got, "outbox aggregate_id = user_id")
	assert.Equal(t, "U-1", pa.parsed.UserID)
	assert.Equal(t, "Alice Wang", pa.parsed.NewName)

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1, "改名成功恰好写一条审计")
	fields := audits[0].ContextMap()
	assert.Equal(t, "user_name_changed", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "user:U-1", fields["resource"])
	assert.Equal(t, "U-1", fields["user_id"])
}

// TestUpdateMyName_Validation trim 后空/超长 → 400 不落库；用户不存在返哨兵
// model.ErrUserNotFound（handler 映射 404）。
func TestUpdateMyName_Validation(t *testing.T) {
	t.Run("姓名为空", func(t *testing.T) {
		newObserverLogger(t)
		ms := &customerStore{users: map[string]*model.User{"U-1": {ID: "U-1"}}}
		svc := service.NewCustomerService(ms, fakeWithTx())

		_, err := svc.UpdateUserName(t.Context(), "U-1", "   ")
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Empty(t, ms.nameUpdates, "校验失败不得落库")
	})

	t.Run("姓名超长", func(t *testing.T) {
		newObserverLogger(t)
		ms := &customerStore{users: map[string]*model.User{"U-1": {ID: "U-1"}}}
		svc := service.NewCustomerService(ms, fakeWithTx())

		_, err := svc.UpdateUserName(t.Context(), "U-1", strings.Repeat("名", 129))
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Empty(t, ms.nameUpdates)
	})

	t.Run("用户不存在返哨兵", func(t *testing.T) {
		newObserverLogger(t)
		ms := &customerStore{}
		svc := service.NewCustomerService(ms, fakeWithTx())

		_, err := svc.UpdateUserName(t.Context(), "U-X", "Alice")
		assert.ErrorIs(t, err, model.ErrUserNotFound, "未命中返哨兵由 handler 映射 404")
		assert.Empty(t, ms.nameUpdates)
	})
}

// TestCustomerList_UnassignedNotSalesScoped sales_id=unassigned（待分配清单，
// §9.1 L979 / U8 / AD51）：不注入销售数据范围覆盖——其本就无归属销售；
// sales 角色普通查询仍强制 scope。
func TestCustomerList_UnassignedNotSalesScoped(t *testing.T) {
	newObserverLogger(t)
	ms := &customerStore{listTotal: 0}
	svc := service.NewCustomerService(ms, fakeWithTx())

	_, err := svc.ListCustomers(t.Context(), store.CustomerQuery{SalesIDUnassigned: true}, "S-1", jwtx.RoleSales)
	require.NoError(t, err)
	assert.True(t, ms.gotQuery.SalesIDUnassigned)
	assert.Empty(t, ms.gotQuery.SalesID, "unassigned 清单不受销售数据范围限制")
}

// TestGetMe U23 当前用户信息：16 字段权威清单 + region_name 由 pkg/locale 映射；
// 脏 region_id 记 WARN 并返回空串不报错。
func TestGetMe(t *testing.T) {
	t.Run("全字段", func(t *testing.T) {
		recorded := newObserverLogger(t)
		now := time.Now().Truncate(time.Second)
		ms := &customerStore{users: map[string]*model.User{
			"C-1": {ID: "C-1", Email: "alice@example.com", Name: "Alice", Role: jwtx.RoleCustomer,
				Status: model.UserStatusActive, Country: "US", RegionID: 1, Language: "en",
				SalesID: new("S-1"), CertID: new("CERT-1"), CertStatus: new("active"),
				CertIssuedAt: new(now), CreatedAt: now},
		}}
		svc := service.NewCustomerService(ms, fakeWithTx())

		me, err := svc.GetMe(t.Context(), "C-1")
		require.NoError(t, err)
		assert.Equal(t, "C-1", me.UserID)
		assert.Equal(t, "alice@example.com", me.Email)
		assert.Equal(t, "Alice", me.Name)
		assert.Equal(t, jwtx.RoleCustomer, me.Role)
		assert.Equal(t, "en", me.Language)
		assert.Equal(t, "US", me.Country)
		assert.Equal(t, int16(1), me.RegionID)
		assert.NotEmpty(t, me.RegionName, "region_name 经 pkg/locale 映射（LO1）")
		assert.Equal(t, model.UserStatusActive, me.Status)
		require.NotNil(t, me.SalesID)
		require.NotNil(t, me.CertID)
		require.NotNil(t, me.CertIssuedAt)

		raw, err := json.Marshal(me)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "password_hash", "不得返回口令哈希")
		assert.NotContains(t, string(raw), "token", "不得返回任何 token")
		assert.NotContains(t, strings.ToLower(string(raw)), "token")
		_ = recorded
	})

	t.Run("脏 region_id 返回空串", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms := &customerStore{users: map[string]*model.User{
			"U-1": {ID: "U-1", Role: jwtx.RoleCustomer, RegionID: 200},
		}}
		svc := service.NewCustomerService(ms, fakeWithTx())

		me, err := svc.GetMe(t.Context(), "U-1")
		require.NoError(t, err)
		assert.Empty(t, me.RegionName)
		assert.NotEmpty(t, recorded.FilterMessage("users/me: unknown region id").All(), "脏区域必须记 WARN")
	})
}
