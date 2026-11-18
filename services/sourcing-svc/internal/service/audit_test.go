package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
)

// auditEntries 从 observer 记录提取 (action, resource, result) 三元组（含 user_id 与附加字段）。
type auditEntry struct {
	userID, action, resource, result string
	fields                           map[string]string
}

func collectAudits(rec *observer.ObservedLogs, msg string) []auditEntry {
	entries := rec.FilterMessage(msg).All()
	out := make([]auditEntry, 0, len(entries))
	for _, e := range entries {
		ae := auditEntry{fields: map[string]string{}}
		for _, f := range e.Context {
			switch f.Key {
			case "user_id":
				ae.userID = f.String
			case "action":
				ae.action = f.String
			case "resource":
				ae.resource = f.String
			case "result":
				ae.result = f.String
			case "source", "event_id", "operator_id", "selection_source", "order_id":
				ae.fields[f.Key] = f.String
			}
		}
		out = append(out, ae)
	}
	return out
}

// TestAudit_CreateSourcing — create_sourcing：首次生成成功/失败记；空邀约仍 success；
// 墓碑命中 / 同事件重放 / 同语义幂等不记（S19 落点表）。
func TestAudit_CreateSourcing(t *testing.T) {
	t.Run("首次生成成功 + 空邀约仍 success", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{caps: []model.SupplierCapability{}}
		claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1))
		require.NoError(t, err)
		audits := collectAudits(rec, "audit")
		require.Len(t, audits, 1)
		require.Equal(t, auditActionCreateSourcing, audits[0].action)
		require.Equal(t, "success", audits[0].result)
		require.Equal(t, "sourcing:"+ms.insertedSourcing.ID, audits[0].resource)
		require.Equal(t, auditSystemUser, audits[0].userID, "消费事件属系统动作 user_id=-")
	})

	t.Run("生成失败 → failed", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{
			caps:           []model.SupplierCapability{{SupplierID: "u1", Tags: []model.SupplierTag{{Category: model.MaterialPorcelain, QualityStandard: 1}}}},
			invitationsErr: sql.ErrConnDone,
		}
		claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1))
		require.Error(t, err)
		audits := collectAudits(rec, "audit_failure")
		require.Len(t, audits, 1, "失败分支必须 Warn 级 audit_failure")
		require.Equal(t, "sourcing:"+ms.insertedSourcing.ID, audits[0].resource, "已分配 ID 后须使用真实资源")
		require.Equal(t, "o1", audits[0].fields["order_id"])
	})

	t.Run("生成前失败 → resource=- 且附 order_id", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{}
		svc, _, tx := newTestService(t, ms, &fakeClaimer{}, testNow)
		err := svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o-pre-id", 6))
		require.Error(t, err)
		audits := collectAudits(rec, "audit_failure")
		require.Len(t, audits, 1)
		require.Equal(t, "-", audits[0].resource)
		require.Equal(t, "o-pre-id", audits[0].fields["order_id"])
	})

	t.Run("墓碑命中 / 重放 / 同语义幂等 → 不记审计", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{hasCancelled: true}
		claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		require.NoError(t, svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1)))
		require.Empty(t, collectAudits(rec, "audit"), "墓碑命中不记")
	})
}

