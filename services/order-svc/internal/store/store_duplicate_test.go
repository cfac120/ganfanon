package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newMockStore 构造 sqlmock 驱动的 store（单元测试不启容器；真实 MySQL 语义归组件⑧）。
func newMockStore(t *testing.T) (Store, sqlmock.Sqlmock, *sql.DB) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return NewMySQLStore(db), mock, db
}

// beginTx 开启 sqlmock 事务（Tx 写方法只使用调用方事务）。
func beginTx(t *testing.T, db *sql.DB, mock sqlmock.Sqlmock) *sql.Tx {
	t.Helper()
	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)
	return tx
}

func dup1062(key string) *mysql.MySQLError {
	return &mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'x' for key '" + key + "'"}
}

// TestClassifyMySQLDuplicate — 1062 按索引名映射为业务 sentinel（O1 / OR16 / OR18 /
// PAY17 / OR13 / FF7），原始 *mysql.MySQLError 经 errors.As 可追溯；
// 非 1062 / 未知键名原样返回，不得伪装成业务冲突。
func TestClassifyMySQLDuplicate(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		sentinel error // nil = 不分类、原样返回
	}{
		{"orders.uk_idempotency_key", dup1062("orders.uk_idempotency_key"), ErrDuplicateIdempotencyKey},
		{"orders.uk_order_no", dup1062("orders.uk_order_no"), ErrDuplicateOrderNo},
		{"order_payments.PRIMARY", dup1062("order_payments.PRIMARY"), ErrDuplicatePaymentPK},
		{"order_payments.uk_biz_no", dup1062("order_payments.uk_biz_no"), ErrDuplicatePaymentBizNo},
		{"saga_compensations.uk_order_action_biz", dup1062("saga_compensations.uk_order_action_biz"), ErrDuplicateSaga},
		{"shipping.PRIMARY", dup1062("shipping.PRIMARY"), ErrDuplicateShipping},
		{"未知键名不分类", dup1062("orders.some_unknown_key"), nil},
		{"非 1062 不分类", &mysql.MySQLError{Number: 1146, Message: "Table 'order_db.nope' doesn't exist"}, nil},
		{"普通错误不分类", errors.New("connection refused"), nil},
		{"包装后的 1062 仍可分类", fmt.Errorf("insert order: %w", dup1062("orders.uk_order_no")), ErrDuplicateOrderNo},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := classifyMySQLDuplicate(c.err)
			if c.sentinel == nil {
				require.Equal(t, c.err, got, "非业务冲突必须原样返回")
				return
			}
			require.ErrorIs(t, got, c.sentinel)
			var me *mysql.MySQLError
			require.ErrorAs(t, got, &me, "原始 MySQL 错误必须保留")
			assert.Equal(t, uint16(1062), me.Number)
		})
	}
}

