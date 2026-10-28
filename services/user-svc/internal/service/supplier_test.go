package service_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"github.com/cfac120/ganfanon/pkg/jwtx"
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
	// Review / SetStatus 路径
	user         *model.User // GetUserByID（nil → ErrUserNotFound）
	userErr      error
	statusTxMiss bool // UpdateStatusTx 返 updated=!miss（模拟并发下已被他人变更）
	statusTxErr  error
	statusErr    error // UpdateStatus（非事务）失败注入
	// 标签路径
	tags        []model.SupplierTag
	tagsErr     error
	upsertErr   error
	upsertCalls int
	deleteHit   bool // DeleteSupplierTagTx 返回（affected>0）
	deleteErr   error
	// Edit 路径
	updateErr error
	updates   []profileUpdateCall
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

func (m *supplierStore) UpdateStatusTx(_ context.Context, _ *sql.Tx, _, _, status string, _ time.Time) (bool, error) {
	if m.statusTxErr != nil {
		return false, m.statusTxErr
	}
	return !m.statusTxMiss, nil
}

func (m *supplierStore) UpdateStatus(_ context.Context, _, _ string, _ time.Time) error {
	return m.statusErr
}

func (m *supplierStore) UpdateProfileTx(_ context.Context, _ *sql.Tx, userID string, name, language, country *string, regionID *int8, _ time.Time) error {
	if m.updateErr != nil {
		return m.updateErr
	}
	m.updates = append(m.updates, profileUpdateCall{userID: userID, name: name, language: language, country: country, regionID: regionID})
	return nil
}

func (m *supplierStore) UpsertSupplierTagTx(_ context.Context, _ *sql.Tx, _, _ string, _ int, _ time.Time) error {
	m.upsertCalls++
	return m.upsertErr
}

func (m *supplierStore) DeleteSupplierTagTx(_ context.Context, _ *sql.Tx, _, _ string) (bool, error) {
	if m.deleteErr != nil {
		return false, m.deleteErr
	}
	return m.deleteHit, nil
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

// tagChangedPayloadArg 捕获 SupplierTagChanged outbox payload（U15 增量载荷：
// {event_id, supplier_id, category, quality_standard}——单行增量、一事件一行；
// 删除时 quality_standard 为 null）。
type tagChangedPayloadArg struct {
	parsed struct {
		EventID         string `json:"event_id"`
		SupplierID      string `json:"supplier_id"`
		Category        string `json:"category"`
		QualityStandard *int   `json:"quality_standard"`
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
	return a.parsed.EventID != "" && a.parsed.SupplierID != "" && a.parsed.Category != ""
}

// supplierChangedPayloadArg 捕获 UserSupplierChanged outbox payload（U22）。
type supplierChangedPayloadArg struct {
	parsed struct {
		EventID      string `json:"event_id"`
		SupplierID   string `json:"supplier_id"`
		Name         string `json:"name"`
		Status       string `json:"status"`
		FullSnapshot bool   `json:"full_snapshot"`
		Tags         []struct {
			Category        string `json:"category"`
			QualityStandard int    `json:"quality_standard"`
		} `json:"tags"`
	}
}

func (a *supplierChangedPayloadArg) Match(v driver.Value) bool {
	b, ok := v.([]byte)
	if !ok {
		return false
	}
	if err := json.Unmarshal(b, &a.parsed); err != nil {
		return false
	}
	return a.parsed.EventID != "" && a.parsed.SupplierID != "" && a.parsed.Name != "" && a.parsed.Status != ""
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

// tagChangedSQLRows 构造 GetSupplierTagsTx 的事务内查询结果行（tagCols 4 列序）。
func tagChangedSQLRows(now time.Time) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"supplier_id", "category", "quality_standard", "updated_at"}).
		AddRow("SUP-1", "porcelain", model.QualityStandardCE, now).
		AddRow("SUP-1", "stoneware", model.QualityStandardFDA, now)
}

// supplierUserSQLRows 构造 GetUserByID 查询结果行（users 19 列序，可空列 nil）。
func supplierUserSQLRows(status string) *sqlmock.Rows {
	return supplierUserSQLRowsWithName(status, "Supplier Co")
}

