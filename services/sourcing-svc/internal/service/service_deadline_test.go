package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

func openSourcing(id string) *model.SourcingRequest {
	return &model.SourcingRequest{
		ID: id, OrderID: "o-" + id, Status: model.StatusOpen,
		Deadline: testNow.Add(-time.Minute), SalesID: strPtr("sales-1"),
		Categories:      []string{model.MaterialPorcelain},
		Items:           []model.SourcingItem{{ProductName: "杯子", Spec: "350ml", Qty: 100}},
		QualityStandard: 1, CreatedAt: testNow, UpdatedAt: testNow,
	}
}

// TestRunDeadlineCycle_ReminderCAS — #8 完整条件 CAS：#8 标记 affected=0 不写事件；
// affected=1 才写 Outbox，接收人 = 邀约快照 − 已报价供应商（S7 权威口径）。
func TestRunDeadlineCycle_ReminderCAS(t *testing.T) {
	candidate := *openSourcing("s1")

	t.Run("CAS 未命中（affected=0）→ 不写 #8", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{reminderCandidates: []model.SourcingRequest{candidate}, markNotified: false}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		err := svc.RunDeadlineCycle(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{"s1"}, ms.markCalls)
		require.NoError(t, mock.ExpectationsWereMet(), "affected=0 不得写 #8")
	})

	t.Run("CAS 命中（affected=1）→ #8 接收人 = 邀约 − 已报价", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			reminderCandidates:  []model.SourcingRequest{candidate},
			markNotified:        true,
			invitationSuppliers: []string{"u1", "u2", "u3"},
			bidsBySourcing: []model.Bid{
				{ID: "b1", SourcingID: "s1", SupplierID: "u2", QuoteAmount: "10.00", QuoteLeadDays: 10},
			},
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), "s1", "SourcingQuoteDeadline", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := svc.RunDeadlineCycle(t.Context())
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet(), "#8 Outbox 必须与标记同事务落库")
		// 接收人断言经 payload 验证：邀约 {u1,u2,u3} − 已报价 {u2} = {u1,u3}——
		// 由 EventTypeMap 序列化测试（组件⑤）与集成（组件⑧）复核 payload 内容。
	})
}

// TestRunDeadlineCycle_ReviewBranches — 两种报价数量分支（S9 / S13）：
// <3 不排序（top3=[]、review Outbox 照发）；≥3 计算 Top 3；截止事务与 review Outbox 同事务。
func TestRunDeadlineCycle_ReviewBranches(t *testing.T) {
	base := testNow.Add(-time.Hour)
	recent := base.Add(10 * time.Minute)

	t.Run("<3 有效报价 → top3 空数组、仍写 review 事件", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			dueIDs:         []string{"s1"},
			lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1")},
			bidsBySourcing: []model.Bid{
				{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10, CreatedAt: base},
				{ID: "b2", SourcingID: "s1", SupplierID: "u2", QuoteAmount: "0.00", QuoteLeadDays: 5, CreatedAt: base}, // 无效报价
			},
			saveReviewOK: true,
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), "s1", "SourcingReviewStarted", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := svc.RunDeadlineCycle(t.Context())
		require.NoError(t, err)
		require.Len(t, ms.reviewCalls, 1)
		require.Equal(t, 1, ms.reviewCalls[0].count, "quote_count 只计有效报价")
		require.NotNil(t, ms.reviewCalls[0].top3, "top3 必须为非 nil 空数组（序列化为 []）")
		require.Empty(t, ms.reviewCalls[0].top3)
		require.NoError(t, mock.ExpectationsWereMet(), "review Outbox 必须与截止同事务")
	})

	t.Run("0 有效报价 → quote_count=0、top3=[]、仍写 review 事件", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			dueIDs:         []string{"s-zero"},
			lockedSourcing: map[string]*model.SourcingRequest{"s-zero": openSourcing("s-zero")},
			bidsBySourcing: []model.Bid{},
			saveReviewOK:   true,
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), "s-zero", "SourcingReviewStarted", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		require.NoError(t, svc.RunDeadlineCycle(t.Context()))
		require.Len(t, ms.reviewCalls, 1)
		require.Zero(t, ms.reviewCalls[0].count)
		require.NotNil(t, ms.reviewCalls[0].top3)
		require.Empty(t, ms.reviewCalls[0].top3)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("≥3 有效报价 → 排序取 Top 3", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			dueIDs:         []string{"s1"},
			lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1")},
			bidsBySourcing: []model.Bid{
				{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "100.00", QuoteLeadDays: 30, CreatedAt: base},
				{ID: "b2", SourcingID: "s1", SupplierID: "u2", QuoteAmount: "50.00", QuoteLeadDays: 15, CreatedAt: recent},
				{ID: "b3", SourcingID: "s1", SupplierID: "u3", QuoteAmount: "200.00", QuoteLeadDays: 60, CreatedAt: base},
			},
			saveReviewOK: true,
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), "s1", "SourcingReviewStarted", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := svc.RunDeadlineCycle(t.Context())
		require.NoError(t, err)
		require.Len(t, ms.reviewCalls, 1)
		require.Equal(t, 3, ms.reviewCalls[0].count)
		require.Len(t, ms.reviewCalls[0].top3, 3)
		require.Equal(t, "u2", ms.reviewCalls[0].top3[0].SupplierID)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestRunDeadlineCycle_PaginatesAndStopsOnCancel(t *testing.T) {
	t.Run("同一截止时间的 101 条提醒全部跨页处理", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		candidates := make([]model.SourcingRequest, 0, deadlineScanBatchSize+1)
		for i := 0; i < deadlineScanBatchSize+1; i++ {
			candidate := openSourcing(fmt.Sprintf("s-%03d", i))
			candidate.Deadline = testNow.Add(time.Hour)
			candidates = append(candidates, *candidate)
		}
		ms := &mockStore{reminderCandidates: candidates, markNotified: false}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)
		require.NoError(t, svc.RunDeadlineCycle(t.Context()))
		require.Len(t, ms.markCalls, deadlineScanBatchSize+1)
		require.Equal(t, "s-100", ms.markCalls[deadlineScanBatchSize])
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("入口已取消则不扫描不处理", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{reminderCandidates: []model.SourcingRequest{*openSourcing("s-cancel")}, dueIDs: []string{"s-cancel"}}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, svc.RunDeadlineCycle(ctx), context.Canceled)
		require.Zero(t, ms.listDueCalls)
		require.Empty(t, ms.markCalls)
	})
}