// TestStore_InsertDuplicateClassification — 写路径把 1062 分类为业务 sentinel：
// service 据此转读（OR16）/ 同连接续取（OR18）/ 复用台账行（PAY17）/ 复用 Saga 行（OR13）/
// 重读订舱内容（FF7）。
func TestStore_InsertDuplicateClassification(t *testing.T) {
	now := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	newOrder := func() *model.Order {
		return &model.Order{
			ID: "o1", OrderNo: "ORD-20261120-1", Status: model.StatusPending,
			QualityStandard: 1, CustomerName: "c", SalesName: "s", DeliveryAddress: "addr",
			IdempotencyKey: "k1", CustomerID: "u1", RegionID: 1, CurrencyCode: "USD",
			TotalAmount: "100.00", CouponAmount: "0.00", CreatedAt: now,
		}
	}
	cases := []struct {
		name     string
		key      string
		sqlRe    string
		sentinel error
		call     func(ctx context.Context, s Store, tx *sql.Tx) error
	}{
		{
			name: "orders 幂等键冲突 → ErrDuplicateIdempotencyKey（OR16 转读）",
			key:  "orders.uk_idempotency_key", sqlRe: "INSERT INTO orders",
			sentinel: ErrDuplicateIdempotencyKey,
			call: func(ctx context.Context, s Store, tx *sql.Tx) error {
				return s.InsertOrderWithItemsTx(ctx, tx, newOrder(), []model.OrderItem{{
					ID: "i1", OrderID: "o1", SkuID: "sku1", ProductID: "p1", ProductName: "n",
					Spec: "s", Category: "porcelain", Pattern: "pt", Qty: 10, OriginalPrice: "10.00", CreatedAt: now,
				}})
			},
		},
		{
			name: "orders 单号冲突 → ErrDuplicateOrderNo（OR18 同连接续取）",
			key:  "orders.uk_order_no", sqlRe: "INSERT INTO orders",
			sentinel: ErrDuplicateOrderNo,
			call: func(ctx context.Context, s Store, tx *sql.Tx) error {
				return s.InsertOrderWithItemsTx(ctx, tx, newOrder(), nil)
			},
		},
		{
			name: "台账 PK 冲突 → ErrDuplicatePaymentPK（OR16 续跑复用行）",
			key:  "order_payments.PRIMARY", sqlRe: "INSERT INTO order_payments",
			sentinel: ErrDuplicatePaymentPK,
			call: func(ctx context.Context, s Store, tx *sql.Tx) error {
				return s.InsertPaymentTx(ctx, tx, model.PaymentRef{
					OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1,
					BizNo: "o1-DEPOSIT-1", Status: model.PaymentInit, CreatedAt: now,
				})
			},
		},
		{
			name: "台账 biz_no 冲突 → ErrDuplicatePaymentBizNo",
			key:  "order_payments.uk_biz_no", sqlRe: "INSERT INTO order_payments",
			sentinel: ErrDuplicatePaymentBizNo,
			call: func(ctx context.Context, s Store, tx *sql.Tx) error {
				return s.InsertPaymentTx(ctx, tx, model.PaymentRef{
					OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 2,
					BizNo: "o1-DEPOSIT-1", Status: model.PaymentInit, CreatedAt: now,
				})
			},
		},
		{
			name: "Saga 唯一键冲突 → ErrDuplicateSaga（OR13 复用既有行）",
			key:  "saga_compensations.uk_order_action_biz", sqlRe: "INSERT INTO saga_compensations",
			sentinel: ErrDuplicateSaga,
			call: func(ctx context.Context, s Store, tx *sql.Tx) error {
				return s.UpsertSagaTx(ctx, tx, model.SagaCompensation{
					ID: "sg1", OrderID: "o1", Action: model.SagaCancelPending,
					Status: model.SagaRetrying, CreatedAt: now, UpdatedAt: now,
				})
			},
		},
		{
			name: "shipping PK 冲突 → ErrDuplicateShipping（FF7 并发订舱重读）",
			key:  "shipping.PRIMARY", sqlRe: "INSERT INTO shipping",
			sentinel: ErrDuplicateShipping,
			call: func(ctx context.Context, s Store, tx *sql.Tx) error {
				return s.InsertShippingTx(ctx, tx, model.Shipping{
					OrderID: "o1", VesselName: "v", VoyageNo: "voy", ContainerNo: "c",
					Etd: now, CreatedAt: now,
				})
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, mock, db := newMockStore(t)
			tx := beginTx(t, db, mock)
			mock.ExpectExec(c.sqlRe).WillReturnError(dup1062(c.key))

			err := c.call(context.Background(), s, tx)
			require.ErrorIs(t, err, c.sentinel)
			var me *mysql.MySQLError
			require.ErrorAs(t, err, &me)
			assert.Equal(t, uint16(1062), me.Number)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// TestStore_InsertNonDuplicateErrorPreserved — 非 1062 的 DB 错误原样上抛，
// 不得被吞成业务未命中或伪装冲突（错误处理维度）。
func TestStore_InsertNonDuplicateErrorPreserved(t *testing.T) {
	s, mock, db := newMockStore(t)
	tx := beginTx(t, db, mock)
	orig := &mysql.MySQLError{Number: 1146, Message: "Table 'order_db.orders' doesn't exist"}
	mock.ExpectExec("INSERT INTO orders").WillReturnError(orig)

	err := s.InsertOrderWithItemsTx(context.Background(), tx, &model.Order{ID: "o1"}, nil)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrDuplicateIdempotencyKey)
	assert.NotErrorIs(t, err, ErrDuplicateOrderNo)
	var me *mysql.MySQLError
	require.ErrorAs(t, err, &me)
	assert.Equal(t, uint16(1146), me.Number)
	require.NoError(t, mock.ExpectationsWereMet())
}