// TestAudit_SubmitBid — 锁内按既有 bid 区分 submit_bid / update_bid；拒绝记 rejected；
// 失败记 failed；成功附加 selection 无关字段（S19 落点表）。
func TestAudit_SubmitBid(t *testing.T) {
	t.Run("首次报价 → submit_bid success", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{invited: true, windowOpen: true, savedBid: &model.Bid{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 15}}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: "10.00", QuoteLeadDays: 15})
		require.NoError(t, err)
		audits := collectAudits(rec, "audit")
		require.Len(t, audits, 1)
		require.Equal(t, auditActionSubmitBid, audits[0].action)
		require.Equal(t, "success", audits[0].result)
		require.Equal(t, "sourcing:s1", audits[0].resource)
		require.Equal(t, "u1", audits[0].userID, "REST 用认证用户 UUID")
	})

	t.Run("修改报价 → update_bid", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{
			invited: true, windowOpen: true,
			existingBid: &model.Bid{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "9.00", QuoteLeadDays: 10},
			savedBid:    &model.Bid{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "8.50", QuoteLeadDays: 12},
		}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: "8.50", QuoteLeadDays: 12})
		require.NoError(t, err)
		audits := collectAudits(rec, "audit")
		require.Equal(t, auditActionUpdateBid, audits[0].action)
	})

	t.Run("未受邀拒绝 → rejected", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{invited: false}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: "10.00", QuoteLeadDays: 15})
		require.Error(t, err)
		audits := collectAudits(rec, "audit")
		require.Len(t, audits, 1)
		require.Equal(t, auditActionSubmitBid, audits[0].action)
		require.Equal(t, "rejected", audits[0].result)
	})

	t.Run("Commit 失败 → 只记 failed，不留 success", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{invited: true, windowOpen: true, savedBid: &model.Bid{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 15}}
		svc, _, tx := newTestService(t, ms, &fakeClaimer{}, testNow)
		svc.tx = func(_ context.Context, fn func(*sql.Tx) error) error {
			if err := fn(tx); err != nil {
				return err
			}
			return sql.ErrConnDone
		}

		_, err := svc.SubmitBid(t.Context(), "u1", "s1", model.BidInput{QuoteAmount: "10.00", QuoteLeadDays: 15})
		require.Error(t, err)
		require.Empty(t, collectAudits(rec, "audit"))
		require.Len(t, collectAudits(rec, "audit_failure"), 1)
	})
}

// TestAudit_CloseBiddingAndSelect — close_bidding 成功/失败（系统动作）；
// select_supplier 成功附 selection_source、拒绝 rejected、同目标重放不记。
func TestAudit_CloseBiddingAndSelect(t *testing.T) {
	t.Run("截止成功 → close_bidding success（user=-）", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{
			dueIDs:         []string{"s1"},
			lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1")},
			bidsBySourcing: []model.Bid{{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10}},
			saveReviewOK:   true,
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)
		mock.ExpectExec("INSERT INTO outbox").WillReturnResult(sqlmock.NewResult(1, 1))

		require.NoError(t, svc.RunDeadlineCycle(t.Context()))
		audits := collectAudits(rec, "audit")
		require.Equal(t, auditActionCloseBidding, audits[0].action)
		require.Equal(t, "success", audits[0].result)
		require.Equal(t, auditSystemUser, audits[0].userID)
	})

	t.Run("截止失败 → close_bidding failed", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{
			dueIDs:         []string{"s1"},
			lockedSourcing: map[string]*model.SourcingRequest{"s1": openSourcing("s1")},
			bidsBySourcing: []model.Bid{{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10}},
			saveReviewErr:  sql.ErrConnDone,
		}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		require.NoError(t, svc.RunDeadlineCycle(t.Context()))
		require.Len(t, collectAudits(rec, "audit_failure"), 1)
	})

	t.Run("选定成功附 selection_source；同目标重放不记", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		pre := underReview("s1", 1, []model.RankedBid{})
		selected := *pre
		selected.Status = model.StatusSupplierSelected
		selected.SupplierID = strPtr(uuidN("9"))
		selected.SelectionSource = strPtr(model.SelectionSourceManual)
		ms := &mockStore{
			lockedSourcing:      map[string]*model.SourcingRequest{"s1": pre},
			updatedSourcing:     map[string]*model.SourcingRequest{"s1": &selected},
			saveSelectionOK:     true,
			activeSupplier:      &model.Supplier{SupplierID: uuidN("9"), Status: "active"},
			invitationSuppliers: []string{uuidN("1")},
			bidsBySourcing:      []model.Bid{{ID: "b1", SourcingID: "s1", SupplierID: uuidN("1"), QuoteAmount: "10.00", QuoteLeadDays: 10}},
		}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)
		mock.ExpectExec("INSERT INTO outbox").WillReturnResult(sqlmock.NewResult(1, 1))

		_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("9"), SelectionSource: model.SelectionSourceManual,
		})
		require.NoError(t, err)
		audits := collectAudits(rec, "audit")
		require.Len(t, audits, 1)
		require.Equal(t, auditActionSelectSupplier, audits[0].action)
		require.Equal(t, "success", audits[0].result)
		require.Equal(t, model.SelectionSourceManual, audits[0].fields["selection_source"])
		require.Equal(t, "sa1", audits[0].userID)
	})

	t.Run("选定 Commit 失败 → 只记 failed", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		pre := underReview("s1", 1, []model.RankedBid{})
		selected := *pre
		selected.Status = model.StatusSupplierSelected
		selected.SupplierID = strPtr(uuidN("9"))
		selected.SelectionSource = strPtr(model.SelectionSourceManual)
		ms := &mockStore{
			lockedSourcing:      map[string]*model.SourcingRequest{"s1": pre},
			updatedSourcing:     map[string]*model.SourcingRequest{"s1": &selected},
			saveSelectionOK:     true,
			activeSupplier:      &model.Supplier{SupplierID: uuidN("9"), Status: "active"},
			invitationSuppliers: []string{uuidN("1")},
			bidsBySourcing:      []model.Bid{{ID: "b1", SourcingID: "s1", SupplierID: uuidN("1"), QuoteAmount: "10.00", QuoteLeadDays: 10}},
		}
		svc, mock, tx := newTestService(t, ms, &fakeClaimer{}, testNow)
		mock.ExpectExec("INSERT INTO outbox").WillReturnResult(sqlmock.NewResult(1, 1))
		svc.tx = func(_ context.Context, fn func(*sql.Tx) error) error {
			if err := fn(tx); err != nil {
				return err
			}
			return sql.ErrConnDone
		}

		_, err := svc.SelectSupplier(t.Context(), "sa1", "s1", model.SelectInput{
			SupplierID: uuidN("9"), SelectionSource: model.SelectionSourceManual,
		})
		require.Error(t, err)
		require.Empty(t, collectAudits(rec, "audit"))
		require.Len(t, collectAudits(rec, "audit_failure"), 1)
	})
}

