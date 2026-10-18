package service_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"regexp"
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

// supplierStore 内嵌 store.Store（未覆写方法调用即 panic），仅覆写供应商管理路径。
// sqlmock 同事务测试用真实 mysqlStore（newSQLStore），不经本 mock 的写方法；
// 本 mock 用于列表/详情/校验/事务失败注入等纯编排断言。
type supplierStore struct {
	store.Store
	// Review 路径
	user         *model.User // GetUserByID（nil → ErrUserNotFound）
	userErr      error
	statusTxMiss bool // UpdateStatusTx 返 updated=!miss（模拟并发下已被他人变更）
	statusTxErr  error
	// 标签路径
	tags          []model.SupplierTag // GetSupplierTags/GetSupplierTagsTx 返回
	tagsErr       error
	upsertCreated bool // UpsertSupplierTagTx 返回（created 分流）
	upsertErr     error
	deleteErr     error
	// 列表/详情
	listRows    []store.SupplierRow
	listTotal   int64
	listErr     error
	listCalls   int
	gotQuery    store.SupplierQuery
	supplier    *store.SupplierRow // GetSupplierByID（nil → ErrUserNotFound）
	supplierErr error
}

func (m *supplierStore) GetUserByID(_ context.Context, _ string) (*model.User, error) {
	if m.userErr != nil {
		return nil, m.userErr
	}
	if m.user != nil {
		return m.user, nil
	}
	return nil, model.ErrUserNotFound
}

func (m *supplierStore) UpdateStatusTx(_ context.Context, _ *sql.Tx, _, fromStatus, status string) (bool, error) {
	if m.statusTxErr != nil {
		return false, m.statusTxErr
	}
	return !m.statusTxMiss, nil
}

func (m *supplierStore) UpsertSupplierTagTx(_ context.Context, _ *sql.Tx, _ *model.SupplierTag) (bool, error) {
	if m.upsertErr != nil {
		return false, m.upsertErr
	}
	return m.upsertCreated, nil
}

func (m *supplierStore) DeleteSupplierTagTx(_ context.Context, _ *sql.Tx, _, _ string) error {
	return m.deleteErr
}

func (m *supplierStore) GetSupplierTags(_ context.Context, _ string) ([]model.SupplierTag, error) {
	if m.tagsErr != nil {
		return nil, m.tagsErr
	}
	return m.tags, nil
}

func (m *supplierStore) GetSupplierTagsTx(_ context.Context, _ *sql.Tx, _ string) ([]model.SupplierTag, error) {
	if m.tagsErr != nil {
		return nil, m.tagsErr
	}
	return m.tags, nil
}

func (m *supplierStore) ListSuppliers(_ context.Context, q store.SupplierQuery) ([]store.SupplierRow, int64, error) {
	m.listCalls++
	m.gotQuery = q
	if m.listErr != nil {
		return nil, 0, m.listErr
	}
	return m.listRows, m.listTotal, nil
}

func (m *supplierStore) GetSupplierByID(_ context.Context, id string) (*store.SupplierRow, error) {
	if m.supplierErr != nil {
		return nil, m.supplierErr
	}
	if m.supplier != nil && m.supplier.User.ID == id {
		return m.supplier, nil
	}
	return nil, model.ErrUserNotFound
}

// --- payload matchers ---

// tagChangedPayloadArg 捕获 SupplierTagChanged outbox payload 供断言全量标签。
type tagChangedPayloadArg struct {
	parsed struct {
		SupplierID string `json:"supplier_id"`
		Tags       []struct {
			Category        string `json:"category"`
			QualityStandard int    `json:"quality_standard"`
		} `json:"tags"`
		ChangedAt string `json:"changed_at"`
	}
}

func (a *tagChangedPayloadArg) Match(v driver.Value) bool {
	b, ok := v.([]byte)
	if !ok {
		return false
	}
	if err := json.Unmarshal(b, &a.parsed); err != nil {
		return false
	}
	return a.parsed.SupplierID != "" && len(a.parsed.Tags) > 0 && a.parsed.ChangedAt != ""
}

