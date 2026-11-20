package store

import (
	"context"
	"database/sql/driver"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/stretchr/testify/require"
)

// listColumns 列表行 16 列（S1 17 列剔除 items/top3 + bid_submitted，§9.4 列表字段集）。
var listColumns = []string{
	"id", "order_id", "status", "deadline", "quote_deadline_notified_at", "sales_id",
	"categories", "quality_standard", "supplier_id", "selection_source", "quote_count",
	"selected_at", "cancelled_at", "created_at", "updated_at", "bid_submitted",
}

func listRowValues() []driverValue {
	ts := time.Date(2026, 11, 16, 1, 2, 3, 0, time.UTC)
	return []driverValue{"s1", "o1", model.StatusOpen, ts, nil, nil, []byte(`["porcelain"]`), 1, nil, nil, 0, nil, nil, ts, ts, false}
}

// driverValue 是 sqlmock 行值类型别名（测试专用）。
type driverValue = driver.Value

// anchored 把期望 SQL 锚定整串（sqlmock 默认子串匹配，负向断言必须锚定）。
func anchored(s string) string {
	return `(?s)^` + regexp.QuoteMeta(s) + `$`
}

func expectListRows(mock sqlmock.Sqlmock, sqlRe string, args []driverValue, rows *sqlmock.Rows) {
	mock.ExpectQuery(sqlRe).WithArgs(args...).WillReturnRows(rows)
}