func supplierUserSQLRowsWithName(status, name string) *sqlmock.Rows {
	now := time.Now()
	return sqlmock.NewRows([]string{
		"id", "email", "name", "password_hash", "region_id", "country", "language", "role", "status",
		"sales_id", "sales_bound_at", "employee_no", "cert_id", "cert_status", "cert_issued_at", "must_change_password", "disabled_at", "created_at", "updated_at",
	}).AddRow("SUP-1", "sup@example.com", name, "hash", int8(1), "CN", "zh", jwtx.RoleSupplier, status,
		nil, nil, nil, nil, nil, nil, false, nil, now, now)
}

// countingWithTx 事务桩：统计调用次数（断言"校验失败不得开事务"）。
func countingWithTx(calls *int) service.TxFunc {
	return func(_ context.Context, _ func(*sql.Tx) error) error {
		*calls++
		return nil
	}
}

// --- U9 标签 upsert（U15 增量载荷） ---

// TestUpsertTag_EmitsIncrementalPayload upsert 同事务写 outbox SupplierTagChanged
// （U15 载荷权威源：{supplier_id, category, quality_standard} 单行增量，不携
// full_snapshot / tags[]）+ 返回全量 tags；审计 supplier_tag_changed（field=category）。
func TestUpsertTag_EmitsIncrementalPayload(t *testing.T) {
	recorded := newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)
	now := time.Now().Truncate(time.Second)

	// 供应商存在性预检查（事务外，角色=supplier）
	mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
		WithArgs("SUP-1").
		WillReturnRows(supplierUserSQLRows(model.UserStatusActive))
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
		WithArgs("SUP-1").
		WillReturnRows(sqlmock.NewRows([]string{"supplier_id", "category", "quality_standard", "updated_at"}).
			AddRow("SUP-1", "stoneware", model.QualityStandardFDA, now))
	mock.ExpectExec(regexp.QuoteMeta(
		"INSERT INTO supplier_tags (supplier_id, category, quality_standard, updated_at) VALUES (?, ?, ?, ?) "+
			"ON DUPLICATE KEY UPDATE quality_standard = VALUES(quality_standard), updated_at = VALUES(updated_at)")).
		WithArgs("SUP-1", "porcelain", model.QualityStandardCE, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	pa := &tagChangedPayloadArg{}
	aggArg := &valueArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), aggArg, "UserSupplierTagChanged", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
		WithArgs("SUP-1").
		WillReturnRows(tagChangedSQLRows(now))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewSupplierService(ms, nil, withTx)

	tags, err := svc.UpsertTag(t.Context(), "SUP-1", "porcelain", model.QualityStandardCE, "ADMIN-1")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet(), "tag 写入与 outbox INSERT 必须同事务")
	require.Len(t, tags, 2, "返回全量 tags（U9：响应返回更新后全量标签列表）")
	assert.Equal(t, "porcelain", tags[0].Category)

	assert.Equal(t, "SUP-1", aggArg.got, "outbox aggregate_id = supplier_id")
	assert.Equal(t, "SUP-1", pa.parsed.SupplierID)
	assert.Equal(t, "porcelain", pa.parsed.Category, "载荷为单行增量（category 定位）")
	require.NotNil(t, pa.parsed.QualityStandard, "upsert 携 quality_standard 值")
	assert.Equal(t, model.QualityStandardCE, *pa.parsed.QualityStandard)

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1, "upsert 恰好写一条审计")
	fields := audits[0].ContextMap()
	assert.Equal(t, "supplier_tag_changed", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "supplier:SUP-1", fields["resource"])
	assert.Equal(t, "ADMIN-1", fields["user_id"])
	assert.Equal(t, "porcelain", fields["category"])
}

// TestUpsertTag_SameValueIdempotent 同品类同等级重放 → 不 upsert、不发事件、不写审计。
func TestUpsertTag_SameValueIdempotent(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &supplierStore{
		user: &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive},
		tags: []model.SupplierTag{{SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardCE}},
	}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	tags, err := svc.UpsertTag(t.Context(), "SUP-1", "porcelain", model.QualityStandardCE, "ADMIN-1")
	require.NoError(t, err)
	require.Len(t, tags, 1)
	assert.Zero(t, ms.upsertCalls, "同值重放不得写库")
	assert.Empty(t, recorded.FilterMessage("audit").All(), "同值重放不得写审计")
}

