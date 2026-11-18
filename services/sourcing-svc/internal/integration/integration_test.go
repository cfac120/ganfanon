//go:build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/db/dbtest"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	sourcingv1 "github.com/cfac120/ganfanon/proto/gen/go/sourcing/v1"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/consumer"
	sourcinggrpc "github.com/cfac120/ganfanon/services/sourcing-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/service"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/store"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// testApp 组装完整应用面（store/service/PE/metrics），供各场景注入。
type testApp struct {
	db      *sql.DB
	store   store.Store
	svc     *service.Service
	pe      *outbox.ProcessedEvents
	metrics *service.Metrics
}

func newTestApp(t *testing.T, database *sql.DB) *testApp {
	t.Helper()
	testutil.BubbleSafeLogger(t)
	st := store.NewMySQLStore(database)
	retryCfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(5),
		outbox.WithBaseDelay(10*time.Millisecond),
		outbox.WithMaxDelay(30*time.Millisecond),
	)
	require.NoError(t, err)
	pe, err := outbox.NewProcessedEvents(database, outbox.WithConsumerRetryConfig(*retryCfg))
	require.NoError(t, err)
	metrics := service.NewMetrics()
	svc := service.New(service.Deps{
		Store: st, Processed: pe, Clock: clockFunc(time.Now),
		QuoteWindow: 72 * time.Hour, SourcingTopic: "sourcing-events", Metrics: metrics,
		Tx: func(ctx context.Context, fn func(tx *sql.Tx) error) error {
			return db.WithTx(ctx, database, fn)
		},
	})
	return &testApp{db: database, store: st, svc: svc, pe: pe, metrics: metrics}
}

type clockFunc func() time.Time

func (f clockFunc) Now() time.Time { return f() }

// waitFor 轮询断言（集成场景的异步收敛；上限 10s）。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	waitForTimeout(t, what, 10*time.Second, cond)
}

// waitForLong 长等待（worker 投递失败路径每尝试 5s Producer.Timeout × 3 重试 ≈ 15s，
// 10s 上限不够死信收敛）。
func waitForLong(t *testing.T, what string, cond func() bool) {
	t.Helper()
	waitForTimeout(t, what, 45*time.Second, cond)
}

func waitForTimeout(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func confirmedBody(t *testing.T, orderID string, quality int, salesID string, categories []string) string {
	t.Helper()
	return mustJSON(t, map[string]any{
		"event_id": "evt-" + orderID, "order_id": orderID, "sales_id": salesID,
		"categories": categories, "quality_standard": quality,
		"items": []map[string]any{{"product_name": "杯子", "spec": "350ml", "qty": 100}},
	})
}

// TestMigration_UpDownUp — 隔离临时库 up/down/up：六业务表 + 四事件表 VerifyColumns
// missing/extra 为空；information_schema 证关键列类型 / NULL / 默认值 / 索引（S1 / D14）。
func TestMigration_UpDownUp(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)

	t.Run("down 后表全部消失、up 恢复", func(t *testing.T) {
		mig := MigrationConn(t, database)
		RunMigrations(t, mig, downFiles...)
		for _, table := range []string{"sourcing_requests", "bids", "suppliers", "supplier_tags", "sourcing_invitations", "cancelled_orders", "outbox", "outbox_dead_letter", "processed_events", "consumer_dead_letter"} {
			var n int64
			require.NoError(t, database.QueryRowContext(context.Background(),
				`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?`, table).Scan(&n))
			require.Zero(t, n, "down 后 %s 应不存在", table)
		}
		RunMigrations(t, mig, migrationFiles...)
		require.NoError(t, database.PingContext(context.Background()))
	})

	t.Run("VerifyColumns 六业务表", func(t *testing.T) {
		verify := func(table string, check func() ([]string, []string, error)) {
			t.Helper()
			missing, extra, err := check()
			require.NoError(t, err, table)
			require.Empty(t, missing, "%s missing 列", table)
			require.Empty(t, extra, "%s extra 列", table)
		}
		verify("sourcing_requests", func() ([]string, []string, error) {
			return dbtest.VerifyColumns[store.SourcingRequestRow](database, "sourcing_requests")
		})
		verify("bids", func() ([]string, []string, error) {
			return dbtest.VerifyColumns[store.BidRow](database, "bids")
		})
		verify("suppliers", func() ([]string, []string, error) {
			return dbtest.VerifyColumns[store.SupplierRow](database, "suppliers")
		})
		verify("supplier_tags", func() ([]string, []string, error) {
			return dbtest.VerifyColumns[store.SupplierTagRow](database, "supplier_tags")
		})
		verify("sourcing_invitations", func() ([]string, []string, error) {
			return dbtest.VerifyColumns[store.InvitationRow](database, "sourcing_invitations")
		})
		verify("cancelled_orders", func() ([]string, []string, error) {
			return dbtest.VerifyColumns[store.CancelledOrderRow](database, "cancelled_orders")
		})
	})

	t.Run("information_schema 关键列口径", func(t *testing.T) {
		col := func(table, name string) (string, string, string) {
			var dataType, isNull, colDefault sql.NullString
			require.NoError(t, database.QueryRowContext(context.Background(),
				`SELECT DATA_TYPE, IS_NULLABLE, COLUMN_DEFAULT FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`,
				table, name).Scan(&dataType, &isNull, &colDefault))
			return dataType.String, isNull.String, colDefault.String
		}
		dt, null, def := col("bids", "quote_amount")
		require.Equal(t, "decimal", dt)
		require.Equal(t, "NO", null)
		dt, _, _ = col("sourcing_requests", "categories")
		require.Equal(t, "json", dt)
		dt, null, _ = col("bids", "updated_at")
		require.Equal(t, "datetime", dt)
		require.Equal(t, "YES", null, "bids.updated_at 首次报价为 NULL")
		dt, _, def = col("sourcing_requests", "status")
		require.Equal(t, "varchar", dt)
		require.Equal(t, "OPEN", def)
		_, _, def = col("sourcing_requests", "quote_count")
		require.Equal(t, "0", def)
		dt, _, _ = col("supplier_tags", "quality_standard")
		require.Equal(t, "tinyint", dt)

		indexes := func(table string) map[string]bool {
			rows, err := database.QueryContext(context.Background(),
				`SELECT INDEX_NAME, NON_UNIQUE FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ?`, table)
			require.NoError(t, err)
			defer rows.Close()
			out := map[string]bool{}
			for rows.Next() {
				var name string
				var nonUnique int
				require.NoError(t, rows.Scan(&name, &nonUnique))
				out[name] = nonUnique == 0
			}
			return out
		}
		sr := indexes("sourcing_requests")
		require.True(t, sr["uk_order_id"], "UNIQUE(order_id)")
		require.Contains(t, sr, "idx_status_deadline")
		require.Contains(t, sr, "idx_supplier_id_status")
		b := indexes("bids")
		require.True(t, b["uk_sourcing_supplier"], "UNIQUE(sourcing_id,supplier_id)")
		require.Contains(t, b, "idx_supplier_id")
		i := indexes("sourcing_invitations")
		require.Contains(t, i, "idx_supplier_id", "邀约表必须有 supplier_id 普通索引")
	})
}