// TestStore_ListSourcingPredicates — 列表 SQL 谓词（§9.4 / S1）：
// SUP 以邀约快照或当前 supplier_id 过滤（内部角色全量、不得携带邀约过滤）；
// bid_submitted / win 参数只收窄；排序 created_at DESC, id ASC。
func TestStore_ListSourcingPredicates(t *testing.T) {
	const listPrefix = `SELECT sr.id, sr.order_id, sr.status, sr.deadline, sr.quote_deadline_notified_at, sr.sales_id, sr.categories, sr.quality_standard, sr.supplier_id, sr.selection_source, sr.quote_count, sr.selected_at, sr.cancelled_at, sr.created_at, sr.updated_at, EXISTS(SELECT 1 FROM bids b WHERE b.sourcing_id = sr.id AND b.supplier_id = ?) AS bid_submitted FROM sourcing_requests sr`
	const orderSuffix = ` ORDER BY sr.created_at DESC, sr.id ASC LIMIT ? OFFSET ?`

	t.Run("SUP 以邀约或当前 supplier_id 过滤", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		expectListRows(mock,
			anchored(listPrefix+` WHERE (EXISTS (SELECT 1 FROM sourcing_invitations si WHERE si.sourcing_id = sr.id AND si.supplier_id = ?) OR sr.supplier_id = ?)`+orderSuffix),
			[]driverValue{"u1", "u1", "u1", 20, 0},
			sqlmock.NewRows(listColumns).AddRow(listRowValues()...),
		)
		mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM sourcing_requests sr WHERE (EXISTS (SELECT 1 FROM sourcing_invitations si WHERE si.sourcing_id = sr.id AND si.supplier_id = ?) OR sr.supplier_id = ?)`)).
			WithArgs("u1", "u1").WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))

		items, total, err := NewMySQLStore(db).ListSourcing(context.Background(), model.SourcingListFilter{
			ActorRole: jwtx.RoleSupplier, ActorID: "u1", Page: 1, PageSize: 20,
		})
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.EqualValues(t, 1, total)
		require.NoError(t, mock.ExpectationsWereMet(), "SUP 过滤谓词形状不符即此处失败")
	})

	t.Run("内部角色全量（不带邀约过滤）", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		expectListRows(mock,
			anchored(listPrefix+orderSuffix),
			[]driverValue{"a1", 20, 0},
			sqlmock.NewRows(listColumns).AddRow(listRowValues()...),
		)
		mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM sourcing_requests sr`)).
			WithArgs().WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))

		items, total, err := NewMySQLStore(db).ListSourcing(context.Background(), model.SourcingListFilter{
			ActorRole: jwtx.RoleAdmin, ActorID: "a1", Page: 1, PageSize: 20,
		})
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.EqualValues(t, 1, total)
		require.NoError(t, mock.ExpectationsWereMet(), "内部角色若混入邀约过滤，锚定正则不匹配即此处失败")
	})

	t.Run("SUP win=false 为 NULL 安全的取反（未选定行不落选）", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		expectListRows(mock,
			anchored(listPrefix+` WHERE (EXISTS (SELECT 1 FROM sourcing_invitations si WHERE si.sourcing_id = sr.id AND si.supplier_id = ?) OR sr.supplier_id = ?) AND (sr.supplier_id IS NULL OR sr.supplier_id <> ? OR sr.status <> 'SUPPLIER_SELECTED')`+orderSuffix),
			[]driverValue{"u1", "u1", "u1", "u1", 20, 0},
			sqlmock.NewRows(listColumns).AddRow(listRowValues()...),
		)
		mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM sourcing_requests sr WHERE (EXISTS (SELECT 1 FROM sourcing_invitations si WHERE si.sourcing_id = sr.id AND si.supplier_id = ?) OR sr.supplier_id = ?) AND (sr.supplier_id IS NULL OR sr.supplier_id <> ? OR sr.status <> 'SUPPLIER_SELECTED')`)).
			WithArgs("u1", "u1", "u1").WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))

		win := false
		_, _, err = NewMySQLStore(db).ListSourcing(context.Background(), model.SourcingListFilter{
			ActorRole: jwtx.RoleSupplier, ActorID: "u1", Win: &win, Page: 1, PageSize: 20,
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet(), "win=false 必须 NULL 安全取反（supplier_id IS NULL 不可落选）")
	})

	t.Run("SUP bid_submitted=false 收窄为 NOT EXISTS", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		expectListRows(mock,
			anchored(listPrefix+` WHERE (EXISTS (SELECT 1 FROM sourcing_invitations si WHERE si.sourcing_id = sr.id AND si.supplier_id = ?) OR sr.supplier_id = ?) AND NOT EXISTS (SELECT 1 FROM bids b WHERE b.sourcing_id = sr.id AND b.supplier_id = ?)`+orderSuffix),
			[]driverValue{"u1", "u1", "u1", "u1", 20, 0},
			sqlmock.NewRows(listColumns).AddRow(listRowValues()...),
		)
		mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM sourcing_requests sr WHERE (EXISTS (SELECT 1 FROM sourcing_invitations si WHERE si.sourcing_id = sr.id AND si.supplier_id = ?) OR sr.supplier_id = ?) AND NOT EXISTS (SELECT 1 FROM bids b WHERE b.sourcing_id = sr.id AND b.supplier_id = ?)`)).
			WithArgs("u1", "u1", "u1").WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))

		submitted := false
		_, _, err = NewMySQLStore(db).ListSourcing(context.Background(), model.SourcingListFilter{
			ActorRole: jwtx.RoleSupplier, ActorID: "u1", BidSubmitted: &submitted, Page: 1, PageSize: 20,
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet(), "bid_submitted=false 谓词形状不符即此处失败")
	})
}

// TestStore_ListBidsBySourcingOrdering — 详情内部 bids 按 quote_amount 数值升序、并列按 supplier_id ASC
// （DECIMAL 列直接数值排序，不得转字符串排序——"2.10" 须排在 "10.00" 前，真库种子验证归组件⑧）。
func TestStore_ListBidsBySourcingOrdering(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)
	mock.ExpectQuery(anchored(`SELECT id, sourcing_id, supplier_id, quote_amount, quote_lead_days, updated_at, created_at FROM bids WHERE sourcing_id = ? ORDER BY quote_amount ASC, supplier_id ASC`)).
		WithArgs("s1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "sourcing_id", "supplier_id", "quote_amount", "quote_lead_days", "updated_at", "created_at"}).
			AddRow("b1", "s1", "u1", "2.10", 10, nil, time.Now()).
			AddRow("b2", "s1", "u2", "10.00", 20, nil, time.Now()))

	bids, err := NewMySQLStore(db).ListBidsBySourcingTx(context.Background(), tx, "s1")
	require.NoError(t, err)
	require.Len(t, bids, 2)
	require.NoError(t, mock.ExpectationsWereMet(), "数值升序 ORDER BY 形状不符即此处失败")
}

