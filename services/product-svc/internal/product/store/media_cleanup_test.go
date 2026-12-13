package store

import (
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

// TestListMediaCleanupCandidates_Predicate 锁 24h 未回流清理候选谓词（PR5 任务 C / §9.2 该行）：
// usable=0 + judged_at IS NULL + created_at 超 24h + 认领超 5min 可重认，ORDER BY created_at ASC LIMIT。
// 已判定行（含失败判定 usable=0）因 judged_at IS NULL 守卫被排除，保留供 GC29a 重复回流幂等与审计追溯。
func TestListMediaCleanupCandidates_Predicate(t *testing.T) {
	s, _, mock := newTestStore(t)
	q := regexp.QuoteMeta("SELECT " + mediaCols + " FROM media WHERE usable = 0 AND judged_at IS NULL" +
		" AND created_at < NOW(3) - INTERVAL 24 HOUR" +
		" AND (cleanup_claimed_at IS NULL OR cleanup_claimed_at < NOW(3) - INTERVAL 5 MINUTE)" +
		" ORDER BY created_at ASC LIMIT ?")

	mock.ExpectQuery(q).WithArgs(100).
		WillReturnRows(sqlmock.NewRows(mediaTestCols))
	got, err := s.ListMediaCleanupCandidates(t.Context(), 100)
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestClaimMediaCleanupTx_CAS 锁清理认领 CAS：与候选查询同谓词；affected=1 = 本轮认领成功，
// affected=0 = 已被其他副本认领（未超 5min）或已不再是候选（已判定 / 未超 24h / usable=1）。
func TestClaimMediaCleanupTx_CAS(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	q := regexp.QuoteMeta("UPDATE media SET cleanup_claimed_at = NOW(3) WHERE object_key = ? AND usable = 0 AND judged_at IS NULL" +
		" AND created_at < NOW(3) - INTERVAL 24 HOUR" +
		" AND (cleanup_claimed_at IS NULL OR cleanup_claimed_at < NOW(3) - INTERVAL 5 MINUTE)")

	mock.ExpectExec(q).WithArgs("k-1").WillReturnResult(sqlmock.NewResult(0, 1))
	claimed, err := s.ClaimMediaCleanupTx(t.Context(), tx, "k-1")
	require.NoError(t, err)
	require.True(t, claimed)

	mock.ExpectExec(q).WithArgs("k-1").WillReturnResult(sqlmock.NewResult(0, 0))
	claimed, err = s.ClaimMediaCleanupTx(t.Context(), tx, "k-1")
	require.NoError(t, err)
	require.False(t, claimed, "已被认领且未超 5min → 本轮跳过，避免多副本重复删除")
}

// TestClearMediaCleanupClaimTx 锁「对象删除失败保留登记行并清空本次认领待下轮重试」。
func TestClearMediaCleanupClaimTx(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	mock.ExpectExec(regexp.QuoteMeta("UPDATE media SET cleanup_claimed_at = NULL WHERE object_key = ?")).
		WithArgs("k-1").WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, s.ClearMediaCleanupClaimTx(t.Context(), tx, "k-1"))
}
