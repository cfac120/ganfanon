//go:build integration
// +build integration

package integration_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/db/dbtest"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// =============================================================================
// MySQL Schema ↔ Go Struct 对齐
// =============================================================================

func TestIntegration_SchemaStructAlignment(t *testing.T) {
	skipIfShort(t)
	t.Run("users", func(t *testing.T) {
		database := integrationDB(t)
		missing, extra, err := dbtest.VerifyColumns[model.User](database, "users")
		require.NoError(t, err)
		assert.Empty(t, missing)
		assert.Empty(t, extra)
	})
	t.Run("supplier_tags", func(t *testing.T) {
		database := integrationDB(t)
		missing, extra, err := dbtest.VerifyColumns[model.SupplierTag](database, "supplier_tags")
		require.NoError(t, err)
		assert.Empty(t, missing)
		assert.Empty(t, extra)
	})
}

// =============================================================================
// users 表 CRUD — NULL 扫描 / DB 默认值 / 唯一键 1062 映射
// =============================================================================

func TestIntegration_UserCreateAndGetRoundtrip(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()

	u := baseUser(model.RoleCustomer, "roundtrip@example.com")
	u.ID = mustUUID(t)
	u.PasswordHash = "$2a$10$hashhashhash"
	seedUser(t, database, st, u)

	// 按邮箱回读：必填列还原 + 可空列（未写入）必须扫成 nil 指针而非零值
	got, err := st.GetUserByEmail(ctx, "roundtrip@example.com")
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
	assert.Equal(t, "Test customer", got.Name)
	assert.Equal(t, int8(1), got.RegionID)
	assert.Equal(t, "CN", got.Country)
	assert.Equal(t, model.RoleCustomer, got.Role)
	assert.Equal(t, model.UserStatusActive, got.Status)
	assert.Nil(t, got.SalesID, "NULL sales_id must scan to nil")
	assert.Nil(t, got.EmployeeNo, "NULL employee_no must scan to nil")
	assert.Nil(t, got.CertID, "NULL cert_id must scan to nil")
	assert.Nil(t, got.CertStatus)
	assert.Nil(t, got.CertIssuedAt)
	assert.Nil(t, got.DisabledAt)
	assert.False(t, got.MustChangePassword)
	assert.False(t, got.CreatedAt.IsZero(), "created_at 由 DB DEFAULT 填充")
	assert.False(t, got.UpdatedAt.IsZero(), "updated_at 由 DB DEFAULT 填充")

	// 按 ID 回读同口径
	byID, err := st.GetUserByID(ctx, u.ID)
	require.NoError(t, err)
	assert.Equal(t, got.Email, byID.Email)

	// 未命中 → 哨兵错误
	_, err = st.GetUserByEmail(ctx, "nobody@example.com")
	assert.ErrorIs(t, err, model.ErrUserNotFound)
}

func TestIntegration_DuplicateEmail_MapsSentinel(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)

	u1 := baseUser(model.RoleCustomer, "dup@example.com")
	u1.ID = mustUUID(t)
	u1.PasswordHash = "h1"
	seedUser(t, database, st, u1)

	// 大小写不同的邮箱经 NormalizeEmail 同值，撞 uk_email → 1062 映射哨兵
	u2 := baseUser(model.RoleCustomer, model.NormalizeEmail("DUP@Example.com"))
	u2.ID = mustUUID(t)
	u2.PasswordHash = "h2"
	err := db.WithTx(t.Context(), database, func(tx *sql.Tx) error {
		return st.CreateUserTx(t.Context(), tx, u2)
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, model.ErrEmailDuplicate, "uk_email 1062 必须映射 ErrEmailDuplicate")
}