// TestUpsertTag_InvalidQualityStandard 枚举白名单校验：
// quality_standard=6 或 -1 → 400，且不查库不开事务。
func TestUpsertTag_InvalidQualityStandard(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{}
	txCalls := 0
	svc := service.NewSupplierService(ms, nil, countingWithTx(&txCalls))

	for _, qs := range []int{6, -1} {
		tags, err := svc.UpsertTag(t.Context(), "SUP-1", "porcelain", qs, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrInvalidParam.Code)
		assert.Nil(t, tags)
	}
	assert.Zero(t, txCalls, "枚举非法不得开事务")
}

// TestUpsertTag_InvalidCategory category 须在固定 5 值 L1 材质白名单内（U9/PR3，
// model.ValidCategory，大小写敏感）→ 400，且不查库不开事务；
// L2 器型、拼接路径、中文名均拒绝（打标粒度仅 L1）。
func TestUpsertTag_InvalidCategory(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{}
	txCalls := 0
	svc := service.NewSupplierService(ms, nil, countingWithTx(&txCalls))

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
		user:      &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive},
		upsertErr: errors.New("db down"),
	}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	tags, err := svc.UpsertTag(t.Context(), "SUP-1", "porcelain", model.QualityStandardCE, "ADMIN-1")
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Nil(t, tags)
	assert.Empty(t, recorded.FilterMessage("audit").All(), "失败路径不写成功审计")
}

// --- U9 标签删除（幂等口径） ---

// TestDeleteTag_EmitsNullQuality 按 category 删除（实际删除）→ 同事务写 outbox
// SupplierTagChanged（U15：删除该品类标签时 quality_standard 携 NULL）+
// 审计 supplier_tag_changed；返回删除后剩余全量 tags。
func TestDeleteTag_EmitsNullQuality(t *testing.T) {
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
	pa := &tagChangedPayloadArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierTagChanged", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
		WithArgs("SUP-1").
		WillReturnRows(sqlmock.NewRows([]string{"supplier_id", "category", "quality_standard", "updated_at"}).
			AddRow("SUP-1", "porcelain", model.QualityStandardCE, now))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewSupplierService(ms, nil, withTx)

	tags, err := svc.DeleteTag(t.Context(), "SUP-1", "stoneware", "ADMIN-1")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet(), "tag 删除与 outbox INSERT 必须同事务")
	require.Len(t, tags, 1, "返回删除后剩余全量 tags")
	assert.Equal(t, "porcelain", tags[0].Category)

	assert.Equal(t, "stoneware", pa.parsed.Category)
	assert.Nil(t, pa.parsed.QualityStandard, "删除载荷 quality_standard 必须为 null（S5 消费端删行依据）")

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "supplier_tag_changed", fields["action"])
	assert.Equal(t, "success", fields["result"])
	assert.Equal(t, "supplier:SUP-1", fields["resource"])
}

// TestDeleteTag_Idempotent category 不存在 → 幂等成功：返回全量 tags、
// 不报错、不写审计、不发事件（U9 DELETE 幂等口径）。
func TestDeleteTag_Idempotent(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &supplierStore{
		user: &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive},
		tags: []model.SupplierTag{
			{SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardCE},
		},
		deleteHit: false, // affected=0
	}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	tags, err := svc.DeleteTag(t.Context(), "SUP-1", "stoneware", "ADMIN-1")
	require.NoError(t, err, "幂等删除不报错")
	require.Len(t, tags, 1)
	assert.Empty(t, recorded.FilterMessage("audit").All(), "幂等删除不写审计")
}

// TestDeleteTag_TxFails 事务失败 → 503，不写成功审计。
func TestDeleteTag_TxFails(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &supplierStore{
		user:      &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive},
		deleteErr: errors.New("db down"),
	}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	tags, err := svc.DeleteTag(t.Context(), "SUP-1", "stoneware", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	assert.Nil(t, tags)
	assert.Empty(t, recorded.FilterMessage("audit").All())
}

