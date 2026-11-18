package service

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/stretchr/testify/require"
)

// TestHandleSupplierChanged — S22：主数据一律 upsert；full_snapshot=true 同事务替换该供应商
// 全部标签（先删后写、含 tags=[] 的删除语义）；false 不动标签副本；不影响其他供应商。
func TestHandleSupplierChanged(t *testing.T) {
	ev := model.SupplierChangedEvent{
		EventID: "evt-s1", SupplierID: "u1", Name: "甲厂", Status: "active",
		Tags: &[]model.SnapshotTag{
			{Category: model.MaterialPorcelain, QualityStandard: intPtr(2)},
			{Category: model.MaterialGlass, QualityStandard: intPtr(1)},
		},
		FullSnapshot: true,
	}

	t.Run("full_snapshot=true：先删该供应商全部标签再批量写入", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-s1/user.supplier.changed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleSupplierChanged(t.Context(), tx, ev)
		require.NoError(t, err)
		require.Len(t, ms.upsertSupplierCalls, 1)
		require.Equal(t, "甲厂", ms.upsertSupplierCalls[0].Name)
		require.Equal(t, []string{"u1"}, ms.deleteAllCalls, "替换先删该供应商旧标签")
		require.Len(t, ms.upsertTagsCalls, 1, "快照标签一次批量写入")
		require.Len(t, ms.upsertTagsCalls[0], 2)
		require.Equal(t, 2, ms.upsertTagsCalls[0][0].QualityStandard)
		require.Empty(t, ms.upsertTagCalls, "不得走单行 upsert 路径")
	})

	t.Run("full_snapshot=true 且 tags=[]：仍必须执行删除", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-s2/user.supplier.changed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		empty := ev
		empty.EventID = "evt-s2"
		empty.Tags = &[]model.SnapshotTag{}
		err := svc.HandleSupplierChanged(t.Context(), tx, empty)
		require.NoError(t, err)
		require.Equal(t, []string{"u1"}, ms.deleteAllCalls, "tags=[] 也必须执行删除")
		require.Empty(t, ms.upsertTagCalls)
		require.Empty(t, ms.upsertTagsCalls, "tags=[] 不写行")
	})

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "tags 缺失", raw: `{"event_id":"evt-s-missing","supplier_id":"u1","name":"甲厂","status":"active","full_snapshot":true}`},
		{name: "tags 为 null", raw: `{"event_id":"evt-s-null","supplier_id":"u1","name":"甲厂","status":"active","full_snapshot":true,"tags":null}`},
	} {
		t.Run("full_snapshot=true 且 "+tc.name+" → 非法且不清空", func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			var bad model.SupplierChangedEvent
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &bad))
			ms := &mockStore{}
			svc, _, tx := newTestService(t, ms, &fakeClaimer{}, testNow)

			err := svc.HandleSupplierChanged(t.Context(), tx, bad)
			require.Error(t, err)
			require.Empty(t, ms.upsertSupplierCalls)
			require.Empty(t, ms.deleteAllCalls)
		})
	}

	t.Run("full_snapshot=false：不改标签副本", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-s3/user.supplier.changed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		incr := ev
		incr.EventID = "evt-s3"
		incr.FullSnapshot = false
		err := svc.HandleSupplierChanged(t.Context(), tx, incr)
		require.NoError(t, err)
		require.Len(t, ms.upsertSupplierCalls, 1, "主数据仍 upsert")
		require.Empty(t, ms.deleteAllCalls)
		require.Empty(t, ms.upsertTagCalls)
		require.Empty(t, ms.upsertTagsCalls)
	})

	t.Run("快照标签缺 quality_standard → 非法事件", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-s4/user.supplier.changed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		bad := ev
		bad.EventID = "evt-s4"
		bad.Tags = &[]model.SnapshotTag{{Category: model.MaterialPorcelain}}
		err := svc.HandleSupplierChanged(t.Context(), tx, bad)
		require.Error(t, err)
	})

	t.Run("快照标签 category 非五值 → 非法事件且不落副本", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-s5/user.supplier.changed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		bad := ev
		bad.EventID = "evt-s5"
		bad.Tags = &[]model.SnapshotTag{{Category: "cups", QualityStandard: intPtr(2)}}
		err := svc.HandleSupplierChanged(t.Context(), tx, bad)
		require.Error(t, err)
		require.Empty(t, ms.upsertSupplierCalls)
		require.Empty(t, ms.upsertTagCalls)
		require.Empty(t, ms.upsertTagsCalls)
	})

	t.Run("重放（claim=false）→ 空操作", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-s1/user.supplier.changed": false}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleSupplierChanged(t.Context(), tx, ev)
		require.NoError(t, err)
		require.Empty(t, ms.upsertSupplierCalls)
		require.Empty(t, ms.deleteAllCalls)
		require.Empty(t, ms.upsertTagCalls)
		require.Empty(t, ms.upsertTagsCalls)
		require.Empty(t, ms.deleteTagCalls)
	})
}