// reviewPayloadArg 捕获 SupplierReviewCompleted outbox payload。
type reviewPayloadArg struct {
	parsed struct {
		SupplierID    string   `json:"supplier_id"`
		Result        string   `json:"result"`
		TargetUserIDs []string `json:"target_user_ids"`
	}
}

func (a *reviewPayloadArg) Match(v driver.Value) bool {
	b, ok := v.([]byte)
	if !ok {
		return false
	}
	if err := json.Unmarshal(b, &a.parsed); err != nil {
		return false
	}
	return a.parsed.SupplierID != "" && a.parsed.Result != "" && len(a.parsed.TargetUserIDs) > 0
}

// --- 测试助手 ---

// tagChangedSQLRows 构造 GetSupplierTagsTx 的事务内查询结果行（tagCols 列序）。
func tagChangedSQLRows(now time.Time) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "supplier_id", "category", "quality_standard", "created_at", "updated_at"}).
		AddRow("TAG-1", "SUP-1", "porcelain", model.QualityStandardCE, now, now).
		AddRow("TAG-2", "SUP-1", "stoneware", model.QualityStandardFDA, now, now)
}

// supplierUserSQLRows 构造 GetUserByID 查询结果行（users 18 列序，可空列 nil）。
func supplierUserSQLRows(status string) *sqlmock.Rows {
	now := time.Now()
	return sqlmock.NewRows([]string{
		"id", "email", "name", "password_hash", "region_id", "country", "language", "role", "status",
		"sales_id", "employee_no", "cert_id", "cert_status", "cert_issued_at", "must_change_password", "disabled_at", "created_at", "updated_at",
	}).AddRow("SUP-1", "sup@example.com", "Supplier Co", "hash", int8(1), "CN", "zh", model.RoleSupplier, status,
		nil, nil, nil, nil, nil, false, nil, now, now)
}

// countingWithTx 事务桩：统计调用次数（断言"校验失败不得开事务"）。
func countingWithTx(calls *int) service.TxFunc {
	return func(_ context.Context, _ func(*sql.Tx) error) error {
		*calls++
		return nil
	}
}

// --- U9 标签 upsert ---

