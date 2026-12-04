package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/require"
)

// anchored 把期望 SQL 锚定整串（sqlmock 默认子串匹配，谓词断言必须锚定）。
func anchored(s string) string {
	return `(?s)^` + regexp.QuoteMeta(s) + `$`
}

// casExpect 通用 CAS 断言：锚定 SQL + 参数 + affected rows → bool。
func casExpect(t *testing.T, s Store, mock sqlmock.Sqlmock, db *sql.DB,
	sqlStr string, args []driver.Value, rows int64, want bool,
	call func(ctx context.Context, tx *sql.Tx) (bool, error)) {
	t.Helper()
	tx := beginTx(t, db, mock)
	mock.ExpectExec(anchored(sqlStr)).WithArgs(args...).
		WillReturnResult(sqlmock.NewResult(0, rows))
	got, err := call(context.Background(), tx)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestStore_AdvanceOrderCAS — 主链推进 CAS（OR14）：SET status=目标态 + atColumn=NOW(3)
// + version+1；WHERE id + 前态 + version + cancel_requested_at IS NULL。
// affected=1 → true；非法前态 / version 不符 / 取消声明存在 / 重复终态由 MySQL
// 谓词判 affected=0 → false（真实语义归组件⑧）。atColumn 白名单外一律报错、不发 SQL。
func TestStore_AdvanceOrderCAS(t *testing.T) {
	cases := []struct {
		from     model.Status
		to       string
		atColumn string
	}{
		{model.StatusPending, "CONFIRMED", "confirmed_at"},
		{model.StatusConfirmed, "SOURCING", "sourcing_at"},
		{model.StatusSourcing, "SOURCING_REVIEW", "sourcing_review_at"},
		{model.StatusSupplierSelected, "IN_PRODUCTION", "production_at"},
		{model.StatusInProduction, "QC_PASSED", "qc_passed_at"},
		{model.StatusQcPassed, "SHIPPED", "shipped_at"},
		{model.StatusShipped, "COMPLETED", "completed_at"},
	}
	for _, c := range cases {
		for _, rows := range []int64{1, 0} {
			name := c.atColumn + "/rows=" + string(rune('0'+rows))
			t.Run(name, func(t *testing.T) {
				s, mock, db := newMockStore(t)
				q := `UPDATE orders SET status = ?, ` + c.atColumn + ` = NOW(3), version = version + 1 WHERE id = ? AND status = ? AND version = ? AND cancel_requested_at IS NULL`
				casExpect(t, s, mock, db, q,
					[]driver.Value{c.to, "o1", string(c.from), 3}, rows, rows == 1,
					func(ctx context.Context, tx *sql.Tx) (bool, error) {
						return s.AdvanceOrderTx(ctx, tx, "o1", c.from, 3, c.atColumn)
					})
			})
		}
	}
	t.Run("白名单外列拒绝且不发 SQL", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		for _, col := range []string{"cancelled_at", "supplier_selected_at", "id", "version; DROP TABLE orders"} {
			_, err := s.AdvanceOrderTx(context.Background(), tx, "o1", model.StatusPending, 0, col)
			require.Error(t, err, "column %q must be rejected", col)
		}
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// TestStore_OrderKeyUpdateCAS — 关键更新 CAS（OR14 / CR4⑥ / CR5 / OR15 / OR20③）：
// prepared_at 仅 PENDING；签章时间取传入值（CA timestamp 自愈不得用本地当前值）；
// 清空签章仅在取消声明存在时（取消编排内）；指派前置 CONFIRMED 至 IN_PRODUCTION 且未取消；
// 人工完结谓词含 shipped_at 30d 滞留。
func TestStore_OrderKeyUpdateCAS(t *testing.T) {
	signedAt := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	t.Run("MarkPreparedTx 命中 PENDING+version+无声明", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET prepared_at = NOW(3), version = version + 1 WHERE id = ? AND status = 'PENDING' AND version = ? AND cancel_requested_at IS NULL`,
			[]driver.Value{"o1", 2}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) { return s.MarkPreparedTx(ctx, tx, "o1", 2) })
	})
	t.Run("MarkPreparedTx 取消声明后 affected=0", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET prepared_at = NOW(3), version = version + 1 WHERE id = ? AND status = 'PENDING' AND version = ? AND cancel_requested_at IS NULL`,
			[]driver.Value{"o1", 2}, 0, false,
			func(ctx context.Context, tx *sql.Tx) (bool, error) { return s.MarkPreparedTx(ctx, tx, "o1", 2) })
	})
	t.Run("WriteContractSignedAtTx 时间取传入值", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET contract_signed_at = ?, version = version + 1 WHERE id = ? AND status = 'PENDING' AND version = ? AND cancel_requested_at IS NULL`,
			[]driver.Value{signedAt, "o1", 2}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.WriteContractSignedAtTx(ctx, tx, "o1", 2, signedAt)
			})
	})
	t.Run("ClearContractSignedAtTx 仅取消声明存在时", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(`UPDATE orders SET contract_signed_at = NULL WHERE id = ? AND cancel_requested_at IS NOT NULL`)).
			WithArgs("o1").WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, s.ClearContractSignedAtTx(context.Background(), tx, "o1"))
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("AssignInspectorTx 前置状态集 + 无声明", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET inspector_id = ?, version = version + 1 WHERE id = ? AND version = ? AND cancel_requested_at IS NULL AND status IN ('CONFIRMED','SOURCING','SOURCING_REVIEW','SUPPLIER_SELECTED','IN_PRODUCTION')`,
			[]driver.Value{"i1", "o1", 4}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.AssignInspectorTx(ctx, tx, "o1", 4, "i1")
			})
	})
	t.Run("TouchOrderTx 履约写入携带状态、版本及无取消守卫", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET version = version + 1 WHERE id = ? AND status = ? AND version = ? AND cancel_requested_at IS NULL`,
			[]driver.Value{"o1", "IN_PRODUCTION", 4}, 0, false,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.TouchOrderTx(ctx, tx, "o1", model.StatusInProduction, 4)
			})
	})
	t.Run("FinishStuckOrderTx 30d 滞留谓词", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET status = 'COMPLETED', completed_at = NOW(3), version = version + 1 WHERE id = ? AND status = 'SHIPPED' AND shipped_at < NOW(3) - INTERVAL 30 DAY AND version = ? AND cancel_requested_at IS NULL`,
			[]driver.Value{"o1", 7}, 0, false,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.FinishStuckOrderTx(ctx, tx, "o1", 7)
			})
	})
}

