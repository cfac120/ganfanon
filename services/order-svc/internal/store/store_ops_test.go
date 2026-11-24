package store

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testStuckPendingBranch / testStuckShippedBranch 卡单两分支谓词（EV8 ①④ / OR20 ③：
// PENDING 起点 created_at 48h、SHIPPED 起点 shipped_at 30d）。
const testStuckPendingBranch = `SELECT id AS order_id, order_no, status, created_at, created_at AS stuck_since FROM orders WHERE status = 'PENDING' AND created_at < NOW(3) - INTERVAL 48 HOUR`
const testStuckShippedBranch = `SELECT id, order_no, status, created_at, shipped_at FROM orders WHERE status = 'SHIPPED' AND shipped_at < NOW(3) - INTERVAL 30 DAY`

func stuckRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"order_id", "order_no", "status", "created_at", "stuck_since"}).
		AddRow("o1", "ORD-20261118-1", "PENDING", queryTS.Add(-72*time.Hour), queryTS.Add(-72*time.Hour)).
		AddRow("o2", "ORD-20261001-2", "SHIPPED", queryTS.Add(-60*24*time.Hour), queryTS.Add(-31*24*time.Hour))
}

// TestStore_ListStuckOrders — worker 四档扫描（EV8）：PENDING 48h 起点 created_at
// （覆盖 prepared_at NULL/非 NULL 两类残留——谓词不含 prepared_at）、SOURCING
// 窗口+24h 起点 sourcing_at、SOURCING_REVIEW 24h 起点 sourcing_review_at、
// SHIPPED 30d 起点 shipped_at；stuck_since 按分支原样返回。
func TestStore_ListStuckOrders(t *testing.T) {
	s, mock, _ := newMockStore(t)
	q := testStuckPendingBranch +
		` UNION ALL SELECT id, order_no, status, created_at, sourcing_at FROM orders WHERE status = 'SOURCING' AND sourcing_at < NOW(3) - INTERVAL ? HOUR` +
		` UNION ALL SELECT id, order_no, status, created_at, sourcing_review_at FROM orders WHERE status = 'SOURCING_REVIEW' AND sourcing_review_at < NOW(3) - INTERVAL 24 HOUR` +
		` UNION ALL ` + testStuckShippedBranch +
		` ORDER BY stuck_since DESC, order_id ASC`
	mock.ExpectQuery(anchored(q)).WithArgs(96).WillReturnRows(stuckRows())
	items, err := s.ListStuckOrders(context.Background(), 72*time.Hour)
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, queryTS.Add(-72*time.Hour), items[0].StuckSince, "PENDING 分支 stuck_since=created_at")
	assert.Equal(t, queryTS.Add(-31*24*time.Hour), items[1].StuckSince, "SHIPPED 分支 stuck_since=shipped_at")
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestStore_ListStuckOrdersPaged — OR20 ③ 运维列表只含 PENDING / SHIPPED 两分支，
// 合并 stuck_since DESC, order_id ASC 稳定排序 + GC23 分页。
func TestStore_ListStuckOrdersPaged(t *testing.T) {
	s, mock, _ := newMockStore(t)
	q := testStuckPendingBranch + ` UNION ALL ` + testStuckShippedBranch + ` ORDER BY stuck_since DESC, order_id ASC LIMIT ? OFFSET ?`
	mock.ExpectQuery(anchored(q)).WithArgs(20, 0).WillReturnRows(stuckRows())
	mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM (` + testStuckPendingBranch + ` UNION ALL ` + testStuckShippedBranch + `) AS stuck`)).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(2))
	items, total, err := s.ListStuckOrdersPaged(context.Background(), 1, 20)
	require.NoError(t, err)
	assert.Equal(t, int64(2), total)
	require.Len(t, items, 2)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestStore_ListSagaOps — OR20 ①：JOIN orders 取 order_no，updated_at DESC, id ASC；
// 状态筛选可选（AD75）。
func TestStore_ListSagaOps(t *testing.T) {
	base := `SELECT s.id, o.order_no, s.action, s.payment_biz_no, s.reason, s.attempts, s.status, s.updated_at FROM saga_compensations s JOIN orders o ON o.id = s.order_id`
	suffix := ` ORDER BY s.updated_at DESC, s.id ASC LIMIT ? OFFSET ?`
	rows := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{"id", "order_no", "action", "payment_biz_no", "reason", "attempts", "status", "updated_at"}).
			AddRow("sg1", "ORD-20261120-1", "refund_after_cancel", "o1-DEPOSIT-1", "timeout", 3, "RETRYING", queryTS)
	}
	t.Run("无状态筛选", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		mock.ExpectQuery(anchored(base+suffix)).WithArgs(20, 0).WillReturnRows(rows())
		mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM saga_compensations s`)).
			WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))
		items, total, err := s.ListSagaOps(context.Background(), 1, 20, "")
		require.NoError(t, err)
		assert.Equal(t, int64(1), total)
		require.Len(t, items, 1)
		assert.Equal(t, "ORD-20261120-1", items[0].OrderNo)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("FAILED 筛选（人工列表）", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		mock.ExpectQuery(anchored(base+` WHERE s.status = ?`+suffix)).WithArgs("FAILED", 20, 0).WillReturnRows(rows())
		mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM saga_compensations s WHERE s.status = ?`)).WithArgs("FAILED").
			WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))
		_, _, err := s.ListSagaOps(context.Background(), 1, 20, "FAILED")
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// TestStore_ListReopenExhausted — OR20 ② / PAY17：payment_count 只计已受理行
// （payment_no IS NOT NULL），HAVING ≥5；order_id ASC, payment_type ASC。
func TestStore_ListReopenExhausted(t *testing.T) {
	s, mock, _ := newMockStore(t)
	q := `SELECT o.id AS order_id, o.order_no, p.payment_type, COUNT(p.payment_no) AS payment_count FROM orders o JOIN order_payments p ON p.order_id = o.id WHERE p.payment_no IS NOT NULL GROUP BY o.id, o.order_no, p.payment_type HAVING COUNT(p.payment_no) >= 5 ORDER BY o.id ASC, p.payment_type ASC LIMIT ? OFFSET ?`
	mock.ExpectQuery(anchored(q)).WithArgs(20, 0).WillReturnRows(
		sqlmock.NewRows([]string{"order_id", "order_no", "payment_type", "payment_count"}).
			AddRow("o1", "ORD-20261120-1", "BALANCE", 5))
	mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM (SELECT o.id, p.payment_type FROM orders o JOIN order_payments p ON p.order_id = o.id WHERE p.payment_no IS NOT NULL GROUP BY o.id, o.order_no, p.payment_type HAVING COUNT(p.payment_no) >= 5) AS exhausted`)).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(1))
	items, total, err := s.ListReopenExhausted(context.Background(), 1, 20)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	assert.Equal(t, 5, items[0].PaymentCount)
	assert.Equal(t, model.PaymentBalance, items[0].PaymentType)
	require.NoError(t, mock.ExpectationsWereMet())
}