// TestUpsertTag_CreateAndUpdate 首次 upsert 新 category → created=true + 审计 tag_create；
// 同 category 重复 upsert → created=false（UPDATE，uk_supplier_category）+ 审计 tag_update；
// 两路径均同事务写 outbox SupplierTagChanged（aggregate_id=supplier_id、
// payload 含 supplier_id + 变更后全量 tags（category + quality_standard int）+ changed_at）。
func TestUpsertTag_CreateAndUpdate(t *testing.T) {
	t.Run("新建品类", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms, sqlDB, mock := newSQLStore(t)
		now := time.Now().Truncate(time.Second)

		// 供应商存在性预检查（事务外，角色=supplier）
		mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusActive))
		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM supplier_tags WHERE supplier_id = ? AND category = ?")).
			WithArgs("SUP-1", "porcelain").
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectExec(regexp.QuoteMeta("INSERT INTO supplier_tags (id, supplier_id, category, quality_standard) VALUES (?,?,?,?)")).
			WithArgs(sqlmock.AnyArg(), "SUP-1", "porcelain", model.QualityStandardCE).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT id, supplier_id, category, quality_standard, created_at, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
			WithArgs("SUP-1").
			WillReturnRows(tagChangedSQLRows(now))
		pa := &tagChangedPayloadArg{}
		aggArg := &valueArg{}
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), aggArg, "SupplierTagChanged", pa, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()

		withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
		svc := service.NewSupplierService(ms, withTx)

		tags, err := svc.UpsertTag(t.Context(), "SUP-1", "porcelain", model.QualityStandardCE, "ADMIN-1")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet(), "tag 写入与 outbox INSERT 必须同事务")
		require.Len(t, tags, 2, "返回全量 tags（handler 直接作为响应体）")
		assert.Equal(t, "porcelain", tags[0].Category)

		assert.Equal(t, "SUP-1", aggArg.got, "outbox aggregate_id = supplier_id")
		assert.Equal(t, "SUP-1", pa.parsed.SupplierID)
		assert.Equal(t, []struct {
			Category        string `json:"category"`
			QualityStandard int    `json:"quality_standard"`
		}{{Category: "porcelain", QualityStandard: model.QualityStandardCE}, {Category: "stoneware", QualityStandard: model.QualityStandardFDA}},
			pa.parsed.Tags, "payload 携带变更后全量标签（GC18 消费方不回查）")
		assert.NotEmpty(t, pa.parsed.ChangedAt)

		audits := recorded.FilterMessage("audit").All()
		require.Len(t, audits, 1, "新建应恰好写一条审计")
		fields := audits[0].ContextMap()
		assert.Equal(t, "tag_create", fields["action"])
		assert.Equal(t, "success", fields["result"])
		assert.Equal(t, "supplier:SUP-1", fields["resource"])
		assert.Equal(t, "ADMIN-1", fields["user_id"])
		assert.Equal(t, "porcelain", fields["field"])
	})

	t.Run("重复品类更新", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms, sqlDB, mock := newSQLStore(t)
		now := time.Now().Truncate(time.Second)

		mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusActive))
		mock.ExpectBegin()
		mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM supplier_tags WHERE supplier_id = ? AND category = ?")).
			WithArgs("SUP-1", "porcelain").
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("TAG-1"))
		mock.ExpectExec(regexp.QuoteMeta("UPDATE supplier_tags SET quality_standard = ? WHERE supplier_id = ? AND category = ?")).
			WithArgs(model.QualityStandardFDA, "SUP-1", "porcelain").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT id, supplier_id, category, quality_standard, created_at, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
			WithArgs("SUP-1").
			WillReturnRows(tagChangedSQLRows(now))
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "SupplierTagChanged", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()

		withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
		svc := service.NewSupplierService(ms, withTx)

		tags, err := svc.UpsertTag(t.Context(), "SUP-1", "porcelain", model.QualityStandardFDA, "ADMIN-1")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet(), "upsert 更新与 outbox INSERT 必须同事务")
		require.Len(t, tags, 2)

		audits := recorded.FilterMessage("audit").All()
		require.Len(t, audits, 1)
		fields := audits[0].ContextMap()
		assert.Equal(t, "tag_update", fields["action"], "created=false 走 UPDATE 审计")
		assert.Equal(t, "success", fields["result"])
		assert.Equal(t, "porcelain", fields["field"])
	})
}