// TestStore_CancellationCAS — OR7：声明 CAS（无声明前置）成功后同事务插 RETRYING
// Saga 行；affected=0 不插行（重复声明由 service 转读复用）。终态 CAS 必须要求
// 声明存在（cancel_requested_at IS NOT NULL），先 CAS 后事件由 service 同事务编排。
func TestStore_CancellationCAS(t *testing.T) {
	t.Run("DeclareCancellationTx 命中 → CAS + 插 Saga", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(`UPDATE orders SET cancel_requested_at = NOW(3), version = version + 1 WHERE id = ? AND version = ? AND cancel_requested_at IS NULL`)).
			WithArgs("o1", 3).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(anchored(`INSERT INTO saga_compensations (id, order_id, action, payment_biz_no, reason, attempts, status, next_retry_at, created_at, updated_at) VALUES (?, ?, ?, '', NULL, 0, 'RETRYING', NULL, NOW(3), NOW(3))`)).
			WithArgs(sqlmock.AnyArg(), "o1", "cancel_pending").WillReturnResult(sqlmock.NewResult(1, 1))
		ok, err := s.DeclareCancellationTx(context.Background(), tx, "o1", 3, model.SagaCancelPending)
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("DeclareCancellationTx affected=0 → 不插 Saga", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(`UPDATE orders SET cancel_requested_at = NOW(3), version = version + 1 WHERE id = ? AND version = ? AND cancel_requested_at IS NULL`)).
			WithArgs("o1", 3).WillReturnResult(sqlmock.NewResult(0, 0))
		ok, err := s.DeclareCancellationTx(context.Background(), tx, "o1", 3, model.SagaCancelBeforeProduction)
		require.NoError(t, err)
		require.False(t, ok)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("FinalizeCancellationTx 要求声明存在", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET status = 'CANCELLED', cancelled_at = NOW(3), version = version + 1 WHERE id = ? AND version = ? AND cancel_requested_at IS NOT NULL`,
			[]driver.Value{"o1", 4}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.FinalizeCancellationTx(ctx, tx, "o1", 4)
			})
	})
}

// TestStore_SelectionCAS — EV1 / EV2：三列只在 supplier_selected_at IS NULL 时写、
// selected_at 取事件原值；SOURCING_REVIEW 正常推进带 OR14 取消守卫；SOURCING 先落
// 选定事实带取消守卫；CANCELLED 补历史为 EV2③ 特例（声明必然存在、不加取消守卫）；
// EV1 直跳要求已有选定事实（IS NOT NULL）且写 sourcing_review_at。
func TestStore_SelectionCAS(t *testing.T) {
	selectedAt := time.Date(2026, 11, 19, 16, 0, 0, 0, time.UTC)
	leadDays := 15
	t.Run("SaveSupplierSelectionTx SOURCING_REVIEW → SUPPLIER_SELECTED", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET status = 'SUPPLIER_SELECTED', supplier_id = ?, supplier_lead_days = ?, supplier_selected_at = ?, version = version + 1 WHERE id = ? AND status = 'SOURCING_REVIEW' AND version = ? AND cancel_requested_at IS NULL AND supplier_selected_at IS NULL`,
			[]driver.Value{"sup1", leadDays, selectedAt, "o1", 5}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.SaveSupplierSelectionTx(ctx, tx, "o1", 5, "sup1", &leadDays, selectedAt)
			})
	})
	t.Run("SaveSupplierSelectionTx 已有选定事实 affected=0（不覆盖）", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET status = 'SUPPLIER_SELECTED', supplier_id = ?, supplier_lead_days = ?, supplier_selected_at = ?, version = version + 1 WHERE id = ? AND status = 'SOURCING_REVIEW' AND version = ? AND cancel_requested_at IS NULL AND supplier_selected_at IS NULL`,
			[]driver.Value{"sup1", nil, selectedAt, "o1", 5}, 0, false,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.SaveSupplierSelectionTx(ctx, tx, "o1", 5, "sup1", nil, selectedAt)
			})
	})
	t.Run("PersistSelectionFactsTx SOURCING 先落事实（带取消守卫）", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET supplier_id = ?, supplier_lead_days = ?, supplier_selected_at = ?, version = version + 1 WHERE id = ? AND status = 'SOURCING' AND version = ? AND cancel_requested_at IS NULL AND supplier_selected_at IS NULL`,
			[]driver.Value{"sup1", leadDays, selectedAt, "o1", 4}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.PersistSelectionFactsTx(ctx, tx, "o1", model.StatusSourcing, 4, "sup1", &leadDays, selectedAt)
			})
	})
	t.Run("PersistSelectionFactsTx CANCELLED 补历史（EV2③ 无取消守卫）", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET supplier_id = ?, supplier_lead_days = ?, supplier_selected_at = ?, version = version + 1 WHERE id = ? AND status = 'CANCELLED' AND version = ? AND supplier_selected_at IS NULL`,
			[]driver.Value{"sup1", nil, selectedAt, "o1", 8}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.PersistSelectionFactsTx(ctx, tx, "o1", model.StatusCancelled, 8, "sup1", nil, selectedAt)
			})
	})
	t.Run("PersistSelectionFactsTx 其他前态拒绝", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		_, err := s.PersistSelectionFactsTx(context.Background(), tx, "o1", model.StatusShipped, 1, "sup1", nil, selectedAt)
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("AdvanceSourcingToSelectedTx EV1 直跳（已有选定事实）", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE orders SET status = 'SUPPLIER_SELECTED', sourcing_review_at = NOW(3), version = version + 1 WHERE id = ? AND status = 'SOURCING' AND version = ? AND cancel_requested_at IS NULL AND supplier_selected_at IS NOT NULL`,
			[]driver.Value{"o1", 4}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.AdvanceSourcingToSelectedTx(ctx, tx, "o1", 4)
			})
	})
}