// TestOrderConfirmed_Generation — 真实消费闭环生成寻源单（S2–S4）：
// 快照列 / deadline / 邀约 / #7 Outbox；同 event 重投与同语义异 event 幂等；
// 快照冲突进入消费死信（GC16）。
func TestOrderConfirmed_Generation(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)
	kafkaAddr := Kafka(t)

	seedSupplier(t, database, "u1", "甲厂", "active", [2]any{model.MaterialPorcelain, 2})
	seedSupplier(t, database, "u2", "乙厂", "active", [2]any{model.MaterialPorcelain, 0})
	orderTopic := uniqueTopic("order-events")

	orderC, err := consumer.NewOrderConsumer([]string{kafkaAddr}, orderTopic, app.pe, consumer.OrderHandlers{
		Confirmed: app.svc.HandleOrderConfirmed,
		Cancelled: app.svc.HandleOrderCancelled,
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = orderC.Run(ctx) }()
	t.Cleanup(func() { cancel(); _ = orderC.Close() })

	produce(t, kafkaAddr, orderTopic, "o1", service.EventOrderConfirmed, confirmedBody(t, "o1", 1, "sales-1", []string{model.MaterialPorcelain}))

	var sourcingID string
	waitFor(t, "sourcing generated", func() bool {
		err := database.QueryRowContext(context.Background(),
			`SELECT id FROM sourcing_requests WHERE order_id = 'o1'`).Scan(&sourcingID)
		return err == nil
	})

	var deadline, createdAt time.Time
	var categories string
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT deadline, created_at, categories FROM sourcing_requests WHERE id = ?`, sourcingID).Scan(&deadline, &createdAt, &categories))
	require.Equal(t, createdAt.Add(72*time.Hour), deadline, "deadline = created_at + QuoteWindow")
	require.JSONEq(t, `["porcelain"]`, categories)

	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM sourcing_invitations WHERE sourcing_id = ?`, sourcingID),
		"质量 2 达标者入选、0 者排除（默认要求 SGS=1）")
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'SourcingPublished'`, sourcingID))
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM processed_events WHERE event_id = 'evt-o1'`))

	// 同 key 屏障消息与重投位于同一分区；屏障完成即证明重投已处理到终态。
	produce(t, kafkaAddr, orderTopic, "o1", service.EventOrderConfirmed, confirmedBody(t, "o1", 1, "sales-1", []string{model.MaterialPorcelain}))
	produce(t, kafkaAddr, orderTopic, "o1", service.EventOrderConfirmed, confirmedBody(t, "o1-replay-barrier", 1, "sales-1", []string{model.MaterialPorcelain}))
	waitFor(t, "replay barrier consumed", func() bool {
		return countRows(t, database, `SELECT COUNT(*) FROM processed_events WHERE event_id = 'evt-o1-replay-barrier'`) == 1
	})
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM sourcing_requests WHERE order_id = 'o1'`))
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'SourcingPublished'`, sourcingID))
	require.EqualValues(t, 0, countRows(t, database, `SELECT COUNT(*) FROM consumer_dead_letter WHERE event_id = 'evt-o1'`))

	// 同语义异 event：幂等成功、无死信
	produce(t, kafkaAddr, orderTopic, "o1", service.EventOrderConfirmed,
		mustJSON(t, map[string]any{
			"event_id": "evt-o1-2", "order_id": "o1", "sales_id": "sales-1",
			"categories": []string{model.MaterialPorcelain}, "quality_standard": 1,
			"items": []map[string]any{{"product_name": "杯子", "spec": "350ml", "qty": 100}},
		}))
	waitFor(t, "same-semantics consumed", func() bool {
		return countRows(t, database, `SELECT COUNT(*) FROM processed_events WHERE event_id = 'evt-o1-2'`) == 1
	})
	require.EqualValues(t, 0, countRows(t, database, `SELECT COUNT(*) FROM consumer_dead_letter WHERE event_id = 'evt-o1-2'`), "同语义幂等不进死信")

	// 快照冲突：5 次重试耗尽 → 消费死信
	produce(t, kafkaAddr, orderTopic, "o1", service.EventOrderConfirmed,
		mustJSON(t, map[string]any{
			"event_id": "evt-o1-3", "order_id": "o1", "sales_id": "sales-1",
			"categories": []string{model.MaterialPorcelain}, "quality_standard": 2, // 与既有快照不一致
			"items": []map[string]any{{"product_name": "杯子", "spec": "350ml", "qty": 100}},
		}))
	waitFor(t, "conflict dead-lettered", func() bool {
		return countRows(t, database, `SELECT COUNT(*) FROM consumer_dead_letter WHERE event_id = 'evt-o1-3'`) == 1
	})
}