// --- U20 供应商审核 ---

// TestSupplierApprove 审核 pending_review 供应商通过 → 同事务 status='active' +
// outbox SupplierReviewCompleted（result=approved，target_user_ids=［供应商本人］）
// + UserSupplierChanged（供应商首次进入 sourcing 副本，U22）+
// 审计 supplier_review_approved result=approved。
func TestSupplierApprove(t *testing.T) {
	recorded := newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)
	now := time.Now().Truncate(time.Second)

	mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
		WithArgs("SUP-1").
		WillReturnRows(supplierUserSQLRows(model.UserStatusPendingReview))
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = ?, updated_at = ? WHERE id = ? AND status = ?")).
		WithArgs(model.UserStatusActive, nil, sqlmock.AnyArg(), "SUP-1", model.UserStatusPendingReview).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT .+ FROM users WHERE id = \\? FOR UPDATE").
		WithArgs("SUP-1").
		WillReturnRows(supplierUserSQLRows(model.UserStatusActive))
	pa := &reviewPayloadArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierReviewCompleted", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	// U22：approve 同事务发布 supplier.changed（事务内读全量标签）
	mock.ExpectQuery(regexp.QuoteMeta("SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
		WithArgs("SUP-1").
		WillReturnRows(tagChangedSQLRows(now))
	sc := &supplierChangedPayloadArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierChanged", sc, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewSupplierService(ms, nil, withTx)

	err := svc.Review(t.Context(), "SUP-1", "approve", "", "ADMIN-1")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet(), "status 变更与两个 outbox INSERT 必须同事务")

	assert.Equal(t, "SUP-1", pa.parsed.SupplierID)
	assert.Equal(t, "approved", pa.parsed.Result)
	assert.Equal(t, []string{"SUP-1"}, pa.parsed.TargetUserIDs, "target_user_ids=［供应商本人］（N18 发布方解析）")

	assert.Equal(t, "SUP-1", sc.parsed.SupplierID)
	assert.Equal(t, model.UserStatusActive, sc.parsed.Status, "approve 后 status=active")
	assert.False(t, sc.parsed.FullSnapshot, "增量事件 full_snapshot=false（每日快照才为 true）")

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "supplier_review_approved", fields["action"])
	assert.Equal(t, "approved", fields["result"])
	assert.Equal(t, "supplier:SUP-1", fields["resource"])
	assert.Equal(t, "ADMIN-1", fields["user_id"])
	assert.Equal(t, "ADMIN-1", fields["operator_id"])
}

// TestSupplierReject 拒绝 → 同事务 status='disabled' +
// outbox SupplierReviewCompleted（result=rejected）；不发 supplier.changed
// （U22：审核拒绝 disabled 不发布）+ 审计 supplier_review_rejected result=rejected（reason 字段）。
func TestSupplierReject(t *testing.T) {
	recorded := newObserverLogger(t)
	ms, sqlDB, mock := newSQLStore(t)

	mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
		WithArgs("SUP-1").
		WillReturnRows(supplierUserSQLRows(model.UserStatusPendingReview))
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = ?, updated_at = ? WHERE id = ? AND status = ?")).
		WithArgs(model.UserStatusDisabled, sqlmock.AnyArg(), sqlmock.AnyArg(), "SUP-1", model.UserStatusPendingReview).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT .+ FROM users WHERE id = \\? FOR UPDATE").
		WithArgs("SUP-1").
		WillReturnRows(supplierUserSQLRows(model.UserStatusDisabled))
	pa := &reviewPayloadArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierReviewCompleted", pa, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
	svc := service.NewSupplierService(ms, nil, withTx)

	err := svc.Review(t.Context(), "SUP-1", "reject", "资质不符", "ADMIN-1")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet(), "reject 只发 #32，不发 supplier.changed（U22）")
	assert.Equal(t, "rejected", pa.parsed.Result)

	audits := recorded.FilterMessage("audit").All()
	require.Len(t, audits, 1)
	fields := audits[0].ContextMap()
	assert.Equal(t, "supplier_review_rejected", fields["action"])
	assert.Equal(t, "rejected", fields["result"])
	assert.Equal(t, "资质不符", fields["reason"], "拒绝原因随审计记录（AD56）")
}