// TestUpsertTag_InvalidQualityStandard 枚举白名单校验：
// quality_standard=6 或 -1 → 400，且不查库不开事务。
func TestUpsertTag_InvalidQualityStandard(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{}
	txCalls := 0
	svc := service.NewSupplierService(ms, countingWithTx(&txCalls))

	for _, qs := range []int{6, -1} {
		tags, err := svc.UpsertTag(t.Context(), "SUP-1", "porcelain", qs, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Nil(t, tags)
	}
	assert.Zero(t, txCalls, "枚举非法不得开事务")
}

// TestUpsertTag_InvalidCategory category 须在固定 5 值 L1 材质白名单内（U9/PR3，
// model.ValidCategory，大小写敏感）→ 400，且不查库不开事务；
// L2 器型、拼接路径、中文名均拒绝（打标粒度仅 L1，见 requirements.md U9）。
func TestUpsertTag_InvalidCategory(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{}
	txCalls := 0
	svc := service.NewSupplierService(ms, countingWithTx(&txCalls))

	for _, category := range []string{"", "  ", "bowls", "porcelain.plates", "Porcelain", "骨瓷"} {
		tags, err := svc.UpsertTag(t.Context(), "SUP-1", category, model.QualityStandardCE, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Nil(t, tags)
	}
	assert.Zero(t, txCalls, "品类非法不得开事务")
}

// TestUpsertTag_TxFails 事务失败（store 写入错误）→ 503，不写成功审计。
func TestUpsertTag_TxFails(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &supplierStore{
		user:      &model.User{ID: "SUP-1", Role: model.RoleSupplier, Status: model.UserStatusActive},
		upsertErr: errors.New("db down"),
	}
	svc := service.NewSupplierService(ms, fakeWithTx())

	tags, err := svc.UpsertTag(t.Context(), "SUP-1", "porcelain", model.QualityStandardCE, "ADMIN-1")
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Nil(t, tags)
	assert.Empty(t, recorded.FilterMessage("audit").All(), "失败路径不写成功审计")
}

// --- U9 标签删除 ---

// TestDeleteTag_AlsoEmits 按 category 删除同事务写 outbox SupplierTagChanged
// （payload 为删除后剩余全量）+ 审计 tag_delete（field=category，自然键定位）。
func TestDeleteTag_AlsoEmits(t *testing.T) {
	recorded := newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)
	now := time.Now().Truncate(time.Second)

	mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
		WithArgs("SUP-1").
		WillReturnRows(supplierUserSQLRows(model.UserStatusActive))
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM supplier_tags WHERE supplier_id = ? AND category = ?")).
		WithArgs("SUP-1", "stoneware").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, supplier_id, category, quality_standard, created_at, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
		WithArgs("SUP-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "supplier_id", "category", "quality_standard", "created_at", "updated_at"}).
			AddRow("TAG-1", "SUP-1", "porcelain", model.QualityStandardCE, now, now))
	pa := &tagChangedPayloadArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "SupplierTagChanged", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewSupplierService(ms, withTx)

	tags, err := svc.DeleteTag(t.Context(), "SUP-1", "stoneware", "ADMIN-1")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet(), "tag 删除与 outbox INSERT 必须同事务")
	require.Len(t, tags, 1, "返回剩余全量 tags")
	assert.Equal(t, "porcelain", tags[0].Category)

	require.Len(t, pa.parsed.Tags, 1, "payload 为删除后剩余全量")
	assert.Equal(t, "porcelain", pa.parsed.Tags[0].Category)

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "tag_delete", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "supplier:SUP-1", fields["resource"])
	assert.Equal(t, "stoneware", fields["field"])
}

// TestDeleteTag_TxFails 事务失败 → 503，不写成功审计。
func TestDeleteTag_TxFails(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &supplierStore{
		user:      &model.User{ID: "SUP-1", Role: model.RoleSupplier, Status: model.UserStatusActive},
		deleteErr: errors.New("db down"),
	}
	svc := service.NewSupplierService(ms, fakeWithTx())

	tags, err := svc.DeleteTag(t.Context(), "SUP-1", "stoneware", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Nil(t, tags)
	assert.Empty(t, recorded.FilterMessage("audit").All())
}

// TestListTags 只读路径：requireSupplier 404 口径与写操作一致；存在则直通返回。
func TestListTags(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{
		user: &model.User{ID: "SUP-1", Role: model.RoleSupplier, Status: model.UserStatusActive},
		tags: []model.SupplierTag{
			{ID: "TAG-1", SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardCE},
		},
	}
	svc := service.NewSupplierService(ms, fakeWithTx())

	tags, err := svc.ListTags(t.Context(), "SUP-1")
	require.NoError(t, err)
	require.Len(t, tags, 1)
	assert.Equal(t, "porcelain", tags[0].Category)
}

// TestListTags_NotSupplier 不存在/非供应商 → 404（与 UpsertTag/DeleteTag/Detail 口径
// 一致，空数组与"ID 手误"不再不可区分）。
func TestListTags_NotSupplier(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{
		user: &model.User{ID: "U-1", Role: model.RoleCustomer, Status: model.UserStatusActive},
	}
	svc := service.NewSupplierService(ms, fakeWithTx())

	_, err := svc.ListTags(t.Context(), "U-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code, "supplier does not exist")
}

// --- U20 供应商审核 ---

// TestSupplierApprove 审核 pending_review 供应商通过 → 同事务 status='active' +
// outbox SupplierReviewCompleted（result=approved，target_user_ids=［供应商本人］）+
// 审计 supplier_approved（resource=supplier:{id}，field=operator_id）。
func TestSupplierApprove(t *testing.T) {
	recorded := newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)

	mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
		WithArgs("SUP-1").
		WillReturnRows(supplierUserSQLRows(model.UserStatusPendingReview))
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = IF(? = 'disabled', NOW(), NULL) WHERE id = ? AND status = ?")).
		WithArgs(model.UserStatusActive, model.UserStatusActive, "SUP-1", model.UserStatusPendingReview).
		WillReturnResult(sqlmock.NewResult(0, 1))
	pa := &reviewPayloadArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "SupplierReviewCompleted", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewSupplierService(ms, withTx)

	err := svc.Review(t.Context(), "SUP-1", "approve", "", "ADMIN-1")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet(), "status 变更与 outbox INSERT 必须同事务")

	assert.Equal(t, "SUP-1", pa.parsed.SupplierID)
	assert.Equal(t, "approved", pa.parsed.Result)
	assert.Equal(t, []string{"SUP-1"}, pa.parsed.TargetUserIDs, "target_user_ids=［供应商本人］（N18 发布方解析）")

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "supplier_approved", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "supplier:SUP-1", fields["resource"])
	assert.Equal(t, "ADMIN-1", fields["user_id"])
	assert.Equal(t, "ADMIN-1", fields["field"], "approve 无原因，field=operator_id")
}