// TestStore_ListBidsBySupplierPredicates — S23 历史报价：仅本人 + win 取反 + 稳定排序。
func TestStore_ListBidsBySupplierPredicates(t *testing.T) {
	const selectPrefix = `SELECT b.sourcing_id, sr.status, b.quote_amount, b.quote_lead_days, b.created_at, b.updated_at, (sr.supplier_id = b.supplier_id AND sr.status = 'SUPPLIER_SELECTED') AS win FROM bids b JOIN sourcing_requests sr ON sr.id = b.sourcing_id WHERE b.supplier_id = ?`
	const orderSuffix = ` ORDER BY COALESCE(b.updated_at, b.created_at) DESC, b.sourcing_id ASC LIMIT ? OFFSET ?`
	bidCols := []string{"sourcing_id", "status", "quote_amount", "quote_lead_days", "created_at", "updated_at", "win"}

	t.Run("win=false NULL 安全取反 + 稳定排序", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectQuery(anchored(selectPrefix+` AND (sr.supplier_id IS NULL OR sr.supplier_id <> ? OR sr.status <> 'SUPPLIER_SELECTED')`+orderSuffix)).
			WithArgs("u1", "u1", 20, 0).
			WillReturnRows(sqlmock.NewRows(bidCols).AddRow("s1", model.StatusOpen, "10.00", 15, time.Now(), nil, false))
		mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM bids b JOIN sourcing_requests sr ON sr.id = b.sourcing_id WHERE b.supplier_id = ? AND (sr.supplier_id IS NULL OR sr.supplier_id <> ? OR sr.status <> 'SUPPLIER_SELECTED')`)).
			WithArgs("u1", "u1").WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))

		win := false
		items, total, err := NewMySQLStore(db).ListBidsBySupplier(context.Background(), "u1", &win, 1, 20)
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.EqualValues(t, 1, total)
		require.False(t, items[0].Win)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("win=true 只命中本人当前中标", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectQuery(anchored(selectPrefix+` AND sr.supplier_id = ? AND sr.status = 'SUPPLIER_SELECTED'`+orderSuffix)).
			WithArgs("u1", "u1", 20, 0).
			WillReturnRows(sqlmock.NewRows(bidCols).AddRow("s1", model.StatusSupplierSelected, "10.00", 15, time.Now(), nil, true))
		mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM bids b JOIN sourcing_requests sr ON sr.id = b.sourcing_id WHERE b.supplier_id = ? AND sr.supplier_id = ? AND sr.status = 'SUPPLIER_SELECTED'`)).
			WithArgs("u1", "u1").WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))

		win := true
		items, _, err := NewMySQLStore(db).ListBidsBySupplier(context.Background(), "u1", &win, 1, 20)
		require.NoError(t, err)
		require.True(t, items[0].Win)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// TestStore_ListSupplierBidStatsPredicates — S21 同基集：created_at 两端点均含、supplier_id 升序；
