package store

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/require"
)

func TestUpdatePaymentByBizNoTxCAS(t *testing.T) {
	t.Run("nil payment_no 保留原值且检查命中", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)
		mock.ExpectExec(regexp.QuoteMeta(`UPDATE order_payments SET payment_no = COALESCE(?, payment_no), status = ? WHERE biz_no = ? AND status IN ('INIT', 'FAILED', 'SUCCESS')`)).
			WithArgs(nil, model.PaymentSuccess, "biz-1").WillReturnResult(sqlmock.NewResult(0, 1))
		s := NewMySQLStore(db)
		require.NoError(t, s.UpdatePaymentByBizNoTx(context.Background(), tx, model.PaymentRef{BizNo: "biz-1", Status: model.PaymentSuccess}))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("同值零 affected 幂等成功", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)
		mock.ExpectExec(`UPDATE order_payments`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT status FROM order_payments`).WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("SUCCESS"))
		s := NewMySQLStore(db)
		require.NoError(t, s.UpdatePaymentByBizNoTx(context.Background(), tx, model.PaymentRef{BizNo: "biz-same", Status: model.PaymentSuccess}))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("非法出边不执行 SQL", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)
		s := NewMySQLStore(db)
		require.Error(t, s.UpdatePaymentByBizNoTx(context.Background(), tx, model.PaymentRef{BizNo: "biz-1", Status: model.PaymentInProgress}))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("零命中上抛", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)
		mock.ExpectExec(`UPDATE order_payments`).WillReturnResult(sqlmock.NewResult(0, 0))
		s := NewMySQLStore(db)
		require.Error(t, s.UpdatePaymentByBizNoTx(context.Background(), tx, model.PaymentRef{BizNo: "missing", Status: model.PaymentClosed}))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