// TestCancellation_TombstoneAndFlow — S17：墓碑先写、先取消后 confirmed 不建单；
// 正常生成后取消只迁移一次、只发一条 #33；SUPPLIER_SELECTED 取消保留 supplier_id。
func TestCancellation_TombstoneAndFlow(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)
	kafkaAddr := Kafka(t)

	orderTopic := uniqueTopic("order-events")
	orderC, err := consumer.NewOrderConsumer([]string{kafkaAddr}, orderTopic, app.pe, consumer.OrderHandlers{
		Confirmed: app.svc.HandleOrderConfirmed,
		Cancelled: app.svc.HandleOrderCancelled,
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = orderC.Run(ctx) }()
	t.Cleanup(func() { cancel(); _ = orderC.Close() })

	t.Run("先取消后 confirmed：不建单不发 #7", func(t *testing.T) {
		produce(t, kafkaAddr, orderTopic, "o9", service.EventOrderCancelled, `{"event_id":"evt-c9","order_id":"o9"}`)
		waitFor(t, "tombstone written", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM cancelled_orders WHERE order_id = 'o9'`) == 1
		})
		produce(t, kafkaAddr, orderTopic, "o9", service.EventOrderConfirmed, confirmedBody(t, "o9", 1, "sales-1", []string{model.MaterialPorcelain}))
		waitFor(t, "confirmed after cancel consumed", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM processed_events WHERE event_id = 'evt-o9'`) == 1
		})
		require.EqualValues(t, 0, countRows(t, database, `SELECT COUNT(*) FROM sourcing_requests WHERE order_id = 'o9'`))
		require.EqualValues(t, 0, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE event_type = 'SourcingPublished'`))
	})

	t.Run("正常生成后取消：一次迁移一条 #33、重复取消不重发", func(t *testing.T) {
		seedSupplier(t, database, "u1", "甲厂", "active", [2]any{model.MaterialPorcelain, 1})
		produce(t, kafkaAddr, orderTopic, "o10", service.EventOrderConfirmed, confirmedBody(t, "o10", 1, "sales-1", []string{model.MaterialPorcelain}))
		var sourcingID string
		waitFor(t, "o10 sourcing generated", func() bool {
			return database.QueryRowContext(context.Background(),
				`SELECT id FROM sourcing_requests WHERE order_id = 'o10'`).Scan(&sourcingID) == nil
		})

		produce(t, kafkaAddr, orderTopic, "o10", service.EventOrderCancelled, `{"event_id":"evt-c10","order_id":"o10"}`)
		waitFor(t, "o10 cancelled", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM sourcing_requests WHERE id = ? AND status = 'CANCELLED'`, sourcingID) == 1
		})
		require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'SourcingCancelled'`, sourcingID))

		produce(t, kafkaAddr, orderTopic, "o10", service.EventOrderCancelled, `{"event_id":"evt-c10b","order_id":"o10"}`)
		waitFor(t, "duplicate cancel consumed", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM processed_events WHERE event_id = 'evt-c10b'`) == 1
		})
		require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE event_type = 'SourcingCancelled'`), "重复中止不重发 #33")
	})

	t.Run("SUPPLIER_SELECTED 取消：保留 supplier_id、#33 仅中标者", func(t *testing.T) {
		winner := uuidN("1")
		seedSupplier(t, database, uuidN("1"), "甲厂", "active", [2]any{model.MaterialPorcelain, 1})
		seedSupplier(t, database, uuidN("2"), "乙厂", "active", [2]any{model.MaterialPorcelain, 1})
		produce(t, kafkaAddr, orderTopic, "o11", service.EventOrderConfirmed, confirmedBody(t, "o11", 1, "sales-1", []string{model.MaterialPorcelain}))
		var sourcingID string
		waitFor(t, "o11 generated", func() bool {
			return database.QueryRowContext(context.Background(),
				`SELECT id FROM sourcing_requests WHERE order_id = 'o11'`).Scan(&sourcingID) == nil
		})
		// 直接置为 SUPPLIER_SELECTED（<3 手动路径的终态等价物）
		_, err := database.ExecContext(context.Background(),
			`UPDATE sourcing_requests SET status = 'UNDER_REVIEW', quote_count = 0, top3 = '[]', deadline = NOW(3) WHERE id = ?`, sourcingID)
		require.NoError(t, err)
		detail, err := app.svc.SelectSupplier(context.Background(), "sa1", sourcingID, model.SelectInput{
			SupplierID: winner, SelectionSource: model.SelectionSourceManual,
		})
		require.NoError(t, err)
		require.Equal(t, model.StatusSupplierSelected, detail.Request.Status)

		produce(t, kafkaAddr, orderTopic, "o11", service.EventOrderCancelled, `{"event_id":"evt-c11","order_id":"o11"}`)
		waitFor(t, "o11 cancelled", func() bool {
			return countRows(t, database, `SELECT COUNT(*) FROM sourcing_requests WHERE id = ? AND status = 'CANCELLED'`, sourcingID) == 1
		})
		var supplierID sql.NullString
		require.NoError(t, database.QueryRowContext(context.Background(),
			`SELECT supplier_id FROM sourcing_requests WHERE id = ?`, sourcingID).Scan(&supplierID))
		require.True(t, supplierID.Valid && supplierID.String == winner, "释放以状态表达：supplier_id 保留")
	})
}

// tombstoneGateStore 在 confirmed 持有墓碑行/间隙锁时暂停，验证取消写入必须等待。
type tombstoneGateStore struct {
	store.Store
	checked       chan struct{}
	release       chan struct{}
	cancelStarted chan struct{}
}

func (s *tombstoneGateStore) HasCancelledOrderTx(ctx context.Context, tx *sql.Tx, orderID string) (bool, error) {
	hit, err := s.Store.HasCancelledOrderTx(ctx, tx, orderID)
	if err == nil {
		close(s.checked)
		<-s.release
	}
	return hit, err
}

func (s *tombstoneGateStore) InsertCancelledOrderTx(ctx context.Context, tx *sql.Tx, orderID string, at time.Time) error {
	close(s.cancelStarted)
	return s.Store.InsertCancelledOrderTx(ctx, tx, orderID, at)
}

func TestConfirmedCancelledSerialization(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)
	seedSupplier(t, database, "u1", "甲厂", "active", [2]any{model.MaterialPorcelain, 1})
	gate := &tombstoneGateStore{
		Store: app.store, checked: make(chan struct{}), release: make(chan struct{}), cancelStarted: make(chan struct{}),
	}
	svc := service.New(service.Deps{
		Store: gate, Processed: app.pe, Clock: clockFunc(time.Now), QuoteWindow: 72 * time.Hour,
		SourcingTopic: "sourcing-events", Metrics: app.metrics,
		Tx: func(ctx context.Context, fn func(tx *sql.Tx) error) error { return db.WithTx(ctx, database, fn) },
	})

	confirmedDone := make(chan error, 1)
	go func() {
		confirmedDone <- db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
			return svc.HandleOrderConfirmed(context.Background(), tx, model.OrderConfirmedEvent{
				EventID: "evt-serialize-confirmed", OrderID: "o-serialize", SalesID: strP("sales-1"),
				Categories: []string{model.MaterialPorcelain}, QualityStandard: intP(1),
				Items: []model.ConfirmedItem{{ProductName: "杯子", Spec: "350ml", Qty: intP(1)}},
			})
		})
	}()
	<-gate.checked

	cancelDone := make(chan error, 1)
	go func() {
		cancelDone <- db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
			return svc.HandleOrderCancelled(context.Background(), tx, model.OrderCancelledEvent{EventID: "evt-serialize-cancel", OrderID: "o-serialize"})
		})
	}()
	<-gate.cancelStarted
	cancelledEarly := false
	select {
	case <-cancelDone:
		cancelledEarly = true
	case <-time.After(100 * time.Millisecond):
	}
	close(gate.release)
	require.NoError(t, <-confirmedDone)
	require.NoError(t, <-cancelDone)
	require.False(t, cancelledEarly, "确认事务持有墓碑间隙锁期间，取消不得提前提交")

	var status, sourcingID string
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT id, status FROM sourcing_requests WHERE order_id = 'o-serialize'`).Scan(&sourcingID, &status))
	require.Equal(t, model.StatusCancelled, status, "取消不得与建单交错后遗留 OPEN 寻源单")
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'SourcingPublished'`, sourcingID))
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'SourcingCancelled'`, sourcingID))
}