// 逆序区间只查副本全零行（不执行 bids 聚合 SQL，sqlmock 对未登记查询直接报错）。
func TestStore_ListSupplierBidStatsPredicates(t *testing.T) {
	statsCols := []string{"supplier_id", "name", "total_bids", "wins"}

	t.Run("正常区间：两端点含边界 + supplier_id ASC + 同基集 JOIN", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 15, 23, 59, 59, 0, time.UTC)
		mock.ExpectQuery(anchored(`SELECT s.supplier_id, s.name, COUNT(b.id) AS total_bids, COUNT(sr.id) AS wins FROM suppliers s LEFT JOIN bids b ON b.supplier_id = s.supplier_id AND b.created_at >= ? AND b.created_at <= ? AND b.quote_amount > 0 AND b.quote_lead_days > 0 LEFT JOIN sourcing_requests sr ON sr.id = b.sourcing_id AND sr.status = 'SUPPLIER_SELECTED' AND sr.supplier_id = s.supplier_id GROUP BY s.supplier_id, s.name ORDER BY s.supplier_id ASC`)).
			WithArgs(from, to).
			WillReturnRows(sqlmock.NewRows(statsCols).AddRow("u1", "甲厂", 2, 1))

		items, err := NewMySQLStore(db).ListSupplierBidStats(context.Background(), model.SupplierStatsFilter{
			TimeFrom: &from, TimeTo: &to,
		})
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.Equal(t, 2, items[0].TotalBids)
		require.Equal(t, 1, items[0].Wins)
		require.InDelta(t, 0.5, items[0].WinRate, 1e-9)
		require.NoError(t, mock.ExpectationsWereMet(), "边界/基集/排序 SQL 形状不符即此处失败")
	})

	t.Run("逆序区间：副本全零行、不执行聚合 SQL", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		from, to := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
		mock.ExpectQuery(anchored(`SELECT s.supplier_id, s.name, 0 AS total_bids, 0 AS wins FROM suppliers s ORDER BY s.supplier_id ASC`)).
			WillReturnRows(sqlmock.NewRows(statsCols).AddRow("u1", "甲厂", 0, 0))

		items, err := NewMySQLStore(db).ListSupplierBidStats(context.Background(), model.SupplierStatsFilter{
			TimeFrom: &from, TimeTo: &to,
		})
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.Zero(t, items[0].TotalBids)
		require.Zero(t, items[0].WinRate)
		require.NoError(t, mock.ExpectationsWereMet(), "逆序区间若执行 bids 聚合查询，未登记查询会在此失败")
	})
}

// TestStore_ListSupplierDistributionOrdering — ④ 分布按 count DESC, category ASC 稳定排序（S20）。
func TestStore_ListSupplierDistributionOrdering(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectQuery(anchored(`SELECT t.category, COUNT(DISTINCT t.supplier_id) AS cnt FROM supplier_tags t JOIN suppliers s ON s.supplier_id = t.supplier_id AND s.status = 'active' GROUP BY t.category ORDER BY COUNT(DISTINCT t.supplier_id) DESC, t.category ASC`)).
		WillReturnRows(sqlmock.NewRows([]string{"category", "cnt"}).AddRow(model.MaterialPorcelain, 3))

	items, err := NewMySQLStore(db).ListSupplierDistribution(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.NoError(t, mock.ExpectationsWereMet(), "分布排序/active 过滤形状不符即此处失败")
}

// TestStore_ListDeadLettersUnion — 双死信 UNION ALL 归一后统一分页（OR20 ④；
// 不得分别取两页再拼接；发布侧 topic / consumer_group 空串占位、消费侧 moved_at NULL）。
func TestStore_ListDeadLettersUnion(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	dlCols := []string{"id", "source", "event_id", "event_type", "topic", "consumer_group", "payload", "error_message", "delivery_attempts", "trace_context", "created_at", "moved_at"}
	ts := time.Date(2026, 11, 16, 1, 2, 3, 0, time.UTC)
	mock.ExpectQuery(anchored(`SELECT id, 'publish' AS source, original_id AS event_id, event_type, '' AS topic, '' AS consumer_group, payload, COALESCE(error_message, '') AS error_message, delivery_attempts, trace_context, original_created_at AS created_at, moved_at FROM outbox_dead_letter UNION ALL SELECT id, 'consume' AS source, event_id, event_type, topic, consumer_group, payload, COALESCE(error_message, '') AS error_message, retry_count AS delivery_attempts, trace_context, created_at, NULL AS moved_at FROM consumer_dead_letter ORDER BY created_at DESC, source ASC, id ASC LIMIT ? OFFSET ?`)).
		WithArgs(20, 0).
		WillReturnRows(sqlmock.NewRows(dlCols).
			AddRow("d1", "publish", "evt1", "SourcingPublished", "", "", []byte(`{}`), "kafka timeout", 10, nil, ts, ts).
			AddRow("d2", "consume", "evt2", "order.confirmed", "order-events", "sourcing-svc-order", []byte(`{}`), "bad payload", 5, nil, ts, nil))
	mock.ExpectQuery(anchored(`SELECT (SELECT COUNT(*) FROM outbox_dead_letter) + (SELECT COUNT(*) FROM consumer_dead_letter)`)).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(2))

	items, total, err := NewMySQLStore(db).ListDeadLetters(context.Background(), 1, 20)
	require.NoError(t, err)
	require.Len(t, items, 2)
	require.EqualValues(t, 2, total)
	require.Equal(t, model.SourcePublish, items[0].Source)
	require.Equal(t, "", items[0].Topic)
	require.NotNil(t, items[0].MovedAt)
	require.Equal(t, model.SourceConsume, items[1].Source)
	require.Nil(t, items[1].MovedAt)
	require.Equal(t, "order-events", items[1].Topic)
	require.NoError(t, mock.ExpectationsWereMet(), "UNION ALL 归一 SQL 形状不符即此处失败")
}