func TestIntegration_GetUserByCertID(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()

	u := baseUser(model.RoleSupplier, "certuser@example.com")
	u.ID = mustUUID(t)
	u.PasswordHash = "h"
	seedUser(t, database, st, u)

	issuedAt := time.Now().Truncate(time.Second)
	require.NoError(t, st.UpdateCertFields(ctx, u.ID, "CERT-int-001", "active", &issuedAt))

	got, err := st.GetUserByCertID(ctx, "CERT-int-001")
	require.NoError(t, err)
	assert.Equal(t, u.ID, got.ID)
	require.NotNil(t, got.CertStatus)
	assert.Equal(t, "active", *got.CertStatus)
	require.NotNil(t, got.CertIssuedAt)
	assert.WithinDuration(t, issuedAt, *got.CertIssuedAt, time.Second)

	_, err = st.GetUserByCertID(ctx, "CERT-missing")
	assert.ErrorIs(t, err, model.ErrUserNotFound)
}

func TestIntegration_UpdateStatusTx_CAS(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()

	u := baseUser(model.RoleCustomer, "cas@example.com")
	u.ID = mustUUID(t)
	u.PasswordHash = "h"
	seedUser(t, database, st, u)

	// active → disabled：fromStatus 命中，CAS 成功，disabled_at 落时间
	var ok bool
	require.NoError(t, db.WithTx(ctx, database, func(tx *sql.Tx) error {
		var err error
		ok, err = st.UpdateStatusTx(ctx, tx, u.ID, model.UserStatusActive, model.UserStatusDisabled)
		return err
	}))
	assert.True(t, ok)

	got, err := st.GetUserByID(ctx, u.ID)
	require.NoError(t, err)
	assert.Equal(t, model.UserStatusDisabled, got.Status)
	require.NotNil(t, got.DisabledAt, "disabled 必须落禁用时间")

	// 重复同向变更：fromStatus=active 已不命中 → CAS 失败（幂等闸门）
	require.NoError(t, db.WithTx(ctx, database, func(tx *sql.Tx) error {
		var err error
		ok, err = st.UpdateStatusTx(ctx, tx, u.ID, model.UserStatusActive, model.UserStatusDisabled)
		return err
	}))
	assert.False(t, ok)
}

// =============================================================================
// 列表查询 — 过滤 / 分页 / 计数（真实 SQL 语法验证）
// =============================================================================