// TestSupplierReview_NotPending 非 pending_review 状态重复审核 → 409，不开事务。
func TestSupplierReview_NotPending(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{user: &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive}}
	txCalls := 0
	svc := service.NewSupplierService(ms, nil, countingWithTx(&txCalls))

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
	svc := service.NewSupplierService(ms, nil, countingWithTx(&txCalls))

	err := svc.Review(t.Context(), "SUP-X", "approve", "", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Zero(t, txCalls)
}

// TestSupplierReview_InvalidAction action 白名单（approve/reject）→ 400，不查库。
func TestSupplierReview_InvalidAction(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{} // GetUserByID 未配置 → 若被调用返回 ErrUserNotFound（404）
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	err := svc.Review(t.Context(), "SUP-1", "publish", "", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "invalid review action")
}

// TestSupplierReview_RejectMissingReason reject 必须附原因（AD56 审计附原因）→ 400，不查库。
func TestSupplierReview_RejectMissingReason(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	for _, reason := range []string{"", "  "} {
		err := svc.Review(t.Context(), "SUP-1", "reject", reason, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrInvalidParam.Code, "a reason is required when rejecting")
	}
}

// TestSupplierReview_TxFails 事务失败（status 落库错误）→ 503，不写成功审计。
func TestSupplierReview_TxFails(t *testing.T) {
	recorded := newObserverLogger(t)
	ms := &supplierStore{
		user:        &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusPendingReview},
		statusTxErr: errors.New("db down"),
	}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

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
		user:         &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusPendingReview},
		statusTxMiss: true,
	}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	err := svc.Review(t.Context(), "SUP-1", "approve", "", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	assert.Empty(t, recorded.FilterMessage("audit").All(), "未命中不得写成功审计")
}