// TestStore_AggregateDashboardStatsWindow — ①—③ 时间窗只按 sourcing_requests.created_at 过滤
// （bids / invitations 经 JOIN ON 内嵌同窗条件，不得用各自时间列过滤，S20）。
func TestStore_AggregateDashboardStatsWindow(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 15, 23, 59, 59, 0, time.UTC)
	mock.ExpectQuery(anchored(`SELECT COALESCE(SUM(sr.status IN ('OPEN','UNDER_REVIEW')), 0) AS active, COALESCE(SUM(sr.status = 'UNDER_REVIEW'), 0) AS awaiting, COALESCE(SUM(sr.status IN ('SUPPLIER_SELECTED','CANCELLED')), 0) AS completed, COALESCE(SUM(sr.status = 'SUPPLIER_SELECTED'), 0) AS selected, COUNT(*) AS total FROM sourcing_requests sr WHERE sr.created_at >= ? AND sr.created_at <= ?`)).
		WithArgs(from, to).
		WillReturnRows(sqlmock.NewRows([]string{"active", "awaiting", "completed", "selected", "total"}).AddRow(2, 1, 1, 1, 3))
	mock.ExpectQuery(anchored(`SELECT COUNT(*) AS cnt FROM bids b JOIN sourcing_requests sr ON sr.id = b.sourcing_id AND sr.created_at >= ? AND sr.created_at <= ? WHERE b.quote_amount > 0 AND b.quote_lead_days > 0`)).
		WithArgs(from, to).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(2))
	mock.ExpectQuery(anchored(`SELECT COUNT(*) AS cnt FROM sourcing_invitations i JOIN sourcing_requests sr ON sr.id = i.sourcing_id AND sr.created_at >= ? AND sr.created_at <= ?`)).
		WithArgs(from, to).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(4))

	stats, err := NewMySQLStore(db).AggregateDashboardStats(context.Background(), model.StatsFilter{Start: &from, End: &to})
	require.NoError(t, err)
	require.EqualValues(t, 2, stats.ActiveAuctions)
	require.EqualValues(t, 1, stats.AwaitingSelection)
	require.EqualValues(t, 1, stats.CompletedAuctions)
	require.EqualValues(t, 3, stats.TotalAuctions)
	require.EqualValues(t, 2, stats.ActiveBids)
	require.InDelta(t, 0.5, stats.AvgBidRate, 1e-9)
	require.InDelta(t, 1.0/3.0, stats.SelectionRate, 1e-9)
	require.NoError(t, mock.ExpectationsWereMet(), "时间窗形状不符即此处失败")
}