// TestHandleSupplierTagChanged — S5 单行增量：quality 非 NULL 单行 upsert；NULL 单行删除。
func TestHandleSupplierTagChanged(t *testing.T) {
	t.Run("非 NULL → 单行 upsert", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-t1/user.supplier_tag.changed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleSupplierTagChanged(t.Context(), tx, model.SupplierTagChangedEvent{
			EventID: "evt-t1", SupplierID: "u1", Category: model.MaterialPorcelain, QualityStandard: intPtr(3),
		})
		require.NoError(t, err)
		require.Len(t, ms.upsertTagCalls, 1)
		require.Equal(t, 3, ms.upsertTagCalls[0].QualityStandard)
		require.Empty(t, ms.deleteTagCalls)
	})

	t.Run("NULL → 单行删除（其余行不动）", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-t2/user.supplier_tag.changed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleSupplierTagChanged(t.Context(), tx, model.SupplierTagChangedEvent{
			EventID: "evt-t2", SupplierID: "u1", Category: model.MaterialPorcelain, QualityStandard: nil,
		})
		require.NoError(t, err)
		require.Empty(t, ms.upsertTagCalls)
		require.Equal(t, [][2]string{{"u1", model.MaterialPorcelain}}, ms.deleteTagCalls)
	})

	for _, tc := range []struct {
		name     string
		category string
		quality  int
	}{
		{name: "category 非五值", category: "cups", quality: 2},
		{name: "quality 越界", category: model.MaterialPorcelain, quality: 6},
	} {
		t.Run(tc.name+" → 非法事件且不落副本", func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			ms := &mockStore{}
			svc, _, tx := newTestService(t, ms, &fakeClaimer{}, testNow)
			err := svc.HandleSupplierTagChanged(t.Context(), tx, model.SupplierTagChangedEvent{
				EventID: "evt-invalid", SupplierID: "u1", Category: tc.category, QualityStandard: intPtr(tc.quality),
			})
			require.Error(t, err)
			require.Empty(t, ms.upsertTagCalls)
			require.Empty(t, ms.deleteTagCalls)
		})
	}
}

// TestGetSourcingStats — S20 service 层口径：逆序区间全零 + 空分布 + WARN；top_n 截断；
// 分布为当前 active 快照不受窗影响（store 独立查询）。
func TestGetSourcingStats(t *testing.T) {
	t.Run("逆序区间 → 全零标量 + 空分布 + WARN", func(t *testing.T) {
		recorded := testutil.ObserverLogger(t)
		ms := &mockStore{dashStats: model.DashboardStats{TotalAuctions: 5}, dist: []model.CategoryCount{{Category: model.MaterialPorcelain, Count: 2}}}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		start := testNow.Add(time.Hour)
		end := testNow
		stats, err := svc.GetSourcingStats(t.Context(), model.StatsFilter{Start: &start, End: &end})
		require.NoError(t, err)
		require.Zero(t, stats.TotalAuctions, "逆序区间必须全零")
		require.Empty(t, stats.SupplierDistribution, "逆序区间分布必须为空数组")
		require.NotZero(t, recorded.FilterMessageSnippet("inverted").Len(), "逆序区间必须 WARN")
	})

	t.Run("top_n 截断（0=不限）", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			dashStats: model.DashboardStats{TotalAuctions: 1, ActiveAuctions: 1},
			dist: []model.CategoryCount{
				{Category: model.MaterialPorcelain, Count: 3},
				{Category: model.MaterialGlass, Count: 2},
				{Category: model.MaterialStoneware, Count: 1},
			},
		}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		stats, err := svc.GetSourcingStats(t.Context(), model.StatsFilter{TopN: 2})
		require.NoError(t, err)
		require.Len(t, stats.SupplierDistribution, 2, "按 store 稳定排序后限 top_n")
		require.Equal(t, model.MaterialPorcelain, stats.SupplierDistribution[0].Category)

		stats, err = svc.GetSourcingStats(t.Context(), model.StatsFilter{TopN: 0})
		require.NoError(t, err)
		require.Len(t, stats.SupplierDistribution, 3, "0 = 不限")
	})
}

