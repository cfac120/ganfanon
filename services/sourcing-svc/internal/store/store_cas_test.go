package store

import (
	"context"
	"database/sql"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/stretchr/testify/require"
)

// TestStore_CASAffectedRows — 状态迁移的条件更新以 affected rows 决胜（S7 / S12 / S14 / S17）：
// 首次命中为 true、再次为 false；WHERE 谓词只匹配各自合法来源态。
// SaveCancellationTx 保留 supplier_id（SET 不含 supplier_id，S14 / S17 任何路径不得清除）；
// #8 提醒 CAS 为完整条件（id + status='OPEN' + notified IS NULL + deadline 窗口，S7）。
func TestStore_CASAffectedRows(t *testing.T) {
	cases := []struct {
		name  string
		sqlRe string
		rows  int64
		want  bool
		call  func(ctx context.Context, s Store, tx *sql.Tx) (bool, error)
	}{
		{
			name:  "SaveSelectionTx 首次命中 UNDER_REVIEW → true",
			sqlRe: regexp.QuoteMeta("UPDATE sourcing_requests SET supplier_id = ?, selection_source = ?, selected_at = NOW(3), status = 'SUPPLIER_SELECTED', updated_at = NOW(3) WHERE id = ? AND status = 'UNDER_REVIEW'"),
			rows:  1,
			want:  true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.SaveSelectionTx(ctx, tx, "s1", "u1", model.SelectionSourceTop3)
			},
		},
		{
			name:  "SaveSelectionTx 非 UNDER_REVIEW 不命中（rows=0）→ false",
			sqlRe: regexp.QuoteMeta("UPDATE sourcing_requests SET supplier_id = ?, selection_source = ?, selected_at = NOW(3), status = 'SUPPLIER_SELECTED', updated_at = NOW(3) WHERE id = ? AND status = 'UNDER_REVIEW'"),
			rows:  0,
			want:  false,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.SaveSelectionTx(ctx, tx, "s1", "u1", model.SelectionSourceTop3)
			},
		},
		{
			name:  "SaveCancellationTx 首次命中三个非终态 → true（SET 不含 supplier_id，保留中标方）",
			sqlRe: regexp.QuoteMeta("UPDATE sourcing_requests SET status = 'CANCELLED', cancelled_at = NOW(3), updated_at = NOW(3) WHERE id = ? AND status IN ('OPEN','UNDER_REVIEW','SUPPLIER_SELECTED')"),
			rows:  1,
			want:  true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.SaveCancellationTx(ctx, tx, "s1")
			},
		},
		{
			name:  "SaveCancellationTx CANCELLED 无出边（rows=0）→ false",
			sqlRe: regexp.QuoteMeta("UPDATE sourcing_requests SET status = 'CANCELLED', cancelled_at = NOW(3), updated_at = NOW(3) WHERE id = ? AND status IN ('OPEN','UNDER_REVIEW','SUPPLIER_SELECTED')"),
			rows:  0,
			want:  false,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.SaveCancellationTx(ctx, tx, "s1")
			},
		},
		{
			name:  "MarkQuoteDeadlineNotifiedTx 完整条件 CAS 命中（rows=1）→ true",
			sqlRe: regexp.QuoteMeta("UPDATE sourcing_requests SET quote_deadline_notified_at = NOW(3), updated_at = NOW(3) WHERE id = ? AND status = 'OPEN' AND quote_deadline_notified_at IS NULL AND deadline BETWEEN NOW(3) AND DATE_ADD(NOW(3), INTERVAL 2 HOUR)"),
			rows:  1,
			want:  true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.MarkQuoteDeadlineNotifiedTx(ctx, tx, "s1")
			},
		},
		{
			name:  "MarkQuoteDeadlineNotifiedTx 条件不满足（rows=0）→ false（#8 不写事件）",
			sqlRe: regexp.QuoteMeta("UPDATE sourcing_requests SET quote_deadline_notified_at = NOW(3), updated_at = NOW(3) WHERE id = ? AND status = 'OPEN' AND quote_deadline_notified_at IS NULL AND deadline BETWEEN NOW(3) AND DATE_ADD(NOW(3), INTERVAL 2 HOUR)"),
			rows:  0,
			want:  false,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.MarkQuoteDeadlineNotifiedTx(ctx, tx, "s1")
			},
		},
		{
			name:  "SaveReviewResultTx 截止事务 CAS 命中 OPEN 且已到期（rows=1）→ true",
			sqlRe: regexp.QuoteMeta("UPDATE sourcing_requests SET quote_count = ?, top3 = ?, status = 'UNDER_REVIEW', updated_at = NOW(3) WHERE id = ? AND status = 'OPEN' AND deadline <= NOW(3)"),
			rows:  1,
			want:  true,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.SaveReviewResultTx(ctx, tx, "s1", 2, []model.RankedBid{})
			},
		},
		{
			name:  "SaveReviewResultTx 竞争落败（rows=0）→ false（保持 OPEN）",
			sqlRe: regexp.QuoteMeta("UPDATE sourcing_requests SET quote_count = ?, top3 = ?, status = 'UNDER_REVIEW', updated_at = NOW(3) WHERE id = ? AND status = 'OPEN' AND deadline <= NOW(3)"),
			rows:  0,
			want:  false,
			call: func(ctx context.Context, s Store, tx *sql.Tx) (bool, error) {
				return s.SaveReviewResultTx(ctx, tx, "s1", 2, []model.RankedBid{})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			mock.ExpectBegin()
			tx, err := db.Begin()
			require.NoError(t, err)
			mock.ExpectExec(tc.sqlRe).WillReturnResult(sqlmock.NewResult(0, tc.rows))

			got, err := tc.call(context.Background(), NewMySQLStore(db), tx)
			require.NoError(t, err)
			require.Equalf(t, tc.want, got, "affected rows 决胜: 期望 %v 实际 %v", tc.want, got)
			require.NoError(t, mock.ExpectationsWereMet(), "全部 sqlmock 期望必须被消费（SQL 谓词形状不符即此处失败）")
		})
	}
}

