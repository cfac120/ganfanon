package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_DuplicateClassification — MySQL 1062 按索引名映射为四个业务 sentinel，
// 且原始 *mysql.MySQLError 可经 errors.Is 追溯；非 1062 不做分类（PAY5 ③ 的 UNIQUE 冲突按索引分工）。
func TestStore_DuplicateClassification(t *testing.T) {
	newTxRecord := func() *model.Transaction {
		return &model.Transaction{
			BizNo: "o1-DEPOSIT-1", Seq: 1, PaymentNo: "PAY2026110400000000001",
			OrderID: "o1", Amount: "100.00", CurrencyCode: "USD",
			PaymentType: model.PaymentTypeDeposit, PaymentMethod: model.PaymentMethodAlipay,
			ExpireAt: time.Now(), CreatedAt: time.Now(),
		}
	}
	cases := []struct {
		name   string
		key    string
		sqlRe  string
		want   error
		insert func(ctx context.Context, tx *sql.Tx, s Store) error
	}{
		{
			name:  "biz_no 冲突 → ErrDuplicateBizNo",
			key:   "transactions.uk_transactions_biz_no",
			sqlRe: "INSERT INTO transactions",
			want:  ErrDuplicateBizNo,
			insert: func(ctx context.Context, tx *sql.Tx, s Store) error {
				return s.InsertTransaction(ctx, tx, newTxRecord())
			},
		},
		{
			name:  "payment_no 冲突 → ErrDuplicatePaymentNo",
			key:   "transactions.uk_transactions_payment_no",
			sqlRe: "INSERT INTO transactions",
			want:  ErrDuplicatePaymentNo,
			insert: func(ctx context.Context, tx *sql.Tx, s Store) error {
				return s.InsertTransaction(ctx, tx, newTxRecord())
			},
		},
		{
			name:  "组合 (order_id,payment_type,seq) 冲突 → ErrDuplicateSeq",
			key:   "transactions.uk_transactions_order_type_seq",
			sqlRe: "INSERT INTO transactions",
			want:  ErrDuplicateSeq,
			insert: func(ctx context.Context, tx *sql.Tx, s Store) error {
				return s.InsertTransaction(ctx, tx, newTxRecord())
			},
		},
		{
			name:  "refund_no 冲突 → ErrDuplicateRefundNo",
			key:   "refunds.uk_refunds_refund_no",
			sqlRe: "INSERT INTO refunds",
			want:  ErrDuplicateRefundNo,
			insert: func(ctx context.Context, tx *sql.Tx, s Store) error {
				return s.InsertRefund(ctx, tx, &model.Refund{
					RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1",
					Amount: "100.00", CreatedAt: time.Now(),
				})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			orig := &mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'x' for key '" + tc.key + "'"}
			mock.ExpectBegin()
			tx, err := db.Begin()
			require.NoError(t, err)
			mock.ExpectExec(tc.sqlRe).WillReturnError(orig)

			err = tc.insert(context.Background(), tx, NewMySQLStore(db))
			require.Error(t, err)
			assert.Truef(t, errors.Is(err, tc.want), "期望 %v,实际 %v", tc.want, err)
			assert.Truef(t, errors.Is(err, orig), "原始 MySQLError 应可追溯,实际 %v", err)
			require.NoError(t, mock.ExpectationsWereMet(), "全部 sqlmock 期望必须被消费")
		})
	}

	t.Run("非 1062 错误不分类且原样可追溯", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		orig := &mysql.MySQLError{Number: 1054, Message: "Unknown column 'foo' in 'field list'"}
		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)
		mock.ExpectExec("INSERT INTO transactions").WillReturnError(orig)

		err = NewMySQLStore(db).InsertTransaction(context.Background(), tx, newTxRecord())
		require.Error(t, err)
		assert.False(t, errors.Is(err, ErrDuplicateBizNo))
		assert.False(t, errors.Is(err, ErrDuplicateSeq))
		assert.True(t, errors.Is(err, orig))
		require.NoError(t, mock.ExpectationsWereMet(), "全部 sqlmock 期望必须被消费")
	})
}