// TestGetSupplierBidStats_OrphanWarn — 孤儿报价 WARN 跳过（S21 / §9.4）。
func TestGetSupplierBidStats_OrphanWarn(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	ms := &mockStore{
		bidStats:  []model.SupplierBidStats{{SupplierID: "u1", SupplierName: "甲厂"}},
		orphanCnt: 2,
	}
	svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

	page, err := svc.GetSupplierBidStats(t.Context(), model.SupplierStatsQuery{})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.NotZero(t, recorded.FilterMessageSnippet("orphan").Len(), "孤儿报价必须 WARN 跳过")
}

// TestListSourcing_StatusValidation — 列表 status 仅接受 S14 四态，未知值返回 400。
func TestListSourcing_StatusValidation(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	svc, _, _ := newTestService(t, &mockStore{}, &fakeClaimer{}, testNow)

	_, err := svc.ListSourcing(t.Context(), model.Actor{UserID: "a1", Role: "admin"}, model.SourcingListQuery{
		Statuses: []string{"NOT_A_STATUS"},
	})
	require.True(t, errors.Is(err, apperr.ErrInvalidParam), "实际: %v", err)

	_, err = svc.ListSourcing(t.Context(), model.Actor{UserID: "a1", Role: "admin"}, model.SourcingListQuery{
		Statuses: []string{model.StatusOpen, model.StatusCancelled},
	})
	require.NoError(t, err)
}

// TestListDeadLetters_TopicFill — 发布侧 topic 用注入的 SourcingTopic 回填（不得为空或硬编码）；
// 消费侧保留行值（OR20 ④）。
func TestListDeadLetters_TopicFill(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	ms := &mockStore{
		deadLetters: []model.DeadLetterItem{
			{ID: "d1", Source: model.SourcePublish, EventType: "SourcingPublished"},
			{ID: "d2", Source: model.SourceConsume, EventType: "order.confirmed", Topic: "order-events"},
		},
		deadTotal: 2,
	}
	svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)
	svc.sourcingTopic = "kafka-topic-sourcing-injected"

	page, err := svc.ListDeadLetters(t.Context(), 1, 20)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	require.Equal(t, "kafka-topic-sourcing-injected", page.Items[0].Topic, "发布侧 topic = 注入值")
	require.Equal(t, "order-events", page.Items[1].Topic, "消费侧保留行值")
	require.Equal(t, "", page.Items[0].ConsumerGroup, "发布侧 consumer_group 空串")
}

// TestGetSourcingDetail_Roles — SUP 视角：非受邀且非中标者 403；受邀返回 OwnBid（无报价 nil）。
func TestGetSourcingDetail_Roles(t *testing.T) {
	t.Run("SUP 未受邀且非中标者 → 403", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			invited:        false,
			lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1")},
		}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.GetSourcingDetail(t.Context(), model.Actor{UserID: "u1", Role: "supplier"}, "s1")
		require.True(t, errors.Is(err, apperr.ErrForbidden), "实际: %v", err)
	})

	t.Run("SUP 受邀 → OwnBid 透传", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			invited:        true,
			lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1")},
			existingBid:    &model.Bid{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10},
		}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		detail, err := svc.GetSourcingDetail(t.Context(), model.Actor{UserID: "u1", Role: "supplier"}, "s1")
		require.NoError(t, err)
		require.NotNil(t, detail.OwnBid)
		require.Empty(t, detail.Bids, "SUP 视角不得携带他人报价")
	})
}