// TestSupplierReview_NotSupplier 非供应商角色（如 customer）传入审核端点 → 404
// （防御性：/admin/suppliers/:id 路径对象必须是供应商）。
func TestSupplierReview_NotSupplier(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{user: &model.User{ID: "U-1", Role: jwtx.RoleCustomer, Status: model.UserStatusPendingReview}}
	txCalls := 0
	svc := service.NewSupplierService(ms, nil, countingWithTx(&txCalls))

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
	svc := service.NewSupplierService(ms, nil, countingWithTx(&txCalls))

	tags, err := svc.UpsertTag(t.Context(), "SUP-X", "porcelain", model.QualityStandardCE, "ADMIN-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Nil(t, tags)

	tags, err = svc.DeleteTag(t.Context(), "SUP-X", "porcelain", "ADMIN-1")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Nil(t, tags)
	assert.Zero(t, txCalls, "供应商不存在不得开事务")
}

// --- U19 编辑 / 状态 ---

// TestSupplierEdit 编辑白名单字段：name 变更同事务发 UserNameChanged +
// UserSupplierChanged；region_id 变更先 RevokeAll（fail-closed）；同值幂等。
func TestSupplierEdit(t *testing.T) {
	t.Run("name 变更发双事件", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms, sqlDB, mock := newSQLStore(t)
		now := time.Now().Truncate(time.Second)

		mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusActive))
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET name = ?, updated_at = ? WHERE id = ?")).
			WithArgs("New Name", sqlmock.AnyArg(), "SUP-1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		na := &userNameChangedPayloadArg{}
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserNameChanged", na, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery("SELECT .+ FROM users WHERE id = \\? FOR UPDATE").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRowsWithName(model.UserStatusActive, "New Name"))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
			WithArgs("SUP-1").
			WillReturnRows(tagChangedSQLRows(now))
		sc := &supplierChangedPayloadArg{}
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierChanged", sc, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()
		// 编辑响应回读详情
		mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusActive))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
			WithArgs("SUP-1").
			WillReturnRows(tagChangedSQLRows(now))

		withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
		svc := service.NewSupplierService(ms, nil, withTx)

		item, err := svc.Edit(t.Context(), "SUP-1", service.SupplierUpdateReq{Name: new("New Name")}, "ADMIN-1")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
		require.NotNil(t, item)
		assert.Equal(t, "SUP-1", item.UserID)
		assert.Equal(t, "New Name", sc.parsed.Name, "supplier.changed 携新名称（U22 副本同步）")

		audits := recorded.FilterMessage("audit").All()
		require.Len(t, audits, 1)
		assert.Equal(t, "supplier_master_changed", audits[0].ContextMap()["action"])
	})

	t.Run("pending_review 只落主数据不发 SE9", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms, sqlDB, mock := newSQLStore(t)
		now := time.Now().Truncate(time.Second)

		// U22：pending_review 供应商不发布 user.supplier.changed（未过审不进寻源名录，
		// U20 / S4）——事务内只允许 UPDATE + UserNameChanged 一条 outbox INSERT，
		// 无多余的 tags 读与 SE9 INSERT（sqlmock 有序断言，多发即报错）。
		mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusPendingReview))
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET name = ?, updated_at = ? WHERE id = ?")).
			WithArgs("New Name", sqlmock.AnyArg(), "SUP-1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		na := &userNameChangedPayloadArg{}
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserNameChanged", na, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery("SELECT .+ FROM users WHERE id = \\? FOR UPDATE").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRowsWithName(model.UserStatusPendingReview, "New Name"))
		mock.ExpectCommit()
		// 编辑响应回读详情（与事务内事件无关，不受状态影响）
		mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusPendingReview))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
			WithArgs("SUP-1").
			WillReturnRows(tagChangedSQLRows(now))

		withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
		svc := service.NewSupplierService(ms, nil, withTx)

		item, err := svc.Edit(t.Context(), "SUP-1", service.SupplierUpdateReq{Name: new("New Name")}, "ADMIN-1")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
		require.NotNil(t, item)
		assert.Equal(t, model.UserStatusPendingReview, item.Status)
		assert.Len(t, recorded.FilterMessage("audit").All(), 1, "主数据变更仍落审计账")
	})

	t.Run("region 变更先吊销（fail-closed）", func(t *testing.T) {
		newObserverLogger(t)
		ms := &supplierStore{user: &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive, RegionID: 1, Language: "zh"}}
		ts := &fakeTokenStore{revokeErr: assert.AnError}
		svc := service.NewSupplierService(ms, ts, fakeWithTx())

		_, err := svc.Edit(t.Context(), "SUP-1", service.SupplierUpdateReq{RegionID: new(3)}, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
		assert.Empty(t, ms.updates, "吊销失败不得落库（U19 fail-closed）")
	})

	t.Run("同值幂等", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms := &supplierStore{
			user:     &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive, Name: "Old", Language: "zh"},
			tags:     nil,
			supplier: nil,
		}
		// GetSupplier 幂等路径走 GetSupplierByID → supplier nil → 404；改为配置 supplier
		ms.supplier = &store.SupplierRow{User: *ms.user, Tags: nil}
		txCalls := 0
		svc := service.NewSupplierService(ms, nil, countingWithTx(&txCalls))

		_, err := svc.Edit(t.Context(), "SUP-1", service.SupplierUpdateReq{Name: new("Old")}, "ADMIN-1")
		require.NoError(t, err)
		assert.Zero(t, txCalls, "无实际变更不得开事务")
		assert.Empty(t, recorded.FilterMessage("audit").All())
	})
}