// testDeadLetterUnion 双死信归一 SQL（OR20 ④：发布侧 event_id=original_id、
// created_at=original_created_at、moved_at 专有、topic 空串由 service 回填；
// 消费侧 delivery_attempts 承载 retry_count、moved_at NULL）。
const testDeadLetterUnion = `SELECT id, 'publish' AS source, original_id AS event_id, event_type, '' AS topic, '' AS consumer_group, payload, error_message, delivery_attempts, trace_context, original_created_at AS created_at, moved_at FROM outbox_dead_letter` +
	` UNION ALL SELECT id, 'consume' AS source, event_id, event_type, topic, consumer_group, payload, error_message, retry_count AS delivery_attempts, trace_context, created_at, NULL AS moved_at FROM consumer_dead_letter`

func deadLetterRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "source", "event_id", "event_type", "topic", "consumer_group", "payload", "error_message", "delivery_attempts", "trace_context", "created_at", "moved_at"}).
		AddRow("d1", "publish", "orig1", "OrderShipped", "", "", []byte(`{"event_id":"orig1"}`), "kafka down", 10, nil, queryTS, queryTS).
		AddRow("d2", "consume", "ev2", "PaymentSucceeded", "payment-events", "order-svc-payment", []byte(`{"event_id":"ev2"}`), "bad payload", 5, nil, queryTS, nil)
}

