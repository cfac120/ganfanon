package order

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/outbox"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestListOrders_CustomerIDOwnership — OR11 / AD52：sales 传 customer_id 经
// GetUser 比对绑定（非本人 403 / 不存在 404 / 本人无订单空页）；admin/SA 零目录调用。
func TestListOrders_CustomerIDOwnership(t *testing.T) {
	t.Run("sales 非本人客户 → 403", func(t *testing.T) {
		d, fs, fu, _, _, _, _, _, _ := testDeps(t)
		fs.listOrders = func(_ context.Context, _ model.OrderListFilter) ([]model.Order, int64, error) {
			return nil, 0, nil
		}
		fu.resp["c1"] = &userv1.GetUserResponse{User: &userv1.User{UserId: "c1", SalesId: "other-sales"}}
		_, _, err := NewOrderService(d).ListOrders(context.Background(), model.OrderListFilter{
			Actor: model.Actor{UserID: "s1", Role: "sales"}, CustomerID: "c1",
		})
		require.ErrorIs(t, err, apperr.ErrForbidden)
	})
	t.Run("sales 客户不存在 → 404", func(t *testing.T) {
		d, fs, fu, _, _, _, _, _, _ := testDeps(t)
		fs.listOrders = func(_ context.Context, _ model.OrderListFilter) ([]model.Order, int64, error) {
			return nil, 0, nil
		}
		fu.err["c1"] = apperr.ErrNotFound.WithMessage("not found")
		_, _, err := NewOrderService(d).ListOrders(context.Background(), model.OrderListFilter{
			Actor: model.Actor{UserID: "s1", Role: "sales"}, CustomerID: "c1",
		})
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
	t.Run("sales 本人客户无订单 → 空页", func(t *testing.T) {
		d, fs, fu, _, _, _, _, _, _ := testDeps(t)
		fs.listOrders = func(_ context.Context, _ model.OrderListFilter) ([]model.Order, int64, error) {
			return nil, 0, nil
		}
		fu.resp["c1"] = &userv1.GetUserResponse{User: &userv1.User{UserId: "c1", SalesId: "s1"}}
		items, total, err := NewOrderService(d).ListOrders(context.Background(), model.OrderListFilter{
			Actor: model.Actor{UserID: "s1", Role: "sales"}, CustomerID: "c1",
		})
		require.NoError(t, err)
		assert.Empty(t, items)
		assert.Zero(t, total)
	})
	t.Run("admin 零目录调用", func(t *testing.T) {
		d, fs, fu, _, _, _, _, _, _ := testDeps(t)
		fs.listOrders = func(_ context.Context, _ model.OrderListFilter) ([]model.Order, int64, error) {
			return nil, 0, nil
		}
		_, _, err := NewOrderService(d).ListOrders(context.Background(), model.OrderListFilter{
			Actor: model.Actor{UserID: "a1", Role: "admin"}, CustomerID: "c1",
		})
		require.NoError(t, err)
		assert.Empty(t, fu.calls, "admin/SA 不调 GetUser")
	})
}

// TestReplayDeadLetter — OR20④：发布侧以 original_id 重插 outbox（保留死信行）；
// 消费侧以原 event_id 重跑 handler；#16 url_expires_at 已过 → degraded；双表消歧。
func TestReplayDeadLetter(t *testing.T) {
	t.Run("发布侧重插 original_id", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		fs.getPubDL = func(_ context.Context, _ string) (*model.DeadLetterItem, error) {
			return &model.DeadLetterItem{ID: "d1", AggregateID: "o1", Source: "publish", EventID: "orig1",
				EventType: "OrderShipped", Payload: json.RawMessage(`{"event_id":"orig1","order_id":"o1"}`)}, nil
		}
		var reinserted []*outbox.OutboxRecord
		d.ReinsertOutbox = func(_ context.Context, _ *sql.Tx, r *outbox.OutboxRecord) error {
			reinserted = append(reinserted, r)
			return nil
		}
		res, err := NewOrderService(d).ReplayDeadLetter(context.Background(), "order-svc", "d1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.NoError(t, err)
		assert.True(t, res.Replayed)
		assert.Equal(t, "publish", res.Source)
		assert.False(t, res.Degraded)
		require.Len(t, reinserted, 1)
		assert.Equal(t, "orig1", reinserted[0].ID, "以原 original_id 重插")
		assert.Equal(t, "o1", reinserted[0].AggregateID)
	})
	t.Run("发布侧 #16 url_expires_at 已过 → degraded", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		expired := d.Clock.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		fs.getPubDL = func(_ context.Context, _ string) (*model.DeadLetterItem, error) {
			return &model.DeadLetterItem{ID: "d1", AggregateID: "o1", Source: "publish", EventID: "orig1",
				EventType: "OrderBlGenerated", Payload: json.RawMessage(`{"event_id":"orig1","order_id":"o1","url_expires_at":"` + expired + `"}`)}, nil
		}
		d.ReinsertOutbox = func(_ context.Context, _ *sql.Tx, _ *outbox.OutboxRecord) error { return nil }
		res, err := NewOrderService(d).ReplayDeadLetter(context.Background(), "order-svc", "d1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.NoError(t, err)
		assert.Equal(t, "publish", res.Source)
		assert.True(t, res.Degraded, "#16 发布侧重放 url_expires_at 已过 → degraded")
	})
	t.Run("消费侧原 event_id 重跑（非 #16 不降级）", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		fs.getPubDL = func(_ context.Context, _ string) (*model.DeadLetterItem, error) { return nil, nil }
		fs.getConsDL = func(_ context.Context, _ string) (*model.DeadLetterItem, error) {
			return &model.DeadLetterItem{ID: "d2", Source: "consume", EventID: "ev2", EventType: "payment.succeeded",
				Payload: json.RawMessage(`{"event_id":"ev2","order_id":"o1"}`)}, nil
		}
		var gotID, gotType string
		d.ReplayConsumeHandler = func(_ context.Context, eventType, eventID string, _ []byte) error {
			gotType, gotID = eventType, eventID
			return nil
		}
		res, err := NewOrderService(d).ReplayDeadLetter(context.Background(), "order-svc", "d2", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.NoError(t, err)
		assert.Equal(t, "consume", res.Source)
		assert.False(t, res.Degraded)
		assert.Equal(t, "ev2", gotID)
		assert.Equal(t, "payment.succeeded", gotType)
	})
	t.Run("双表均未命中 → 404", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		fs.getPubDL = func(_ context.Context, _ string) (*model.DeadLetterItem, error) { return nil, nil }
		fs.getConsDL = func(_ context.Context, _ string) (*model.DeadLetterItem, error) { return nil, nil }
		_, err := NewOrderService(d).ReplayDeadLetter(context.Background(), "order-svc", "nope", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
	t.Run("service 非 order-svc → 400", func(t *testing.T) {
		d, _, _, _, _, _, _, _, _ := testDeps(t)
		_, err := NewOrderService(d).ReplayDeadLetter(context.Background(), "payment-svc", "d1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
	})
}

// TestGetOrderStats_DirtyRegion — OR10：脏 region_id 行 WARN 跳过不致整响应失败。
func TestGetOrderStats_DirtyRegion(t *testing.T) {
	d, fs, _, _, _, _, _, _, _ := testDeps(t)
	fs.aggregateStats = func(_ context.Context, _ model.StatsFilter) (model.OrderStats, error) {
		return model.OrderStats{
			TotalOrders: 3, TotalRevenue: "300.00",
			ByRegion: []model.RegionStat{
				{RegionID: 1, OrderCount: 2, TotalAmount: "200.00"},
				{RegionID: 99, OrderCount: 1, TotalAmount: "100.00"},
			},
		}, nil
	}
	stats, err := NewOrderService(d).GetOrderStats(context.Background(), model.StatsFilter{})
	require.NoError(t, err)
	require.Len(t, stats.ByRegion, 1, "脏 region 跳过")
	assert.Equal(t, 1, stats.ByRegion[0].RegionID)
	assert.Equal(t, int64(3), stats.TotalOrders, "标量不受脏行影响")
}