func TestIntegration_ListCustomers_SearchFilterPaging(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()

	salesID := mustUUID(t)
	sales := baseUser(model.RoleSales, "sales@example.com")
	sales.ID = salesID
	sales.PasswordHash = "h"
	seedUser(t, database, st, sales)

	for i, spec := range []struct {
		email, name string
		salesID     *string
	}{
		{"alice@corp.com", "Alice Zhang", &salesID},
		{"bob@corp.com", "Bob Li", &salesID},
		{"dave@corp.com", "Dave Chen", &salesID},
		{"carol@other.com", "Carol Wang", nil},
	} {
		u := baseUser(model.RoleCustomer, spec.email)
		u.ID = mustUUID(t)
		u.Name = spec.name
		u.PasswordHash = "h"
		u.SalesID = spec.salesID
		u.CreatedAt = time.Now().Add(time.Duration(i) * time.Second) // 稳定排序避免翻页断言抖动
		seedUser(t, database, st, u)
	}
	// 干扰行：员工角色不得出现在客户列表
	staff := baseUser(model.RoleAdmin, "admin@corp.com")
	staff.ID = mustUUID(t)
	staff.PasswordHash = "h"
	seedUser(t, database, st, staff)

	// 无过滤：4 客户，总数正确
	all, total, err := st.ListCustomers(ctx, store.CustomerQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	assert.Len(t, all, 4)
	assert.Equal(t, int64(4), total)

	// LIKE 搜索命中邮箱与姓名
	byName, _, err := st.ListCustomers(ctx, store.CustomerQuery{Search: "carol", Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Len(t, byName, 1)
	assert.Equal(t, "carol@other.com", byName[0].Email)

	byMail, _, err := st.ListCustomers(ctx, store.CustomerQuery{Search: "@corp.com", Page: 1, PageSize: 10})
	require.NoError(t, err)
	assert.Len(t, byMail, 3)

	// 销售数据范围过滤：3 名客户，满足两页（PageSize=2）翻页断言前提
	bySales, total, err := st.ListCustomers(ctx, store.CustomerQuery{SalesID: salesID, Page: 1, PageSize: 10})
	require.NoError(t, err)
	assert.Len(t, bySales, 3)
	assert.Equal(t, int64(3), total)

	// 分页：PageSize=2 第一页 2 行 + 总数 3；第二页 1 行且不重复
	page1, total, err := st.ListCustomers(ctx, store.CustomerQuery{SalesID: salesID, Page: 1, PageSize: 2})
	require.NoError(t, err)
	assert.Equal(t, int64(3), total)
	require.Len(t, page1, 2)
	page2, _, err := st.ListCustomers(ctx, store.CustomerQuery{SalesID: salesID, Page: 2, PageSize: 2})
	require.NoError(t, err)
	require.Len(t, page2, 1)
	assert.NotEqual(t, page1[0].ID, page2[0].ID)
	assert.NotEqual(t, page1[1].ID, page2[0].ID)
}

func TestIntegration_ListStaff_RoleFilter(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()

	for _, role := range []string{model.RoleSales, model.RoleSales, model.RoleAdmin} {
		u := baseUser(role, mustUUID(t)+"@staff.com")
		u.ID = mustUUID(t)
		u.PasswordHash = "h"
		seedUser(t, database, st, u)
	}
	// 干扰行：客户不属于员工列表
	cust := baseUser(model.RoleCustomer, "cust@staff.com")
	cust.ID = mustUUID(t)
	cust.PasswordHash = "h"
	seedUser(t, database, st, cust)

	// 无 role 过滤：全部 3 名员工（sales ×2 + admin），不含客户；order_tracker 已删除（角色 6 个口径）
	all, total, err := st.ListStaff(ctx, store.StaffQuery{Page: 1, PageSize: 10})
	require.NoError(t, err)
	assert.Len(t, all, 3)
	assert.Equal(t, int64(3), total)

	// role=sales 精确过滤
	sales, total, err := st.ListStaff(ctx, store.StaffQuery{Role: model.RoleSales, Page: 1, PageSize: 10})
	require.NoError(t, err)
	assert.Len(t, sales, 2)
	assert.Equal(t, int64(2), total)
	for _, u := range sales {
		assert.Equal(t, model.RoleSales, u.Role)
	}
}

func TestIntegration_ListSuppliers_StatusAndTagFilter(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()

	mkSupplier := func(email, status string) string {
		u := baseUser(model.RoleSupplier, email)
		u.ID = mustUUID(t)
		u.Status = status
		u.PasswordHash = "h"
		seedUser(t, database, st, u)
		return u.ID
	}
	activeID := mkSupplier("sup-active@example.com", model.UserStatusActive)
	pendingID := mkSupplier("sup-pending@example.com", model.UserStatusPendingReview)
	mkSupplier("sup-notag@example.com", model.UserStatusActive)

	// 给前两家供应商打 bone-china 标签
	require.NoError(t, db.WithTx(ctx, database, func(tx *sql.Tx) error {
		for _, sid := range []string{activeID, pendingID} {
			if _, err := st.UpsertSupplierTagTx(ctx, tx, &model.SupplierTag{
				ID: mustUUID(t), SupplierID: sid, Category: "bone-china", QualityStandard: 2,
			}); err != nil {
				return err
			}
		}
		return nil
	}))

	// status=pending_review（U20 待审核列表）
	pending, total, err := st.ListSuppliers(ctx, store.SupplierQuery{Status: model.UserStatusPendingReview, Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Len(t, pending, 1)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, pendingID, pending[0].User.ID)

	// 品类标签过滤：只返回持有 bone-china 标签的供应商（JOIN 路径）
	byTag, total, err := st.ListSuppliers(ctx, store.SupplierQuery{TagCategory: "bone-china", Page: 1, PageSize: 10})
	require.NoError(t, err)
	assert.Len(t, byTag, 2)
	assert.Equal(t, int64(2), total)

	// 详情聚合：用户行 + 标签一并返回
	row, err := st.GetSupplierByID(ctx, activeID)
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.Equal(t, activeID, row.User.ID)
	require.Len(t, row.Tags, 1)
	assert.Equal(t, "bone-china", row.Tags[0].Category)
	assert.Equal(t, 2, row.Tags[0].QualityStandard)
}

func TestIntegration_GetUserIDsByRoles_ActiveOnly(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()

	mk := func(role, status string) {
		u := baseUser(role, mustUUID(t)+"@roles.com")
		u.ID = mustUUID(t)
		u.Status = status
		u.PasswordHash = "h"
		seedUser(t, database, st, u)
	}
	mk(model.RoleAdmin, model.UserStatusActive)
	mk(model.RoleAdmin, model.UserStatusDisabled) // 禁用管理员不得入选
	mk(model.RoleSeniorAdmin, model.UserStatusActive)
	mk(model.RoleCustomer, model.UserStatusActive) // 角色不符不得入选

	roles := []string{model.RoleAdmin, model.RoleSeniorAdmin}

	active, err := st.GetUserIDsByRoles(ctx, roles, true)
	require.NoError(t, err)
	assert.Len(t, active, 2, "activeOnly=true 排除禁用管理员")

	all, err := st.GetUserIDsByRoles(ctx, roles, false)
	require.NoError(t, err)
	assert.Len(t, all, 3, "activeOnly=false 含禁用管理员")
}

// =============================================================================
// supplier_tags — upsert 语义 / 自然键唯一 / 删除
// =============================================================================

func TestIntegration_SupplierTags_UpsertGetDelete(t *testing.T) {
	skipIfShort(t)
	database := integrationDB(t)
	st := store.NewMySQLStore(database)
	ctx := t.Context()

	supplierID := mustUUID(t)

	// INSERT 分支：首次写入 created=true
	var created bool
	require.NoError(t, db.WithTx(ctx, database, func(tx *sql.Tx) error {
		var err error
		created, err = st.UpsertSupplierTagTx(ctx, tx, &model.SupplierTag{
			ID: mustUUID(t), SupplierID: supplierID, Category: "porcelain", QualityStandard: 1,
		})
		return err
	}))
	assert.True(t, created)

	// UPDATE 分支：同自然键再写 created=false，quality_standard 覆盖
	require.NoError(t, db.WithTx(ctx, database, func(tx *sql.Tx) error {
		var err error
		created, err = st.UpsertSupplierTagTx(ctx, tx, &model.SupplierTag{
			ID: mustUUID(t), SupplierID: supplierID, Category: "porcelain", QualityStandard: 4,
		})
		return err
	}))
	assert.False(t, created)

	// 零值 quality_standard 由列 DEFAULT 0 兜底（InsertRow 零值跳过与 DDL 联动）
	require.NoError(t, db.WithTx(ctx, database, func(tx *sql.Tx) error {
		_, err := st.UpsertSupplierTagTx(ctx, tx, &model.SupplierTag{
			ID: mustUUID(t), SupplierID: supplierID, Category: "glass",
		})
		return err
	}))

	tags, err := st.GetSupplierTags(ctx, supplierID)
	require.NoError(t, err)
	require.Len(t, tags, 2) // 按 category 排序：glass < porcelain
	assert.Equal(t, "glass", tags[0].Category)
	assert.Equal(t, 0, tags[0].QualityStandard, "DEFAULT 0 兜底")
	assert.Equal(t, "porcelain", tags[1].Category)
	assert.Equal(t, 4, tags[1].QualityStandard, "upsert 覆盖旧等级")

	// 删除后查询不再返回
	require.NoError(t, db.WithTx(ctx, database, func(tx *sql.Tx) error {
		return st.DeleteSupplierTagTx(ctx, tx, supplierID, "porcelain")
	}))
	tags, err = st.GetSupplierTags(ctx, supplierID)
	require.NoError(t, err)
	require.Len(t, tags, 1)
	assert.Equal(t, "glass", tags[0].Category)
}