// TestRunDeadlineCycle_Failures — 排序事务失败：整体报错、不写事件、计 sourcing_ranking_failed_total；
// 幂等命中（CAS affected=0）不计失败；单条失败不阻塞其他寻源单。
func TestRunDeadlineCycle_Failures(t *testing.T) {
	t.Run("截止事务失败 → 计指标、不写事件", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			dueIDs:         []string{"s1"},
			lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1")},
			bidsBySourcing: []model.Bid{
				{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10},
			},
			saveReviewErrByID: map[string]error{"s1": errors.New("db write failed")},
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		err := svc.RunDeadlineCycle(t.Context())
		require.NoError(t, err, "单条失败不阻塞循环")
		require.NoError(t, mock.ExpectationsWereMet(), "失败不得写 review 事件")
		require.Equal(t, 1.0, promtest.ToFloat64(svc.metrics.RankingFailed), "排序事务失败且保持 OPEN 必须计指标")
	})

	t.Run("幂等命中（CAS affected=0）不计失败", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			dueIDs:         []string{"s1"},
			lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1")},
			bidsBySourcing: []model.Bid{
				{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10},
			},
			saveReviewOK: false, // 竞争落败 / 已处理：幂等跳过
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		err := svc.RunDeadlineCycle(t.Context())
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
		require.Equal(t, 0.0, promtest.ToFloat64(svc.metrics.RankingFailed), "幂等命中不计失败")
	})

	t.Run("单条失败不阻塞其他寻源单", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		ms := &mockStore{
			dueIDs:         []string{"s1", "s2"},
			lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1"), "s2": openSourcing("s2")},
			bidsBySourcing: []model.Bid{
				{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10},
			},
			saveReviewErrByID: map[string]error{"s1": errors.New("db write failed")},
			saveReviewOK:      true,
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)
		mock.ExpectExec("INSERT INTO outbox").
			WithArgs(sqlmock.AnyArg(), "s2", "SourcingReviewStarted", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))

		err := svc.RunDeadlineCycle(t.Context())
		require.NoError(t, err)
		require.Len(t, ms.reviewCalls, 2, "两条都进入截止事务")
		require.Equal(t, 1.0, promtest.ToFloat64(svc.metrics.RankingFailed))
		require.NoError(t, mock.ExpectationsWereMet(), "s2 的事件照常落库")
	})

	t.Run("先 #8 提醒后截止（同轮顺序）", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		candidate := *openSourcing("s9")
		ms := &mockStore{
			reminderCandidates: []model.SourcingRequest{candidate},
			markNotified:       false, // CAS 未命中 → 无事件
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		err := svc.RunDeadlineCycle(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{"mark:s9"}, ms.callOrder[:1], "提醒先于截止")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
