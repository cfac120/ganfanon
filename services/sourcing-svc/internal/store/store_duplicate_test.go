package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInsertSourcing_UsesDatabaseClock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)

	const q = `INSERT INTO sourcing_requests (` + sourcingRequestColumns + `) VALUES (?, ?, ?, DATE_ADD(NOW(3), INTERVAL ? MICROSECOND), ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, NOW(3), NOW(3))`
	mock.ExpectExec(regexp.QuoteMeta(q)).
		WithArgs("s-clock", "o-clock", model.StatusOpen, (72 * time.Hour).Microseconds(),
			nil, nil, []byte(`["porcelain"]`), []byte(`[]`), 1, nil, nil, 0, nil, nil).
		WillReturnResult(sqlmock.NewResult(1, 1))

	appTime := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	row := &model.SourcingRequest{
		ID: "s-clock", OrderID: "o-clock", Status: model.StatusOpen,
		Categories: []string{model.MaterialPorcelain}, Items: []model.SourcingItem{}, QualityStandard: 1,
		CreatedAt: appTime, UpdatedAt: appTime, Deadline: appTime.Add(72 * time.Hour),
	}
	require.NoError(t, NewMySQLStore(db).InsertSourcingTx(context.Background(), tx, row, 72*time.Hour))
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestStore_DuplicateClassification — MySQL 1062 按索引名映射为两个业务 sentinel，
// 且原始 *mysql.MySQLError 可经 errors.Is 追溯；非 1062 / 未知索引不做分类
// （S2 业务幂等靠 UNIQUE(order_id) 兜底、S6 upsert 靠 UNIQUE(sourcing_id,supplier_id) 兜底）。
func TestStore_DuplicateClassification(t *testing.T) {
	newSourcing := func() *model.SourcingRequest {
		return &model.SourcingRequest{
			ID: "s1", OrderID: "o1", Status: model.StatusOpen,
			Deadline: time.Now().Add(time.Hour), Categories: []string{model.MaterialPorcelain},
			Items:           []model.SourcingItem{{ProductName: "p", Spec: "s", Qty: 1}},
			QualityStandard: model.QualitySGS, CreatedAt: time.Now(), UpdatedAt: time.Now(),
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
			name:  "sourcing_requests uk_order_id 冲突 → ErrDuplicateOrderID",
			key:   "sourcing_requests.uk_order_id",
			sqlRe: "INSERT INTO sourcing_requests",
			want:  ErrDuplicateOrderID,
			insert: func(ctx context.Context, tx *sql.Tx, s Store) error {
				return s.InsertSourcingTx(ctx, tx, newSourcing(), 72*time.Hour)
			},
		},
		{
			name:  "bids uk_sourcing_supplier 冲突 → ErrDuplicateBid",
			key:   "bids.uk_sourcing_supplier",
			sqlRe: "INSERT INTO bids",
			want:  ErrDuplicateBid,
			insert: func(ctx context.Context, tx *sql.Tx, s Store) error {
				_, err := s.UpsertBidTx(ctx, tx, &model.Bid{
					ID: "b1", SourcingID: "s1", SupplierID: "u1",
					QuoteAmount: "10.00", QuoteLeadDays: 15,
				})
				return err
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

	t.Run("其他 1062（如 PK 冲突）不分类且原样可追溯", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		orig := &mysql.MySQLError{Number: 1062, Message: "Duplicate entry 's1' for key 'PRIMARY'"}
		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)
		mock.ExpectExec("INSERT INTO sourcing_requests").WillReturnError(orig)

		err = NewMySQLStore(db).InsertSourcingTx(context.Background(), tx, newSourcing(), 72*time.Hour)
		require.Error(t, err)
		assert.False(t, errors.Is(err, ErrDuplicateOrderID))
		assert.False(t, errors.Is(err, ErrDuplicateBid))
		assert.True(t, errors.Is(err, orig))
		require.NoError(t, mock.ExpectationsWereMet(), "全部 sqlmock 期望必须被消费")
	})

	t.Run("非 1062 错误不分类且原样可追溯", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		orig := &mysql.MySQLError{Number: 1054, Message: "Unknown column 'foo' in 'field list'"}
		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)
		mock.ExpectExec("INSERT INTO sourcing_requests").WillReturnError(orig)

		err = NewMySQLStore(db).InsertSourcingTx(context.Background(), tx, newSourcing(), 72*time.Hour)
		require.Error(t, err)
		assert.False(t, errors.Is(err, ErrDuplicateOrderID))
		assert.True(t, errors.Is(err, orig))
		require.NoError(t, mock.ExpectationsWereMet(), "全部 sqlmock 期望必须被消费")
	})
}