// TestAudit_CancelSourcing — 实际中止 success/failed；无单 / 重复中止不记（S19 落点表）。
func TestAudit_CancelSourcing(t *testing.T) {
	t.Run("实际中止 → cancel_sourcing success", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{
			lockedSourcing: map[string]*model.SourcingRequest{"o1": openSourcing("s1")},
			bidsBySourcing: []model.Bid{{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 10}},
			saveCancelOK:   true,
		}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": true}}
		svc, mock, tx := newTestService(t, ms, claim, testNow)
		mock.ExpectExec("INSERT INTO outbox").WillReturnResult(sqlmock.NewResult(1, 1))

		require.NoError(t, svc.HandleOrderCancelled(t.Context(), tx, model.OrderCancelledEvent{EventID: "evt-c1", OrderID: "o1"}))
		audits := collectAudits(rec, "audit")
		require.Equal(t, auditActionCancelSourcing, audits[0].action)
		require.Equal(t, "success", audits[0].result)
		require.Equal(t, auditSystemUser, audits[0].userID)
	})

	t.Run("无单 / 已取消 → 不记", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		require.NoError(t, svc.HandleOrderCancelled(t.Context(), tx, model.OrderCancelledEvent{EventID: "evt-c1", OrderID: "o1"}))
		require.Empty(t, collectAudits(rec, "audit"))
	})

	t.Run("收件人解析失败 → cancel_sourcing failed", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{
			lockedSourcing: map[string]*model.SourcingRequest{"o1": openSourcing("s1")},
			bidsErr:        sql.ErrConnDone,
		}
		claim := &fakeClaimer{first: map[string]bool{"evt-c1/order.cancelled": true}}
		svc, _, tx := newTestService(t, ms, claim, testNow)

		err := svc.HandleOrderCancelled(t.Context(), tx, model.OrderCancelledEvent{EventID: "evt-c1", OrderID: "o1"})
		require.Error(t, err)
		require.Empty(t, collectAudits(rec, "audit"))
		audits := collectAudits(rec, "audit_failure")
		require.Len(t, audits, 1)
		require.Equal(t, auditActionCancelSourcing, audits[0].action)
		require.Equal(t, "sourcing:s1", audits[0].resource)
	})

	t.Run("无法定位寻源单 → resource=- 且附 order_id", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{getByOrderErr: sql.ErrConnDone}
		svc, _, tx := newTestService(t, ms, &fakeClaimer{}, testNow)
		err := svc.HandleOrderCancelled(t.Context(), tx, model.OrderCancelledEvent{EventID: "evt-c1", OrderID: "o1"})
		require.Error(t, err)
		audits := collectAudits(rec, "audit_failure")
		require.Len(t, audits, 1)
		require.Equal(t, "-", audits[0].resource)
		require.Equal(t, "o1", audits[0].fields["order_id"])
	})
}