// TestSupplierReject 拒绝 → 同事务 status='disabled' +
// outbox SupplierReviewCompleted（result=rejected）+ 审计 supplier_rejected（field=reason）。
func TestSupplierReject(t *testing.T) {
	recorded := newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)

	mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
		WithArgs("SUP-1").
		WillReturnRows(supplierUserSQLRows(model.UserStatusPendingReview))
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = IF(? = 'disabled', NOW(), NULL) WHERE id = ? AND status = ?")).
		WithArgs(model.UserStatusDisabled, model.UserStatusDisabled, "SUP-1", model.UserStatusPendingReview).
		WillReturnResult(sqlmock.NewResult(0, 1))
	pa := &reviewPayloadArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "SupplierReviewCompleted", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewSupplierService(ms, withTx)

	err := svc.Review(t.Context(), "SUP-1", "reject", "资质不符", "ADMIN-1")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	assert.Equal(t, "rejected", pa.parsed.Result)

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "supplier_rejected", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "资质不符", fields["field"], "拒绝原因随审计记录（AD56）")
}

// TestSupplierReview_NotPending 非 pending_review 状态重复审核 → 409，不开事务。
func TestSupplierReview_NotPending(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{user: &model.User{ID: "SUP-1", Role: model.RoleSupplier, Status: model.UserStatusActive}}
	txCalls := 0
	svc := service.NewSupplierService(ms, countingWithTx(&txCalls))

	err := svc.Review(t.Context(), "SUP-1", "approve", "", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	assert.Zero(t, txCalls, "非待审核不得开事务")

	err = svc.Review(t.Context(), "SUP-1", "reject", "x", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	assert.Zero(t, txCalls)
}

// TestSupplierReview_NotFound 供应商不存在 → 404，不开事务。
func TestSupplierReview_NotFound(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{}
	txCalls := 0
	svc := service.NewSupplierService(ms, countingWithTx(&txCalls))

	err := svc.Review(t.Context(), "SUP-X", "approve", "", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Zero(t, txCalls)
}

// TestSupplierReview_InvalidAction action 白名单（approve/reject）→ 400，不查库。
func TestSupplierReview_InvalidAction(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{} // GetUserByID 未配置 → 若被调用返回 ErrUserNotFound（404）
	svc := service.NewSupplierService(ms, fakeWithTx())

	err := svc.Review(t.Context(), "SUP-1", "publish", "", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "invalid review action")
}

// TestSupplierReview_RejectMissingReason reject 必须附原因（AD56 审计附原因）→ 400，不查库。
func TestSupplierReview_RejectMissingReason(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{}
	svc := service.NewSupplierService(ms, fakeWithTx())

	for _, reason := range []string{"", "  "} {
		err := svc.Review(t.Context(), "SUP-1", "reject", reason, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrInvalidParam.Code, "a reason is required when rejecting")
	}
}

// TestSupplierReview_TxFails 事务失败（status 落库错误）→ 503，不写成功审计。
func TestSupplierReview_TxFails(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &supplierStore{
		user:        &model.User{ID: "SUP-1", Role: model.RoleSupplier, Status: model.UserStatusPendingReview},
		statusTxErr: errors.New("db down"),
	}
	svc := service.NewSupplierService(ms, fakeWithTx())

	err := svc.Review(t.Context(), "SUP-1", "approve", "", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Empty(t, recorded.FilterMessage("audit").All())
}

// TestSupplierReview_ConcurrentUpdate 前置检查通过但事务内条件更新未命中
// （并发下已被他人审核，UpdateStatusTx 返 false）→ 409，不发布事件不写审计
// （TOCTOU 防线：事务外读到的 pending_review 在事务内已失效）。
func TestSupplierReview_ConcurrentUpdate(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &supplierStore{
		user:         &model.User{ID: "SUP-1", Role: model.RoleSupplier, Status: model.UserStatusPendingReview},
		statusTxMiss: true,
	}
	svc := service.NewSupplierService(ms, fakeWithTx())

	err := svc.Review(t.Context(), "SUP-1", "approve", "", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	assert.Empty(t, recorded.FilterMessage("audit").All(), "未命中不得写成功审计")
}

// TestSupplierReview_NotSupplier 非供应商角色（如 customer）传入审核端点 → 404
// （防御性：/admin/suppliers/:id 路径对象必须是供应商，即使其状态恰为 pending_review）。
func TestSupplierReview_NotSupplier(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{user: &model.User{ID: "U-1", Role: model.RoleCustomer, Status: model.UserStatusPendingReview}}
	txCalls := 0
	svc := service.NewSupplierService(ms, countingWithTx(&txCalls))

	err := svc.Review(t.Context(), "U-1", "approve", "", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Zero(t, txCalls)
}

// TestTag_SupplierNotFound 标签 upsert/delete 前校验供应商存在性：
// 不存在 → 404，不开事务（防孤儿标签经事件传播到 sourcing-svc）。
func TestTag_SupplierNotFound(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{} // GetUserByID → ErrUserNotFound
	txCalls := 0
	svc := service.NewSupplierService(ms, countingWithTx(&txCalls))

	tags, err := svc.UpsertTag(t.Context(), "SUP-X", "porcelain", model.QualityStandardCE, "ADMIN-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Nil(t, tags)

	tags, err = svc.DeleteTag(t.Context(), "SUP-X", "porcelain", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Nil(t, tags)
	assert.Zero(t, txCalls, "供应商不存在不得开事务")
}

// --- U19 供应商列表/详情 ---

// TestSupplierList_WithTagFilter 品类标签筛选参数透传至 store（EXISTS 子查询在 store 层），
// 响应回显 GC23 分页字段。
func TestSupplierList_WithTagFilter(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{listTotal: 7}
	svc := service.NewSupplierService(ms, fakeWithTx())

	resp, err := svc.ListSuppliers(t.Context(), store.SupplierQuery{TagCategory: "porcelain", Page: 2, PageSize: 10})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "porcelain", ms.gotQuery.TagCategory)
	assert.Equal(t, 2, resp.Page)
	assert.Equal(t, 10, resp.PageSize)
	assert.Equal(t, int64(7), resp.Total)
}

// TestSupplierList_FilterByStatus status=pending_review 筛选生效（AD56 待审核列表数据源）。
func TestSupplierList_FilterByStatus(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{}
	svc := service.NewSupplierService(ms, fakeWithTx())

	resp, err := svc.ListSuppliers(t.Context(), store.SupplierQuery{Status: model.UserStatusPendingReview})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, model.UserStatusPendingReview, ms.gotQuery.Status)
}

// TestSupplierList_IncludesTags 列表响应 items 各项含 tags 数组（store 按页内 supplier_id
// 批量聚合）；无标签供应商 tags 为 []（非 null）；分页缺省归一化 page=1/page_size=20。
func TestSupplierList_IncludesTags(t *testing.T) {
	newObserverLogger(t)
	createdAt := time.Now().Truncate(time.Second)
	ms := &supplierStore{
		listRows: []store.SupplierRow{
			{User: model.User{
				ID: "SUP-1", Email: "s1@example.com", Name: "S1", Status: model.UserStatusActive,
				Country: "CN", RegionID: 1, Language: "zh", CreatedAt: createdAt,
			}, Tags: []model.SupplierTag{
				{ID: "TAG-1", SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardCE},
			}},
			{User: model.User{
				ID: "SUP-2", Email: "s2@example.com", Name: "S2", Status: model.UserStatusPendingReview,
				Country: "US", RegionID: 2, Language: "en", CreatedAt: createdAt,
			}},
		},
		listTotal: 2,
	}
	svc := service.NewSupplierService(ms, fakeWithTx())

	resp, err := svc.ListSuppliers(t.Context(), store.SupplierQuery{})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, 1, resp.Page, "page 缺省归一化为 1")
	assert.Equal(t, 20, resp.PageSize, "page_size 缺省归一化为 20")
	assert.Equal(t, int64(2), resp.Total)

	require.Len(t, resp.Items, 2)
	assert.Equal(t, "SUP-1", resp.Items[0].ID)
	assert.Equal(t, "s1@example.com", resp.Items[0].Email)
	assert.Equal(t, "S1", resp.Items[0].Name)
	assert.Equal(t, model.UserStatusActive, resp.Items[0].Status)
	assert.Equal(t, "CN", resp.Items[0].Country)
	assert.Equal(t, int8(1), resp.Items[0].RegionID)
	assert.Equal(t, createdAt, resp.Items[0].CreatedAt)
	require.Len(t, resp.Items[0].Tags, 1, "列表项含能力标签（U19/AD54）")
	assert.Equal(t, "porcelain", resp.Items[0].Tags[0].Category)

	assert.Equal(t, model.UserStatusPendingReview, resp.Items[1].Status)
	assert.NotNil(t, resp.Items[1].Tags, "无标签供应商 tags 应为 []（JSON 不输出 null）")
	assert.Empty(t, resp.Items[1].Tags)
}

// TestSupplierList_PageSizeOverflow page_size>100 → 400，且不查库。
func TestSupplierList_PageSizeOverflow(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{}
	svc := service.NewSupplierService(ms, fakeWithTx())

	resp, err := svc.ListSuppliers(t.Context(), store.SupplierQuery{PageSize: 101})
	assertAppErr(t, err, apperr.ErrInvalidParam.Code)
	assert.Nil(t, resp)
	assert.Zero(t, ms.listCalls, "分页参数非法不得查库")
}

// TestGetSupplier 详情含能力标签；供应商不存在 → 404。
func TestGetSupplier(t *testing.T) {
	newObserverLogger(t)
	createdAt := time.Now().Truncate(time.Second)
	ms := &supplierStore{supplier: &store.SupplierRow{
		User: model.User{
			ID: "SUP-1", Email: "s1@example.com", Name: "S1", Status: model.UserStatusActive,
			Country: "CN", RegionID: 1, Language: "zh", CreatedAt: createdAt,
		},
		Tags: []model.SupplierTag{
			{ID: "TAG-1", SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardCE},
		},
	}}
	svc := service.NewSupplierService(ms, fakeWithTx())

	item, err := svc.GetSupplier(t.Context(), "SUP-1")
	require.NoError(t, err)
	require.NotNil(t, item)
	assert.Equal(t, "SUP-1", item.ID)
	assert.Equal(t, "S1", item.Name)
	require.Len(t, item.Tags, 1)
	assert.Equal(t, "porcelain", item.Tags[0].Category)

	item, err = svc.GetSupplier(t.Context(), "SUP-X")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Nil(t, item)
}
