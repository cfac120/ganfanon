package store

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const seqInsertSQL = "INSERT INTO order_seq (`date`, seq) VALUES (?, 1) ON DUPLICATE KEY UPDATE seq = LAST_INSERT_ID(seq + 1)"

// TestStore_NextDBSequenceTx — OR18 DB 降级序号：同一 tx 连接执行
// INSERT ... ON DUPLICATE KEY UPDATE seq=LAST_INSERT_ID(seq+1)；
// RowsAffected=1（首插）必须同连接显式 SELECT seq 回读（不得直接返回常量）；
// RowsAffected=2（既有行递增）才同连接 SELECT LAST_INSERT_ID()；
// 其他 affected / 错误显式上抛。真实并发争用归组件⑧。
func TestStore_NextDBSequenceTx(t *testing.T) {
	t.Run("首插 RowsAffected=1 → 同连接显式回读 seq", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(seqInsertSQL)).WithArgs("20261121").
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery(anchored("SELECT seq FROM order_seq WHERE `date` = ?")).
			WithArgs("20261121").WillReturnRows(sqlmock.NewRows([]string{"seq"}).AddRow(1))
		seq, err := s.NextDBSequenceTx(context.Background(), tx, "20261121")
		require.NoError(t, err)
		assert.Equal(t, uint64(1), seq)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("既有行 RowsAffected=2 → 同连接 LAST_INSERT_ID", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(seqInsertSQL)).WithArgs("20261121").
			WillReturnResult(sqlmock.NewResult(42, 2))
		mock.ExpectQuery(anchored("SELECT LAST_INSERT_ID()")).
			WillReturnRows(sqlmock.NewRows([]string{"LAST_INSERT_ID()"}).AddRow(42))
		seq, err := s.NextDBSequenceTx(context.Background(), tx, "20261121")
		require.NoError(t, err)
		assert.Equal(t, uint64(42), seq)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("首插回读值以 DB 为准（并发下可能已被递增，撞号由 OR18 续取兜底）", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(seqInsertSQL)).WithArgs("20261121").
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery(anchored("SELECT seq FROM order_seq WHERE `date` = ?")).
			WithArgs("20261121").WillReturnRows(sqlmock.NewRows([]string{"seq"}).AddRow(2))
		seq, err := s.NextDBSequenceTx(context.Background(), tx, "20261121")
		require.NoError(t, err)
		assert.Equal(t, uint64(2), seq, "回读值是权威，不得返回常量 1")
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("RowsAffected=0 异常 → 报错", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(seqInsertSQL)).WithArgs("20261121").
			WillReturnResult(sqlmock.NewResult(0, 0))
		_, err := s.NextDBSequenceTx(context.Background(), tx, "20261121")
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("INSERT 错误上抛", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(seqInsertSQL)).WithArgs("20261121").
			WillReturnError(errors.New("lock wait timeout"))
		_, err := s.NextDBSequenceTx(context.Background(), tx, "20261121")
		require.ErrorContains(t, err, "lock wait timeout")
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("回读错误上抛", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(seqInsertSQL)).WithArgs("20261121").
			WillReturnResult(sqlmock.NewResult(42, 2))
		mock.ExpectQuery(anchored("SELECT LAST_INSERT_ID()")).
			WillReturnError(errors.New("connection lost"))
		_, err := s.NextDBSequenceTx(context.Background(), tx, "20261121")
		require.ErrorContains(t, err, "connection lost")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