// TestStore_SagaWriteCAS — OR13 双时钟分语句：next_retry_at 用 DB 侧
// DATE_ADD(NOW(3),退避)、updated_at 用注入 Clock 的 UTC 值，两条 UPDATE 同事务；
// 人工重放原子置 RETRYING/attempts=0/next_retry_at=NOW(3)，重复重放同结果。
func TestStore_SagaWriteCAS(t *testing.T) {
	clock := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	t.Run("MarkSagaAttemptTx 退避 DB 时钟 + updated_at 注入 Clock 分语句", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(`UPDATE saga_compensations SET attempts = ?, next_retry_at = DATE_ADD(NOW(3), INTERVAL ? MICROSECOND), reason = ? WHERE id = ?`)).
			WithArgs(3, int64(4_000_000), "refund timeout", "sg1").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(anchored(`UPDATE saga_compensations SET updated_at = ? WHERE id = ?`)).
			WithArgs(clock, "sg1").WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, s.MarkSagaAttemptTx(context.Background(), tx, "sg1", 3, 4*time.Second, "refund timeout", clock))
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("MarkSagaTerminalTx 置 SUCCEEDED 清 next_retry_at", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(`UPDATE saga_compensations SET status = ?, reason = ?, next_retry_at = NULL WHERE id = ?`)).
			WithArgs("SUCCEEDED", "", "sg1").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(anchored(`UPDATE saga_compensations SET updated_at = ? WHERE id = ?`)).
			WithArgs(clock, "sg1").WillReturnResult(sqlmock.NewResult(0, 1))
		require.NoError(t, s.MarkSagaTerminalTx(context.Background(), tx, "sg1", model.SagaSucceeded, "", clock))
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("ReplaySagaTx 命中 → RETRYING/attempts=0/NOW(3) + 显式 updated_at", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpectTwo(t, s, mock, db,
			`UPDATE saga_compensations SET status = 'RETRYING', attempts = 0, next_retry_at = NOW(3) WHERE id = ?`,
			[]driver.Value{"sg1"},
			`UPDATE saga_compensations SET updated_at = ? WHERE id = ?`,
			[]driver.Value{clock, "sg1"}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.ReplaySagaTx(ctx, tx, "sg1", clock)
			})
	})
	t.Run("ReplaySagaTx 未命中 → false（不发第二条）", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		tx := beginTx(t, db, mock)
		mock.ExpectExec(anchored(`UPDATE saga_compensations SET status = 'RETRYING', attempts = 0, next_retry_at = NOW(3) WHERE id = ?`)).
			WithArgs("nope").WillReturnResult(sqlmock.NewResult(0, 0))
		ok, err := s.ReplaySagaTx(context.Background(), tx, "nope", clock)
		require.NoError(t, err)
		require.False(t, ok)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// casExpectTwo 两条 UPDATE 的 CAS 断言（第一条 affected 决胜，第二条仅命中后执行）。
func casExpectTwo(t *testing.T, s Store, mock sqlmock.Sqlmock, db *sql.DB,
	sql1 string, args1 []driver.Value, sql2 string, args2 []driver.Value, rows int64, want bool,
	call func(ctx context.Context, tx *sql.Tx) (bool, error)) {
	t.Helper()
	tx := beginTx(t, db, mock)
	mock.ExpectExec(anchored(sql1)).WithArgs(args1...).WillReturnResult(sqlmock.NewResult(0, rows))
	if rows > 0 {
		mock.ExpectExec(anchored(sql2)).WithArgs(args2...).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	got, err := call(context.Background(), tx)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestStore_MediaCAS — FF8 / GC29a：首次判定才写 judged_at（重复回流不再扣减）；
// 已认领行拒绝判定；24h 清理 CAS 认领（崩溃认领超 5min 可重认）。
func TestStore_MediaCAS(t *testing.T) {
	judgedAt := time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC)
	t.Run("JudgeMediaTx 首次判定 → true", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE order_media SET usable = ?, judged_at = ? WHERE object_key = ? AND judged_at IS NULL AND cleanup_claimed_at IS NULL`,
			[]driver.Value{true, judgedAt, "order-media/o1/x.pdf"}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.JudgeMediaTx(ctx, tx, "order-media/o1/x.pdf", true, judgedAt)
			})
	})
	t.Run("JudgeMediaTx 重复回流 / 已认领 → false", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE order_media SET usable = ?, judged_at = ? WHERE object_key = ? AND judged_at IS NULL AND cleanup_claimed_at IS NULL`,
			[]driver.Value{false, judgedAt, "order-media/o1/x.pdf"}, 0, false,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.JudgeMediaTx(ctx, tx, "order-media/o1/x.pdf", false, judgedAt)
			})
	})
	t.Run("ClaimMediaCleanupTx 24h 未回流 + 5min 重认谓词", func(t *testing.T) {
		s, mock, db := newMockStore(t)
		casExpect(t, s, mock, db,
			`UPDATE order_media SET cleanup_claimed_at = NOW(3) WHERE object_key = ? AND usable = 0 AND judged_at IS NULL AND created_at < NOW(3) - INTERVAL 24 HOUR AND (cleanup_claimed_at IS NULL OR cleanup_claimed_at < NOW(3) - INTERVAL 5 MINUTE)`,
			[]driver.Value{"order-media/o1/x.pdf"}, 1, true,
			func(ctx context.Context, tx *sql.Tx) (bool, error) {
				return s.ClaimMediaCleanupTx(ctx, tx, "order-media/o1/x.pdf")
			})
	})
}