// TestStore_DeadlineScanPredicates — #8 候选与到期清单的扫描谓词、LIMIT 与键集游标（S7）。
func TestStore_DeadlineScanPredicates(t *testing.T) {
	t.Run("ListDeadlineReminderCandidates 完整窗口谓词与批量上限", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectQuery(anchored(`SELECT ` + sourcingRequestColumns + ` FROM sourcing_requests WHERE status = 'OPEN' AND quote_deadline_notified_at IS NULL AND deadline BETWEEN NOW(3) AND DATE_ADD(NOW(3), INTERVAL 2 HOUR) ORDER BY deadline ASC, id ASC LIMIT ?`)).
			WithArgs(100).
			WillReturnRows(sqlmock.NewRows([]string{"id", "order_id", "status", "deadline", "quote_deadline_notified_at", "sales_id", "categories", "items", "quality_standard", "supplier_id", "selection_source", "quote_count", "top3", "selected_at", "cancelled_at", "created_at", "updated_at"}).
				AddRow("s1", "o1", model.StatusOpen, time.Now().Add(time.Hour), nil, nil, []byte(`["porcelain"]`), []byte(`[]`), 1, nil, nil, 0, nil, nil, nil, time.Now(), time.Now()))

		items, err := NewMySQLStore(db).ListDeadlineReminderCandidates(context.Background(), time.Time{}, "", 100)
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.NoError(t, mock.ExpectationsWereMet(), "#8 候选窗口谓词形状不符即此处失败")
	})

	t.Run("ListDueSourcing 到期谓词与批量上限", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		dueAt := time.Date(2026, 11, 16, 1, 0, 0, 0, time.UTC)
		mock.ExpectQuery(anchored(`SELECT id, deadline FROM sourcing_requests WHERE status = 'OPEN' AND deadline <= NOW(3) ORDER BY deadline ASC, id ASC LIMIT ?`)).
			WithArgs(100).
			WillReturnRows(sqlmock.NewRows([]string{"id", "deadline"}).AddRow("s1", dueAt))

		items, err := NewMySQLStore(db).ListDueSourcing(context.Background(), time.Time{}, "", 100)
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.Equal(t, "s1", items[0].ID)
		require.Equal(t, dueAt, items[0].Deadline)
		require.NoError(t, mock.ExpectationsWereMet(), "到期扫描谓词形状不符即此处失败")
	})

	t.Run("提醒下一页使用 deadline/id 游标", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		after := time.Date(2026, 11, 16, 1, 0, 0, 0, time.UTC)
		mock.ExpectQuery(anchored(`SELECT `+sourcingRequestColumns+` FROM sourcing_requests WHERE status = 'OPEN' AND quote_deadline_notified_at IS NULL AND deadline BETWEEN NOW(3) AND DATE_ADD(NOW(3), INTERVAL 2 HOUR) AND (deadline > ? OR (deadline = ? AND id > ?)) ORDER BY deadline ASC, id ASC LIMIT ?`)).
			WithArgs(after, after, "s1", 100).
			WillReturnRows(sqlmock.NewRows([]string{"id", "order_id", "status", "deadline", "quote_deadline_notified_at", "sales_id", "categories", "items", "quality_standard", "supplier_id", "selection_source", "quote_count", "top3", "selected_at", "cancelled_at", "created_at", "updated_at"}))
		items, err := NewMySQLStore(db).ListDeadlineReminderCandidates(context.Background(), after, "s1", 100)
		require.NoError(t, err)
		require.Empty(t, items)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("截止下一页使用 deadline/id 游标", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		after := time.Date(2026, 11, 16, 1, 0, 0, 0, time.UTC)
		mock.ExpectQuery(anchored(`SELECT id, deadline FROM sourcing_requests WHERE status = 'OPEN' AND deadline <= NOW(3) AND (deadline > ? OR (deadline = ? AND id > ?)) ORDER BY deadline ASC, id ASC LIMIT ?`)).
			WithArgs(after, after, "s1", 100).
			WillReturnRows(sqlmock.NewRows([]string{"id", "deadline"}))
		items, err := NewMySQLStore(db).ListDueSourcing(context.Background(), after, "s1", 100)
		require.NoError(t, err)
		require.Empty(t, items)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// TestStore_ListActiveSuppliersPredicate — active 名录强制 status='active' + supplier_id ASC（§9.4）。
func TestStore_ListActiveSuppliersPredicate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectQuery(anchored(`SELECT supplier_id, name, status, updated_at FROM suppliers WHERE status = 'active' ORDER BY supplier_id ASC LIMIT ? OFFSET ?`)).
		WithArgs(20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"supplier_id", "name", "status", "updated_at"}).
			AddRow("u1", "甲厂", "active", time.Now()))
	mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM suppliers WHERE status = 'active'`)).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))

	items, total, err := NewMySQLStore(db).ListActiveSuppliers(context.Background(), 1, 20)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.EqualValues(t, 1, total)
	require.NoError(t, mock.ExpectationsWereMet(), "active 过滤/排序形状不符即此处失败")
}

// TestStore_IsBidWindowOpenTxPredicate — 报价窗口复核谓词（S6：status='OPEN' 且 deadline > NOW(3)，
// 行锁串行点与 S7 截止事务共用；谓词时间一律 DB 时钟 NOW(3)）。
func TestStore_IsBidWindowOpenTxPredicate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)
	mock.ExpectQuery(anchored(`SELECT status = 'OPEN' AND deadline > NOW(3) FROM sourcing_requests WHERE id = ? FOR UPDATE`)).
		WithArgs("s1").
		WillReturnRows(sqlmock.NewRows([]string{"open"}).AddRow(true))

	open, err := NewMySQLStore(db).IsBidWindowOpenTx(context.Background(), tx, "s1")
	require.NoError(t, err)
	require.True(t, open)
	require.NoError(t, mock.ExpectationsWereMet(), "报价窗口谓词形状不符即此处失败")
}

// TestStore_CountOrphanBidsPredicate — 无法关联副本的报价脏行计数（S21 / §9.4 的 WARN 数据源；
// 与统计同窗同有效性口径）。
func TestStore_CountOrphanBidsPredicate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 15, 23, 59, 59, 0, time.UTC)
	mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM bids b LEFT JOIN suppliers s ON s.supplier_id = b.supplier_id WHERE s.supplier_id IS NULL AND b.created_at >= ? AND b.created_at <= ? AND b.quote_amount > 0 AND b.quote_lead_days > 0`)).
		WithArgs(from, to).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(2))

	cnt, err := NewMySQLStore(db).CountOrphanBids(context.Background(), &from, &to)
	require.NoError(t, err)
	require.EqualValues(t, 2, cnt)
	require.NoError(t, mock.ExpectationsWereMet(), "孤儿报价计数谓词形状不符即此处失败")
}