// TestStore_UpsertBidAffectedRows — ON DUPLICATE KEY UPDATE 的插入 / 更新区分（S6）：
// 受影响行 1 = 首次插入、2 = 有变化修改、0 = 无变化修改（后两者一律按非插入处理）。
// SQL 形状锚定：updated_at 条件刷新必须先于 quote_amount / quote_lead_days 赋值
// （ODKU 按书写顺序求值，顺序颠倒则比较式读新值、同值重提交也恒不刷新）。
func TestStore_UpsertBidAffectedRows(t *testing.T) {
	const sqlRe = "INSERT INTO bids \\(id, sourcing_id, supplier_id, quote_amount, quote_lead_days, updated_at, created_at\\) VALUES \\(\\?, \\?, \\?, \\?, \\?, NULL, NOW\\(3\\)\\) ON DUPLICATE KEY UPDATE updated_at = IF\\(quote_amount <> VALUES\\(quote_amount\\) OR quote_lead_days <> VALUES\\(quote_lead_days\\), NOW\\(3\\), updated_at\\), quote_amount = VALUES\\(quote_amount\\), quote_lead_days = VALUES\\(quote_lead_days\\)"
	newBid := func() *model.Bid {
		return &model.Bid{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 15}
	}
	cases := []struct {
		name string
		rows int64
		want bool
	}{
		{name: "首次插入（rows=1）→ inserted=true", rows: 1, want: true},
		{name: "有变化修改（rows=2）→ inserted=false", rows: 2, want: false},
		{name: "无变化修改（rows=0）→ inserted=false", rows: 0, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })

			mock.ExpectBegin()
			tx, err := db.Begin()
			require.NoError(t, err)
			mock.ExpectExec(sqlRe).WillReturnResult(sqlmock.NewResult(0, tc.rows))

			got, err := NewMySQLStore(db).UpsertBidTx(context.Background(), tx, newBid())
			require.NoError(t, err)
			require.Equalf(t, tc.want, got, "期望 inserted=%v 实际 %v", tc.want, got)
			require.NoError(t, mock.ExpectationsWereMet(), "全部 sqlmock 期望必须被消费")
		})
	}
}