// TestSupplierSetStatus 作用域限 active ↔ disabled：pending_review → 409（E10 ⑫）；
// 禁用先 RevokeAll 再落库；启用发 #32(result=approved) + supplier.changed +
// 审计 supplier_enabled result=recovered_from_rejected；同值幂等。
func TestSupplierSetStatus(t *testing.T) {
	t.Run("pending_review 拒绝", func(t *testing.T) {
		newObserverLogger(t)
		ms := &supplierStore{user: &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusPendingReview}}
		txCalls := 0
		svc := service.NewSupplierService(ms, nil, countingWithTx(&txCalls))

		err := svc.SetStatus(t.Context(), "SUP-1", model.UserStatusActive, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrFailedPrecondition.Code,
			"account is under review; use the approve/reject endpoints")
		assert.Zero(t, txCalls)
	})

	t.Run("禁用先吊销", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms, sqlDB, mock := newSQLStore(t)
		now := time.Now().Truncate(time.Second)
		ts := &fakeTokenStore{}

		mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusActive))
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = ?, updated_at = ? WHERE id = ? AND status = ?")).
			WithArgs(model.UserStatusDisabled, sqlmock.AnyArg(), sqlmock.AnyArg(), "SUP-1", model.UserStatusActive).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery("SELECT .+ FROM users WHERE id = \\? FOR UPDATE").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusDisabled))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
			WithArgs("SUP-1").
			WillReturnRows(tagChangedSQLRows(now))
		sc := &supplierChangedPayloadArg{}
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierChanged", sc, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()

		withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
		svc := service.NewSupplierService(ms, ts, withTx)

		require.NoError(t, svc.SetStatus(t.Context(), "SUP-1", model.UserStatusDisabled, "ADMIN-1"))
		require.NoError(t, mock.ExpectationsWereMet())
		assert.Equal(t, []string{"SUP-1"}, ts.revoked, "禁用必须先吊销全部会话（U19）")
		assert.Equal(t, model.UserStatusDisabled, sc.parsed.Status)
		assert.Len(t, recorded.FilterMessage("audit").All(), 1)
	})

	t.Run("禁用吊销失败状态不变", func(t *testing.T) {
		newObserverLogger(t)
		ms := &supplierStore{user: &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive}}
		ts := &fakeTokenStore{revokeErr: assert.AnError}
		svc := service.NewSupplierService(ms, ts, fakeWithTx())

		err := svc.SetStatus(t.Context(), "SUP-1", model.UserStatusDisabled, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)
	})

	t.Run("启用发双事件（恢复路径）", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms, sqlDB, mock := newSQLStore(t)
		now := time.Now().Truncate(time.Second)

		mock.ExpectQuery("SELECT .+ FROM users WHERE id =").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusDisabled))
		mock.ExpectBegin()
		mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = ?, updated_at = ? WHERE id = ? AND status = ?")).
			WithArgs(model.UserStatusActive, nil, sqlmock.AnyArg(), "SUP-1", model.UserStatusDisabled).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery("SELECT .+ FROM users WHERE id = \\? FOR UPDATE").
			WithArgs("SUP-1").
			WillReturnRows(supplierUserSQLRows(model.UserStatusActive))
		pa := &reviewPayloadArg{}
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierReviewCompleted", pa, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery(regexp.QuoteMeta("SELECT supplier_id, category, quality_standard, updated_at FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
			WithArgs("SUP-1").
			WillReturnRows(tagChangedSQLRows(now))
		sc := &supplierChangedPayloadArg{}
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierChanged", sc, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectCommit()

		withTx := func(ctx context.Context, fn func(*sql.Tx) error) error { return db.WithTx(ctx, sqlDB, fn) }
		svc := service.NewSupplierService(ms, nil, withTx)

		require.NoError(t, svc.SetStatus(t.Context(), "SUP-1", model.UserStatusActive, "ADMIN-1"))
		require.NoError(t, mock.ExpectationsWereMet())
		assert.Equal(t, "approved", pa.parsed.Result, "恢复路径 #32 result=approved（U20）")
		assert.Equal(t, []string{"SUP-1"}, pa.parsed.TargetUserIDs)
		assert.Equal(t, model.UserStatusActive, sc.parsed.Status)

		audits := recorded.FilterMessage("audit").All()
		require.Len(t, audits, 1)
		fields := audits[0].ContextMap()
		assert.Equal(t, "supplier_enabled", fields["action"])
		assert.Equal(t, "recovered_from_rejected", fields["result"])
	})

	t.Run("禁用 CAS 未命中返 409", func(t *testing.T) {
		newObserverLogger(t)
		// 并发下状态已被他人变更（事务内条件更新未命中）按状态机兜底返
		// FailedPrecondition（409），不得报 5xx（§九 通用约定 ⑧③ / GC2）。
		ms := &supplierStore{user: &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive}, statusTxMiss: true}
		ts := &fakeTokenStore{}
		svc := service.NewSupplierService(ms, ts, fakeWithTx())

		err := svc.SetStatus(t.Context(), "SUP-1", model.UserStatusDisabled, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	})

	t.Run("启用 CAS 未命中返 409", func(t *testing.T) {
		newObserverLogger(t)
		ms := &supplierStore{user: &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusDisabled}, statusTxMiss: true}
		svc := service.NewSupplierService(ms, nil, fakeWithTx())

		err := svc.SetStatus(t.Context(), "SUP-1", model.UserStatusActive, "ADMIN-1")
		assertAppErr(t, err, apperr.ErrFailedPrecondition.Code)
	})

	t.Run("同值幂等", func(t *testing.T) {
		recorded := newObserverLogger(t)
		ms := &supplierStore{user: &model.User{ID: "SUP-1", Role: jwtx.RoleSupplier, Status: model.UserStatusActive}}
		txCalls := 0
		svc := service.NewSupplierService(ms, nil, countingWithTx(&txCalls))

		require.NoError(t, svc.SetStatus(t.Context(), "SUP-1", model.UserStatusActive, "ADMIN-1"))
		assert.Zero(t, txCalls)
		assert.Empty(t, recorded.FilterMessage("audit").All())
	})
}