// TestStore_GetActiveSupplierByIDTxPredicate — manual 选定一致性校验必须 FOR UPDATE
// 锁定 suppliers 行（与 S22 upsert 串行，堵 check-then-act 竞态）；未命中 (nil, nil)。
func TestStore_GetActiveSupplierByIDTxPredicate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)
	mock.ExpectQuery(anchored(`SELECT supplier_id, name, status, updated_at FROM suppliers WHERE supplier_id = ? AND status = 'active' FOR UPDATE`)).
		WithArgs("u1").
		WillReturnRows(sqlmock.NewRows([]string{"supplier_id", "name", "status", "updated_at"}).
			AddRow("u1", "甲厂", "active", time.Now()))

	sup, err := NewMySQLStore(db).GetActiveSupplierByIDTx(context.Background(), tx, "u1")
	require.NoError(t, err)
	require.NotNil(t, sup)
	require.NoError(t, mock.ExpectationsWereMet(), "缺 FOR UPDATE 即锁定形状不符，此处失败")
}

// TestStore_UpsertSupplierTagsTx — S22 快照批量 upsert：多值 VALUES 一次往返 +
// ODKU 末值胜出；空集合不产生 SQL（未登记 exec 即失败）。
func TestStore_UpsertSupplierTagsTx(t *testing.T) {
	ts := time.Date(2026, 11, 16, 1, 2, 3, 0, time.UTC)

	t.Run("多行批量 upsert", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)
		mock.ExpectExec(anchored(`INSERT INTO supplier_tags (supplier_id, category, quality_standard, updated_at) VALUES (?, ?, ?, ?), (?, ?, ?, ?) ON DUPLICATE KEY UPDATE quality_standard = VALUES(quality_standard), updated_at = VALUES(updated_at)`)).
			WithArgs("u1", "porcelain", 2, ts, "u1", "glass", 1, ts).
			WillReturnResult(sqlmock.NewResult(0, 2))

		err = NewMySQLStore(db).UpsertSupplierTagsTx(context.Background(), tx, []model.SupplierTag{
			{SupplierID: "u1", Category: "porcelain", QualityStandard: 2, UpdatedAt: ts},
			{SupplierID: "u1", Category: "glass", QualityStandard: 1, UpdatedAt: ts},
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet(), "批量 SQL 形状不符即此处失败")
	})

	t.Run("空集合不写行", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)

		require.NoError(t, NewMySQLStore(db).UpsertSupplierTagsTx(context.Background(), tx, nil))
		require.NoError(t, mock.ExpectationsWereMet(), "空集合不得产生 SQL")
	})
}