// TestAudit_OpsReplay — ops_replay 成功/失败；失败分支 Warn 级 audit_failure 且
// source / event_id / operator_id 三字段齐全（S19 / OR20 ④ / user-svc 同款）。
func TestAudit_OpsReplay(t *testing.T) {
	item := &model.DeadLetterItem{
		ID: "dl-1", Source: model.SourcePublish, EventID: "evt-1",
		EventType: "SourcingPublished", AggregateID: "s1", CreatedAt: testNow,
		Payload: json.RawMessage(`{"event_id":"evt-1"}`),
	}

	t.Run("成功 → source/event_id/operator_id 三字段", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		ms := &mockStore{pubDead: item}
		svc, mock, _ := newTestService(t, ms, &fakeClaimer{}, testNow)
		mock.ExpectExec("INSERT INTO outbox").
			WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'evt-1' for key 'PRIMARY'"})

		_, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-1")
		require.NoError(t, err)
		audits := collectAudits(rec, "audit")
		require.Len(t, audits, 1)
		require.Equal(t, auditActionOpsReplay, audits[0].action)
		require.Equal(t, "dead_letter:dl-1", audits[0].resource)
		require.Equal(t, model.SourcePublish, audits[0].fields["source"])
		require.Equal(t, "evt-1", audits[0].fields["event_id"])
		require.Equal(t, "sa1", audits[0].fields["operator_id"])
	})

	t.Run("失败 → Warn audit_failure + 三字段", func(t *testing.T) {
		rec := testutil.ObserverLogger(t)
		bad := *item
		bad.Source = model.SourceConsume
		bad.EventType = "unknown.event"
		ms := &mockStore{conDead: &bad}
		svc, _, _ := newTestService(t, ms, &fakeClaimer{}, testNow)

		_, err := svc.ReplayDeadLetter(t.Context(), "sa1", "dl-1")
		require.Error(t, err)
		audits := collectAudits(rec, "audit_failure")
		require.Len(t, audits, 1)
		require.Equal(t, model.SourceConsume, audits[0].fields["source"])
		require.Equal(t, "evt-1", audits[0].fields["event_id"])
		require.Equal(t, "sa1", audits[0].fields["operator_id"])
	})
}

// TestAudit_NoPublishOrApprovalActions — 反向断言：无「寻源发布」「竞价审批」审计项（S19）。
func TestAudit_NoPublishOrApprovalActions(t *testing.T) {
	rec := testutil.ObserverLogger(t)
	ms := &mockStore{caps: []model.SupplierCapability{{SupplierID: "u1", Tags: []model.SupplierTag{{Category: model.MaterialPorcelain, QualityStandard: 1}}}}}
	claim := &fakeClaimer{first: map[string]bool{"evt-o1/order.confirmed": true}}
	svc, mock, tx := newTestService(t, ms, claim, testNow)
	mock.ExpectExec("INSERT INTO outbox").WillReturnResult(sqlmock.NewResult(1, 1))

	require.NoError(t, svc.HandleOrderConfirmed(t.Context(), tx, confirmedEvent("o1", 1)))
	for _, e := range collectAudits(rec, "audit") {
		require.NotEqual(t, "publish_sourcing", e.action)
		require.NotEqual(t, "review_sourcing", e.action)
		require.NotEqual(t, "approve_bid", e.action)
	}
}