// --- U19 供应商列表/详情 ---

// TestSupplierList_WithCategoryFilter 品类标签筛选参数（category，§9.1 L989）
// 透传至 store（EXISTS 子查询在 store 层），响应回显 GC23 分页字段。
func TestSupplierList_WithCategoryFilter(t *testing.T) {
	newObserverLogger(t)
	ms := &supplierStore{listTotal: 7}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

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
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	resp, err := svc.ListSuppliers(t.Context(), store.SupplierQuery{Status: model.UserStatusPendingReview})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, model.UserStatusPendingReview, ms.gotQuery.Status)
}

// TestSupplierList_IncludesTags 列表响应 items 各项含 tags 数组（store 按页内
// supplier_id 批量聚合）；无标签供应商 tags 为 []（非 null）；分页缺省归一化。
func TestSupplierList_IncludesTags(t *testing.T) {
	newObserverLogger(t)
	createdAt := time.Now().Truncate(time.Second)
	ms := &supplierStore{
		listRows: []store.SupplierRow{
			{User: model.User{
				ID: "SUP-1", Email: "s1@example.com", Name: "S1", Status: model.UserStatusActive,
				Country: "CN", RegionID: 1, Language: "zh", CreatedAt: createdAt,
			}, Tags: []model.SupplierTag{
				{SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardCE},
			}},
			{User: model.User{
				ID: "SUP-2", Email: "s2@example.com", Name: "S2", Status: model.UserStatusPendingReview,
				Country: "US", RegionID: 2, Language: "en", CreatedAt: createdAt,
			}},
		},
		listTotal: 2,
	}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	resp, err := svc.ListSuppliers(t.Context(), store.SupplierQuery{})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, 1, resp.Page, "page 缺省归一化为 1")
	assert.Equal(t, 20, resp.PageSize, "page_size 缺省归一化为 20")
	assert.Equal(t, int64(2), resp.Total)

	require.Len(t, resp.Items, 2)
	assert.Equal(t, "SUP-1", resp.Items[0].UserID)
	assert.Equal(t, "s1@example.com", resp.Items[0].Email)
	assert.Equal(t, "S1", resp.Items[0].Name)
	assert.Equal(t, model.UserStatusActive, resp.Items[0].Status)
	assert.Equal(t, "CN", resp.Items[0].Country)
	assert.Equal(t, int16(1), resp.Items[0].RegionID)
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
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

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
			{SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardCE},
		},
	}}
	svc := service.NewSupplierService(ms, nil, fakeWithTx())

	item, err := svc.GetSupplier(t.Context(), "SUP-1")
	require.NoError(t, err)
	require.NotNil(t, item)
	assert.Equal(t, "SUP-1", item.UserID)
	assert.Equal(t, "S1", item.Name)
	require.Len(t, item.Tags, 1)
	assert.Equal(t, "porcelain", item.Tags[0].Category)

	item, err = svc.GetSupplier(t.Context(), "SUP-X")
	assertAppErr(t, err, apperr.ErrNotFound.Code)
	assert.Nil(t, item)
}