func TestCancellationZeroBidPayload(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)
	seedSourcing(t, database, "s-empty-cancel", "o-empty-cancel")
	require.NoError(t, db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return app.svc.HandleOrderCancelled(context.Background(), tx, model.OrderCancelledEvent{EventID: "evt-empty-cancel", OrderID: "o-empty-cancel"})
	}))

	var payload []byte
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT payload FROM outbox WHERE aggregate_id = 's-empty-cancel' AND event_type = 'SourcingCancelled'`).Scan(&payload))
	var meta map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(payload, &meta))
	raw, ok := meta["target_user_ids"]
	require.True(t, ok, "零接收人也必须显式携带 target_user_ids")
	require.JSONEq(t, `[]`, string(raw))
}

// TestInvitationSnapshot — S1/S4/S7：邀约快照不可变（标签 / 账号变更不回溯旧寻源），
// 仅对新寻源生效；两材质之一 NONE 整体不匹配。
func TestInvitationSnapshot(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)

	seedSupplier(t, database, "u1", "甲厂", "active", [2]any{model.MaterialPorcelain, 2}, [2]any{model.MaterialGlass, 2})

	// 生成寻源单（两种材质）
	ev := model.OrderConfirmedEvent{
		EventID: "evt-snap", OrderID: "o-snap", SalesID: strP("sales-1"),
		Categories: []string{model.MaterialPorcelain, model.MaterialGlass}, QualityStandard: intP(1),
		Items: []model.ConfirmedItem{{ProductName: "杯子", Spec: "350ml", Qty: intP(10)}},
	}
	err := db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return app.svc.HandleOrderConfirmed(context.Background(), tx, ev)
	})
	require.NoError(t, err)
	var sourcingID string
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT id FROM sourcing_requests WHERE order_id = 'o-snap'`).Scan(&sourcingID))
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM sourcing_invitations WHERE sourcing_id = ?`, sourcingID))

	// 快照后：删除标签 + 禁用账号 → 旧寻源邀约不变；新寻源不再匹配
	_, err = database.ExecContext(context.Background(), `DELETE FROM supplier_tags WHERE supplier_id = 'u1'`)
	require.NoError(t, err)
	_, err = database.ExecContext(context.Background(), `UPDATE suppliers SET status = 'disabled' WHERE supplier_id = 'u1'`)
	require.NoError(t, err)
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM sourcing_invitations WHERE sourcing_id = ?`, sourcingID),
		"邀约快照不可变（标签/账号变更不回溯）")

	// GC32：标签删除与账号禁用后，旧单可见范围和 #8 收件人仍由邀约快照决定。
	page, err := app.svc.ListSourcing(context.Background(), model.Actor{UserID: "u1", Role: jwtx.RoleSupplier}, model.SourcingListQuery{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, sourcingID, page.Items[0].ID)
	_, err = app.svc.GetSourcingDetail(context.Background(), model.Actor{UserID: "u1", Role: jwtx.RoleSupplier}, sourcingID)
	require.NoError(t, err, "旧受邀者详情可见性不得随副本状态变化")
	_, err = database.ExecContext(context.Background(),
		`UPDATE sourcing_requests SET deadline = NOW(3) + INTERVAL 30 MINUTE WHERE id = ?`, sourcingID)
	require.NoError(t, err)
	require.NoError(t, app.svc.RunDeadlineCycle(context.Background()))
	var reminderPayload []byte
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT payload FROM outbox WHERE aggregate_id = ? AND event_type = 'SourcingQuoteDeadline'`, sourcingID).Scan(&reminderPayload))
	var reminder struct {
		TargetUserIDs []string `json:"target_user_ids"`
	}
	require.NoError(t, json.Unmarshal(reminderPayload, &reminder))
	require.Equal(t, []string{"u1"}, reminder.TargetUserIDs, "#8 仍发送给旧邀约快照中的未报价者")

	ev2 := ev
	ev2.EventID = "evt-snap2"
	ev2.OrderID = "o-snap2"
	err = db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return app.svc.HandleOrderConfirmed(context.Background(), tx, ev2)
	})
	require.NoError(t, err)
	var sourcingID2 string
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT id FROM sourcing_requests WHERE order_id = 'o-snap2'`).Scan(&sourcingID2))
	require.EqualValues(t, 0, countRows(t, database, `SELECT COUNT(*) FROM sourcing_invitations WHERE sourcing_id = ?`, sourcingID2),
		"标签/账号变更仅对新寻源生效")

	// 独立验证 active 门槛：标签仍在但账号 disabled 的供应商不得进入新邀约。
	seedSupplier(t, database, "u-disabled", "乙厂", "active",
		[2]any{model.MaterialPorcelain, 2}, [2]any{model.MaterialGlass, 2})
	_, err = database.ExecContext(context.Background(), `UPDATE suppliers SET status = 'disabled' WHERE supplier_id = 'u-disabled'`)
	require.NoError(t, err)
	ev3 := ev
	ev3.EventID = "evt-snap3"
	ev3.OrderID = "o-snap3"
	err = db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		return app.svc.HandleOrderConfirmed(context.Background(), tx, ev3)
	})
	require.NoError(t, err)
	var sourcingID3 string
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT id FROM sourcing_requests WHERE order_id = 'o-snap3'`).Scan(&sourcingID3))
	require.EqualValues(t, 0, countRows(t, database, `SELECT COUNT(*) FROM sourcing_invitations WHERE sourcing_id = ?`, sourcingID3))
}

// TestDeadlineCycle_LeaderAndRace — GC28 / S7：两个实例并发 RunOnce 只有一个执行、
// 只产一条 review Outbox；并发 RunDeadlineCycle 由 DB 行锁兜底；排序失败回滚保持 OPEN、
// 指标递增、下轮重试成功。
func TestDeadlineCycle_LeaderAndRace(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	rdb := Redis(t)
	app := newTestApp(t, database)

	// 过期寻源单 + 3 份有效报价
	_, err := database.ExecContext(context.Background(), `
		INSERT INTO sourcing_requests (id, order_id, status, deadline, sales_id, categories, items, quality_standard, created_at, updated_at)
		VALUES ('s-due', 'o-due', 'OPEN', NOW(3) - INTERVAL 1 MINUTE, NULL, '["porcelain"]', '[]', 1, NOW(3), NOW(3))`)
	require.NoError(t, err)
	for i, bid := range []string{"10.00", "20.00", "30.00"} {
		_, err = database.ExecContext(context.Background(),
			`INSERT INTO bids (id, sourcing_id, supplier_id, quote_amount, quote_lead_days, updated_at, created_at) VALUES (?, 's-due', ?, ?, 10, NULL, NOW(3))`,
			fmt.Sprintf("b%d", i), fmt.Sprintf("u%d", i), bid)
		require.NoError(t, err)
	}

	rdb2 := Redis(t) // 第二 cron 实例（独立 Redis 连接、同后端；共享同一 Service，leader 行为经 RunOnce 的锁协议判定）
	cron1 := service.NewDeadlineCron(rdb, app.svc, app.metrics)
	cron2 := service.NewDeadlineCron(rdb2, app.svc, app.metrics)

	var wg sync.WaitGroup
	wg.Add(2)
	for _, c := range []*service.DeadlineCron{cron1, cron2} {
		go func() {
			defer wg.Done()
			_ = c.RunOnce(context.Background())
		}()
	}
	wg.Wait()

	var status string
	var quoteCount int
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT status, quote_count FROM sourcing_requests WHERE id = 's-due'`).Scan(&status, &quoteCount))
	require.Equal(t, model.StatusUnderReview, status)
	require.Equal(t, 3, quoteCount, "quote_count 仅写一次")
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE event_type = 'SourcingReviewStarted'`),
		"两个 leader 竞争只产一条 review 事件")

	// 故障注入：DROP outbox 使 review 事件写入失败 → 事务回滚保持 OPEN + 指标递增；
	// 重建表后下轮重试成功。
	_, err = database.ExecContext(context.Background(), `DROP TABLE outbox`)
	require.NoError(t, err)
	_, err = database.ExecContext(context.Background(), `
		INSERT INTO sourcing_requests (id, order_id, status, deadline, sales_id, categories, items, quality_standard, created_at, updated_at)
		VALUES ('s-due2', 'o-due2', 'OPEN', NOW(3) - INTERVAL 1 MINUTE, NULL, '["porcelain"]', '[]', 1, NOW(3), NOW(3))`)
	require.NoError(t, err)
	_, err = database.ExecContext(context.Background(),
		`INSERT INTO bids (id, sourcing_id, supplier_id, quote_amount, quote_lead_days, updated_at, created_at) VALUES ('b10','s-due2','u1','10.00',10,NULL,NOW(3)),('b11','s-due2','u2','20.00',10,NULL,NOW(3)),('b12','s-due2','u3','30.00',10,NULL,NOW(3))`)
	require.NoError(t, err)
	// 故障注入：直调截止循环（不依赖 leader 身份——多副本锁归属使 RunOnce 可能跳过本实例）
	require.NoError(t, app.svc.RunDeadlineCycle(context.Background()))
	var st2 string
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT status FROM sourcing_requests WHERE id = 's-due2'`).Scan(&st2))
	require.Equal(t, model.StatusOpen, st2, "排序事务失败必须保持 OPEN")
	require.EqualValues(t, 1, promtest.ToFloat64(app.metrics.RankingFailed), "sourcing_ranking_failed_total 递增")

	_, err = database.ExecContext(context.Background(), outbox.OutboxTableDDL) // 只重建被 DROP 的 outbox
	require.NoError(t, err)
	require.NoError(t, app.svc.RunDeadlineCycle(context.Background()))
	var st3 string
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT status FROM sourcing_requests WHERE id = 's-due2'`).Scan(&st3))
	require.Equal(t, model.StatusUnderReview, st3, "下轮重试成功")
}

// bidDeadlineGateStore 用真实行锁与通道固定报价/截止的先后顺序。
type bidDeadlineGateStore struct {
	store.Store
	target          string
	bidCalled       chan struct{}
	bidLocked       chan struct{}
	releaseBid      chan struct{}
	deadlineCalled  chan struct{}
	deadlineLocked  chan struct{}
	releaseDeadline chan struct{}
}

func (g *bidDeadlineGateStore) IsBidWindowOpenTx(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	if g.bidCalled != nil {
		close(g.bidCalled)
	}
	open, err := g.Store.IsBidWindowOpenTx(ctx, tx, id)
	if err == nil && g.bidLocked != nil {
		close(g.bidLocked)
		<-g.releaseBid
	}
	return open, err
}

func (g *bidDeadlineGateStore) GetSourcingByIDTx(ctx context.Context, tx *sql.Tx, id string, forUpdate bool) (*model.SourcingRequest, error) {
	if forUpdate && id == g.target && g.deadlineCalled != nil {
		close(g.deadlineCalled)
	}
	sr, err := g.Store.GetSourcingByIDTx(ctx, tx, id, forUpdate)
	if err == nil && forUpdate && id == g.target && g.deadlineLocked != nil {
		close(g.deadlineLocked)
		<-g.releaseDeadline
	}
	return sr, err
}

func raceService(app *testApp, st store.Store) *service.Service {
	return service.New(service.Deps{
		Store: st, Processed: app.pe, Clock: clockFunc(time.Now), QuoteWindow: 72 * time.Hour,
		SourcingTopic: "sourcing-events", Metrics: app.metrics,
		Tx: func(ctx context.Context, fn func(tx *sql.Tx) error) error { return db.WithTx(ctx, app.db, fn) },
	})
}

func seedBidRace(t *testing.T, database *sql.DB, id string, alreadyDue bool) {
	t.Helper()
	seedSourcing(t, database, id, "o-"+id)
	deadline := "NOW(3) + INTERVAL 1 SECOND"
	if alreadyDue {
		deadline = "NOW(3) - INTERVAL 1 MINUTE"
	}
	_, err := database.ExecContext(context.Background(), `UPDATE sourcing_requests SET deadline = `+deadline+` WHERE id = ?`, id)
	require.NoError(t, err)
	seedBids(t, database, id, [][3]string{{"b1", uuidN("1"), "10.00"}, {"b2", uuidN("2"), "20.00"}}, 10, 10)
}

func assertBidRaceResult(t *testing.T, database *sql.DB, id string, wantBids int) {
	t.Helper()
	var status string
	var quoteCount int
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT status, quote_count FROM sourcing_requests WHERE id = ?`, id).Scan(&status, &quoteCount))
	require.Equal(t, model.StatusUnderReview, status)
	require.Equal(t, wantBids, quoteCount)
	require.EqualValues(t, wantBids, countRows(t, database, `SELECT COUNT(*) FROM bids WHERE sourcing_id = ?`, id))
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'SourcingReviewStarted'`, id))
}

func TestBidDeadlineRace(t *testing.T) {
	SkipIfShort(t)

	t.Run("报价先获锁且未过期 → 提交后纳入本次截止排序", func(t *testing.T) {
		database := DB(t)
		app := newTestApp(t, database)
		seedBidRace(t, database, "s-race-bid-first", false)
		gate := &bidDeadlineGateStore{
			Store: app.store, target: "s-race-bid-first",
			bidLocked: make(chan struct{}), releaseBid: make(chan struct{}), deadlineCalled: make(chan struct{}),
		}
		svc := raceService(app, gate)
		bidDone := make(chan error, 1)
		go func() {
			_, err := svc.SubmitBid(context.Background(), uuidN("3"), "s-race-bid-first", model.BidInput{QuoteAmount: "30.00", QuoteLeadDays: 10})
			bidDone <- err
		}()
		<-gate.bidLocked // 报价已验证未过期并持有寻源行锁
		time.Sleep(1100 * time.Millisecond)
		cycleDone := make(chan error, 1)
		go func() { cycleDone <- svc.RunDeadlineCycle(context.Background()) }()
		<-gate.deadlineCalled // 截止已发起并等待同一行锁
		close(gate.releaseBid)
		require.NoError(t, <-bidDone)
		require.NoError(t, <-cycleDone)
		assertBidRaceResult(t, database, "s-race-bid-first", 3)
	})

	t.Run("截止先获锁 → 报价落败 409 且不留下报价行", func(t *testing.T) {
		database := DB(t)
		app := newTestApp(t, database)
		seedBidRace(t, database, "s-race-deadline-first", true)
		gate := &bidDeadlineGateStore{
			Store: app.store, target: "s-race-deadline-first",
			bidCalled: make(chan struct{}), deadlineLocked: make(chan struct{}), releaseDeadline: make(chan struct{}),
		}
		svc := raceService(app, gate)
		cycleDone := make(chan error, 1)
		go func() { cycleDone <- svc.RunDeadlineCycle(context.Background()) }()
		<-gate.deadlineLocked
		bidDone := make(chan error, 1)
		go func() {
			_, err := svc.SubmitBid(context.Background(), uuidN("3"), "s-race-deadline-first", model.BidInput{QuoteAmount: "30.00", QuoteLeadDays: 10})
			bidDone <- err
		}()
		<-gate.bidCalled
		close(gate.releaseDeadline)
		require.NoError(t, <-cycleDone)
		require.ErrorIs(t, <-bidDone, apperr.ErrFailedPrecondition)
		assertBidRaceResult(t, database, "s-race-deadline-first", 2)
	})
}

// TestRankingAndSelection — S8/S11/S12/S16：≥3 公式四键与 Top3 选定；
// <3 top3=[] + manual 未受邀；#10 接收人含未报价受邀者（GC32）；详情 bids 数值升序；
// 并发选定×取消只有一个赢家。
func TestRankingAndSelection(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)

	t.Run("≥3 排序公式与 Top3 选定、#10 接收人", func(t *testing.T) {
		seedSourcing(t, database, "s-r1", "o-r1")
		seedBids(t, database, "s-r1", [][3]string{
			{"b1", uuidN("1"), "100.00"}, {"b2", uuidN("2"), "50.00"}, {"b3", uuidN("3"), "200.00"},
		}, 30, 15, 60)
		_, execErr := database.ExecContext(context.Background(),
			`INSERT INTO sourcing_invitations (sourcing_id, supplier_id, invited_at) VALUES ('s-r1', ?, NOW(3))`, uuidN("4"))
		require.NoError(t, execErr)
		_, err := database.ExecContext(context.Background(),
			`UPDATE sourcing_requests SET deadline = NOW(3) - INTERVAL 1 MINUTE WHERE id = 's-r1'`)
		require.NoError(t, err)
		require.NoError(t, app.svc.RunDeadlineCycle(context.Background()))

		var top3Raw string
		require.NoError(t, database.QueryRowContext(context.Background(),
			`SELECT top3 FROM sourcing_requests WHERE id = 's-r1'`).Scan(&top3Raw))
		var top3 []model.RankedBid
		require.NoError(t, json.Unmarshal([]byte(top3Raw), &top3))
		require.Len(t, top3, 3)
		require.Equal(t, uuidN("2"), top3[0].SupplierID, "双最优 = 1.0 居首")
		require.InDelta(t, 1.0, top3[0].Score, 1e-9)
		require.Equal(t, uuidN("1"), top3[1].SupplierID)
		require.InDelta(t, 0.5, top3[1].Score, 1e-9)

		// 4 家受邀、3 家报价（u4 受邀未报价）→ #10 收件人必须含 u4，且不得多投。
		detail, err := app.svc.SelectSupplier(context.Background(), "sa1", "s-r1", model.SelectInput{
			SupplierID: uuidN("2"), SelectionSource: model.SelectionSourceTop3,
		})
		require.NoError(t, err)
		require.Equal(t, model.StatusSupplierSelected, detail.Request.Status)

		var payload json.RawMessage
		require.NoError(t, database.QueryRowContext(context.Background(),
			`SELECT payload FROM outbox WHERE aggregate_id = 's-r1' AND event_type = 'SourcingSupplierSelected'`).Scan(&payload))
		var selectedPayload struct {
			EventID       string   `json:"event_id"`
			SourcingID    string   `json:"sourcing_id"`
			TargetUserIDs []string `json:"target_user_ids"`
			SupplierID    string   `json:"supplier_id"`
			OrderID       string   `json:"order_id"`
			SelectedAt    string   `json:"selected_at"`
			QuoteLeadDays *int     `json:"quote_lead_days"`
		}
		require.NoError(t, json.Unmarshal(payload, &selectedPayload))
		require.ElementsMatch(t, []string{uuidN("1"), uuidN("2"), uuidN("3"), uuidN("4"), "sales-1"}, selectedPayload.TargetUserIDs)
		require.Equal(t, "o-r1", selectedPayload.OrderID)
		require.Equal(t, "s-r1", selectedPayload.SourcingID)
		require.Equal(t, uuidN("2"), selectedPayload.SupplierID)
		require.NotEmpty(t, selectedPayload.EventID)
		require.NotEmpty(t, selectedPayload.SelectedAt)
		require.NotNil(t, selectedPayload.QuoteLeadDays)
		require.Equal(t, 15, *selectedPayload.QuoteLeadDays)
	})

	t.Run("<3：top3=[]、manual 未受邀选定", func(t *testing.T) {
		seedSourcing(t, database, "s-r2", "o-r2")
		seedBids(t, database, "s-r2", [][3]string{{"b4", uuidN("1"), "10.00"}}, 10)
		_, err := database.ExecContext(context.Background(),
			`UPDATE sourcing_requests SET deadline = NOW(3) - INTERVAL 1 MINUTE WHERE id = 's-r2'`)
		require.NoError(t, err)
		require.NoError(t, app.svc.RunDeadlineCycle(context.Background()))

		var top3Raw string
		require.NoError(t, database.QueryRowContext(context.Background(),
			`SELECT top3 FROM sourcing_requests WHERE id = 's-r2'`).Scan(&top3Raw))
		require.JSONEq(t, `[]`, top3Raw, "<3 不排序 top3=[]")

		// 未受邀供应商（u9 不在邀约内）经 active 名录 manual 选定
		seedSupplier(t, database, uuidN("9"), "丙厂", "active", [2]any{model.MaterialPorcelain, 1})
		detail, err := app.svc.SelectSupplier(context.Background(), "sa1", "s-r2", model.SelectInput{
			SupplierID: uuidN("9"), SelectionSource: model.SelectionSourceManual,
		})
		require.NoError(t, err)
		require.Equal(t, uuidN("9"), *detail.Request.SupplierID)
		require.EqualValues(t, 3, countRows(t, database, `SELECT COUNT(*) FROM sourcing_invitations WHERE sourcing_id = 's-r2'`),
			"manual 未受邀者不回写邀约（仍为种子 3 家）")
	})

	t.Run("0 有效报价：top3=[] 且仍发布 review", func(t *testing.T) {
		seedSourcing(t, database, "s-zero", "o-zero")
		_, err := database.ExecContext(context.Background(),
			`UPDATE sourcing_requests SET deadline = NOW(3) - INTERVAL 1 MINUTE WHERE id = 's-zero'`)
		require.NoError(t, err)
		require.NoError(t, app.svc.RunDeadlineCycle(context.Background()))

		var status string
		var quoteCount int
		var top3Raw string
		require.NoError(t, database.QueryRowContext(context.Background(),
			`SELECT status, quote_count, top3 FROM sourcing_requests WHERE id = 's-zero'`).Scan(&status, &quoteCount, &top3Raw))
		require.Equal(t, model.StatusUnderReview, status)
		require.Zero(t, quoteCount)
		require.JSONEq(t, `[]`, top3Raw)
		var payload []byte
		require.NoError(t, database.QueryRowContext(context.Background(),
			`SELECT payload FROM outbox WHERE aggregate_id = 's-zero' AND event_type = 'SourcingReviewStarted'`).Scan(&payload))
		var review struct {
			QuoteCount int               `json:"quote_count"`
			Top3       []model.RankedBid `json:"top3"`
		}
		require.NoError(t, json.Unmarshal(payload, &review))
		require.Zero(t, review.QuoteCount)
		require.NotNil(t, review.Top3)
		require.Empty(t, review.Top3)
	})

	t.Run("详情 bids 数值升序（2.10 < 10.00）+ 同金额 supplier_id 决胜", func(t *testing.T) {
		seedSourcing(t, database, "s-r3", "o-r3")
		seedBids(t, database, "s-r3", [][3]string{
			{"b5", uuidN("1"), "2.10"}, {"b6", uuidN("2"), "10.00"}, {"b7", uuidN("3"), "2.10"},
		}, 10, 10, 10)
		actor := model.Actor{UserID: "sa1", Role: jwtx.RoleSales}
		detail, err := app.svc.GetSourcingDetail(context.Background(), actor, "s-r3")
		require.NoError(t, err)
		require.Len(t, detail.Bids, 3)
		require.Equal(t, uuidN("1"), detail.Bids[0].SupplierID, "2.10 排在 10.00 前（数值升序）")
		require.Equal(t, uuidN("3"), detail.Bids[1].SupplierID, "同金额 supplier_id ASC 决胜")
		require.Equal(t, uuidN("2"), detail.Bids[2].SupplierID)
	})

	t.Run("并发选定×取消：只有一个赢家", func(t *testing.T) {
		seedSourcing(t, database, "s-r4", "o-r4")
		seedBids(t, database, "s-r4", [][3]string{
			{"b8", uuidN("1"), "10.00"}, {"b9", uuidN("2"), "20.00"}, {"b10", uuidN("3"), "30.00"},
		}, 10, 10, 10)
		_, err := database.ExecContext(context.Background(),
			`UPDATE sourcing_requests SET deadline = NOW(3) - INTERVAL 1 MINUTE WHERE id = 's-r4'`)
		require.NoError(t, err)
		require.NoError(t, app.svc.RunDeadlineCycle(context.Background()))

		var wg sync.WaitGroup
		start := make(chan struct{})
		var selectErr, cancelErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, selectErr = app.svc.SelectSupplier(context.Background(), "sa1", "s-r4", model.SelectInput{
				SupplierID: uuidN("1"), SelectionSource: model.SelectionSourceTop3,
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			cancelErr = db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
				return app.svc.HandleOrderCancelled(context.Background(), tx, model.OrderCancelledEvent{EventID: "evt-c-r4", OrderID: "o-r4"})
			})
		}()
		close(start)
		wg.Wait()

		var st string
		require.NoError(t, database.QueryRowContext(context.Background(),
			`SELECT status FROM sourcing_requests WHERE id = 's-r4'`).Scan(&st))
		require.NoError(t, cancelErr, "取消事件必须完成；瞬态失败由 OB7 重试，不得静默停留")
		require.Equal(t, model.StatusCancelled, st, "两种锁顺序最终都必须取消")
		selectedOutbox := countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = 's-r4' AND event_type = 'SourcingSupplierSelected'`)
		cancelOutbox := countRows(t, database, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = 's-r4' AND event_type = 'SourcingCancelled'`)
		require.EqualValues(t, 1, cancelOutbox, "取消必须发 #33")
		if selectErr == nil {
			require.EqualValues(t, 1, selectedOutbox, "选定先胜 → #10 已发，随后被取消迁移")
		} else {
			require.ErrorIs(t, selectErr, apperr.ErrFailedPrecondition)
			require.EqualValues(t, 0, selectedOutbox, "取消先胜 → 选定不得发事件")
		}
	})
}

func TestConcurrentSameTargetSelection(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)
	seedSourcing(t, database, "s-select-twice", "o-select-twice")
	seedBids(t, database, "s-select-twice", [][3]string{
		{"b1", uuidN("1"), "10.00"}, {"b2", uuidN("2"), "20.00"}, {"b3", uuidN("3"), "30.00"},
	}, 10, 10, 10)
	_, err := database.ExecContext(context.Background(),
		`UPDATE sourcing_requests SET deadline = NOW(3) - INTERVAL 1 MINUTE WHERE id = 's-select-twice'`)
	require.NoError(t, err)
	require.NoError(t, app.svc.RunDeadlineCycle(context.Background()))

	start := make(chan struct{})
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := app.svc.SelectSupplier(context.Background(), "sa1", "s-select-twice", model.SelectInput{
				SupplierID: uuidN("1"), SelectionSource: model.SelectionSourceTop3,
			})
			errs <- err
		}()
	}
	close(start)
	for range 2 {
		require.NoError(t, <-errs, "同目标并发选定均应幂等成功")
	}
	require.EqualValues(t, 1, countRows(t, database,
		`SELECT COUNT(*) FROM outbox WHERE aggregate_id = 's-select-twice' AND event_type = 'SourcingSupplierSelected'`),
		"同目标并发选定只能产生一条 #10")
}

// uuidN 测试用合法 UUID。
func uuidN(n string) string {
	return "00000000-0000-0000-0000-00000000000" + n
}

// noopRevocation 恒未吊销（RevocationChecker 契约）。
type noopRevocation struct{}

func (noopRevocation) RevokedAt(context.Context, string) (time.Time, error) { return time.Time{}, nil }

// strP / intP 便捷指针。
func strP(v string) *string { return &v }
func intP(v int) *int       { return &v }

// probeBody GET 并返回响应体。
func probeBody(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(b)
}

// seedSourcing 播种 OPEN 寻源单与邀约（3 家，uuidN 合法 ID）。
func seedSourcing(t *testing.T, database *sql.DB, id, orderID string) {
	t.Helper()
	_, err := database.ExecContext(context.Background(), `
		INSERT INTO sourcing_requests (id, order_id, status, deadline, sales_id, categories, items, quality_standard, created_at, updated_at)
		VALUES (?, ?, 'OPEN', NOW(3) + INTERVAL 1 HOUR, 'sales-1', '["porcelain"]', '[]', 1, NOW(3), NOW(3))`, id, orderID)
	require.NoError(t, err)
	for _, u := range []string{uuidN("1"), uuidN("2"), uuidN("3")} {
		_, err := database.ExecContext(context.Background(),
			`INSERT INTO sourcing_invitations (sourcing_id, supplier_id, invited_at) VALUES (?, ?, NOW(3))`, id, u)
		require.NoError(t, err)
	}
}

// seedBids 播种报价（amount/lead 序列与 supplier 对齐）。
func seedBids(t *testing.T, database *sql.DB, sourcingID string, bids [][3]string, leads ...int) {
	t.Helper()
	for i, b := range bids {
		lead := 10
		if i < len(leads) {
			lead = leads[i]
		}
		_, err := database.ExecContext(context.Background(),
			`INSERT INTO bids (id, sourcing_id, supplier_id, quote_amount, quote_lead_days, updated_at, created_at) VALUES (?, ?, ?, ?, ?, NULL, NOW(3))`,
			b[0], sourcingID, b[1], b[2], lead)
		require.NoError(t, err)
	}
}

// --- REST / gRPC / 探针场景 ---

// TestRESTEndpointsAndProbes — §9.4 真实 HTTP 链 + 探针 + bufconn gRPC 白名单 + 413。
func TestRESTEndpointsAndProbes(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	Redis(t)
	app := newTestApp(t, database)

	testutil.PinGinTestMode()
	engine := handler.NewRouter(handler.Deps{
		ServiceName: "sourcing-svc", DB: database,
		JWTSecret: "itest-secret", Revocation: noopRevocation{},
		SourcingSvc: app.svc, SupplierSvc: app.svc, OpsSvc: app.svc,
	})

	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	grpcServer, _ := sourcinggrpc.NewServer(sourcinggrpc.ServerDeps{
		Stats: app.svc, Validator: validator, JWTSecret: "itest-secret",
	})
	h2cHandler := handler.NewServer(engine, grpcServer)

	srv := httptest.NewUnstartedServer(h2cHandler)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Start()
	t.Cleanup(srv.Close)

	tok := func(role string) string {
		tk, err := jwtx.GenerateAccessToken("sa1", role, 1, "itest-secret")
		require.NoError(t, err)
		return tk
	}

	t.Run("列表与详情归属 + 分页", func(t *testing.T) {
		seedSourcing(t, database, "s-http", "o-http")
		do := func(method, path, token string) *http.Response {
			req, _ := http.NewRequest(method, srv.URL+path, nil)
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			return resp
		}
		resp := do("GET", "/api/v1/sourcing", tok(jwtx.RoleAdmin))
		require.Equal(t, 200, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Contains(t, string(body), `"order_id":"o-http"`)

		resp = do("GET", "/api/v1/sourcing?page_size=200", tok(jwtx.RoleAdmin))
		require.Equal(t, 400, resp.StatusCode, "GC23 超限 400")

		resp = do("GET", "/api/v1/sourcing/s-http", tok(jwtx.RoleSupplier))
		require.Equal(t, 403, resp.StatusCode, "SUP 未受邀 403")

		resp = do("GET", "/api/v1/sourcing/suppliers/stats", tok(jwtx.RoleAdmin))
		require.Equal(t, 200, resp.StatusCode)
	})

	t.Run("gRPC 经真实 h2c 同端口可达（SC100 装配回归）", func(t *testing.T) {
		// 与 main 同款装配（handler.NewServer 分流 + Protocols h2c）：经真实 TCP 端口
		// 以 gRPC 客户端拨号，堵住「单测 bufconn 不覆盖同端口链路」的缺口（S18/S20）。
		conn, err := grpc.NewClient(srv.Listener.Addr().String(),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		client := sourcingv1.NewSourcingServiceClient(conn)

		ctx := metadata.AppendToOutgoingContext(context.Background(), grpcx.MDKeyCallerService, "gateway")
		tk, _ := jwtx.GenerateAccessToken("sa1", jwtx.RoleAdmin, 1, "itest-secret")
		ctx = metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyAuthorization, "Bearer "+tk)
		resp, err := client.GetSourcingStats(ctx, &sourcingv1.GetSourcingStatsRequest{})
		require.NoError(t, err, "GetSourcingStats 必须经同端口 h2c 可达")
		require.Zero(t, resp.SelectionRate)
	})

	t.Run("gRPC 白名单 + 角色 + 零分母（bufconn 完整链）", func(t *testing.T) {
		lis := bufconn.Listen(1 << 20)
		go func() { _ = grpcServer.Serve(lis) }()
		t.Cleanup(grpcServer.Stop)

		conn, err := grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		client := sourcingv1.NewSourcingServiceClient(conn)

		// 无 caller 头 → PermissionDenied（ServiceAuthInterceptor，被调白名单恰 [gateway]）
		_, err = client.GetSourcingStats(context.Background(), &sourcingv1.GetSourcingStatsRequest{})
		require.Equal(t, codes.PermissionDenied, status.Code(err))

		// gateway caller + admin token → OK（零分母取 0）
		ctx := metadata.AppendToOutgoingContext(context.Background(), grpcx.MDKeyCallerService, "gateway")
		tk, _ := jwtx.GenerateAccessToken("sa1", jwtx.RoleAdmin, 1, "itest-secret")
		ctx = metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyAuthorization, "Bearer "+tk)
		resp, err := client.GetSourcingStats(ctx, &sourcingv1.GetSourcingStatsRequest{})
		require.NoError(t, err)
		require.Zero(t, resp.AvgBidRate, "零分母取 0")
		require.Zero(t, resp.SelectionRate)
	})

	t.Run("探针：health/ready/metrics", func(t *testing.T) {
		probe := func(path string) int {
			resp, err := http.Get(srv.URL + path)
			require.NoError(t, err)
			defer resp.Body.Close()
			return resp.StatusCode
		}
		require.Equal(t, 200, probe("/health"))
		require.Equal(t, 200, probe("/ready"))
		body := probeBody(t, srv.URL+"/metrics")
		require.Contains(t, body, "http_request_duration_seconds")
	})
}

// TestBidUpsertUpdatedAt — S6「updated_at 仅值变化才更新」真库口径：
// 首次报价 NULL；同值重提交不刷新（仍 NULL）；金额 / 交期任一变化才写 NOW(3)；
// created_at 始终首次值。ODKU 赋值顺序（updated_at 先于新值覆盖）由此兑现。
func TestBidUpsertUpdatedAt(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	app := newTestApp(t, database)
	seedSourcing(t, database, "s-upd", "o-upd") // OPEN、deadline NOW+1h、邀约 uuidN(1..3)

	in := model.BidInput{QuoteAmount: "10.00", QuoteLeadDays: 15}
	first, err := app.svc.SubmitBid(context.Background(), uuidN("1"), "s-upd", in)
	require.NoError(t, err)
	require.Nil(t, first.UpdatedAt, "首次报价 updated_at 为 NULL")

	same, err := app.svc.SubmitBid(context.Background(), uuidN("1"), "s-upd", in)
	require.NoError(t, err)
	require.Nil(t, same.UpdatedAt, "同值重提交不得刷新 updated_at")
	require.Equal(t, first.CreatedAt, same.CreatedAt, "created_at 保持首次值")
	require.EqualValues(t, 1, countRows(t, database, `SELECT COUNT(*) FROM bids WHERE sourcing_id = 's-upd'`), "upsert 不追加新行")

	changed, err := app.svc.SubmitBid(context.Background(), uuidN("1"), "s-upd", model.BidInput{QuoteAmount: "9.50", QuoteLeadDays: 15})
	require.NoError(t, err)
	require.NotNil(t, changed.UpdatedAt, "金额变化必须刷新 updated_at")
	require.Equal(t, first.CreatedAt, changed.CreatedAt)

	leadChanged, err := app.svc.SubmitBid(context.Background(), uuidN("1"), "s-upd", model.BidInput{QuoteAmount: "9.50", QuoteLeadDays: 20})
	require.NoError(t, err)
	require.NotNil(t, leadChanged.UpdatedAt, "仅交期变化也必须刷新 updated_at")
	require.False(t, leadChanged.UpdatedAt.Before(*changed.UpdatedAt), "刷新时刻不得早于上一次修改")
}