func publishDeadLetterRow() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "aggregate_id", "source", "event_id", "event_type", "topic", "consumer_group", "payload", "error_message", "delivery_attempts", "trace_context", "created_at", "moved_at"}).
		AddRow("d1", "o1", "publish", "orig1", "OrderShipped", "", "", []byte(`{"event_id":"orig1"}`), "kafka down", 10, nil, queryTS, queryTS)
}

func consumeDeadLetterRow() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "source", "event_id", "event_type", "topic", "consumer_group", "payload", "error_message", "delivery_attempts", "trace_context", "created_at", "moved_at"}).
		AddRow("d2", "consume", "ev2", "PaymentSucceeded", "payment-events", "order-svc-payment", []byte(`{"event_id":"ev2"}`), "bad payload", 5, nil, queryTS, nil)
}

// TestStore_ListDeadLetters — 归一 created_at DESC, source ASC, id ASC + GC23 分页。
func TestStore_ListDeadLetters(t *testing.T) {
	s, mock, _ := newMockStore(t)
	mock.ExpectQuery(anchored(testDeadLetterUnion+` ORDER BY created_at DESC, source ASC, id ASC LIMIT ? OFFSET ?`)).
		WithArgs(20, 0).WillReturnRows(deadLetterRows())
	mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM (SELECT id FROM outbox_dead_letter UNION ALL SELECT id FROM consumer_dead_letter) AS dl`)).
		WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(2))
	items, total, err := s.ListDeadLetters(context.Background(), 1, 20)
	require.NoError(t, err)
	assert.Equal(t, int64(2), total)
	require.Len(t, items, 2)
	assert.Equal(t, "publish", items[0].Source)
	assert.Equal(t, "orig1", items[0].EventID, "发布侧 event_id=original_id")
	assert.NotNil(t, items[0].MovedAt)
	assert.True(t, items[0].Replayable)
	assert.Equal(t, "consume", items[1].Source)
	assert.Nil(t, items[1].MovedAt, "消费侧 moved_at 为 NULL（响应空串）")
	assert.Equal(t, 5, items[1].DeliveryAttempts, "消费侧承载 retry_count")
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestStore_GetDeadLetterDisambiguation — OR20 ④ {id} 双表消歧：
// 发布侧 / 消费侧各自归一查询，未命中 (nil,nil)。
func TestStore_GetDeadLetterDisambiguation(t *testing.T) {
	t.Run("发布侧命中", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		q := `SELECT id, aggregate_id, 'publish' AS source, original_id AS event_id, event_type, '' AS topic, '' AS consumer_group, payload, error_message, delivery_attempts, trace_context, original_created_at AS created_at, moved_at FROM outbox_dead_letter WHERE id = ?`
		mock.ExpectQuery(anchored(q)).WithArgs("d1").WillReturnRows(publishDeadLetterRow())
		item, err := s.GetPublishDeadLetter(context.Background(), "d1")
		require.NoError(t, err)
		require.NotNil(t, item)
		assert.Equal(t, "publish", item.Source)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("消费侧命中", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		q := `SELECT id, 'consume' AS source, event_id, event_type, topic, consumer_group, payload, error_message, retry_count AS delivery_attempts, trace_context, created_at, NULL AS moved_at FROM consumer_dead_letter WHERE id = ?`
		mock.ExpectQuery(anchored(q)).WithArgs("d2").WillReturnRows(consumeDeadLetterRow())
		item, err := s.GetConsumeDeadLetter(context.Background(), "d2")
		require.NoError(t, err)
		require.NotNil(t, item)
		assert.Equal(t, "consume", item.Source)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("未命中 (nil,nil)", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		q := `SELECT id, aggregate_id, 'publish' AS source, original_id AS event_id, event_type, '' AS topic, '' AS consumer_group, payload, error_message, delivery_attempts, trace_context, original_created_at AS created_at, moved_at FROM outbox_dead_letter WHERE id = ?`
		mock.ExpectQuery(anchored(q)).WithArgs("nope").WillReturnRows(sqlmock.NewRows([]string{"id"}))
		item, err := s.GetPublishDeadLetter(context.Background(), "nope")
		require.NoError(t, err)
		assert.Nil(t, item)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
