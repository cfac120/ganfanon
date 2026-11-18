package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// listSelect 列表行投影（§9.4 列表字段集 = S1 17 列剔除 items / top3 + bid_submitted）。
// bid_submitted 恒以调用方 ID 作 EXISTS 参数（内部角色不消费该列值）。
const listSelect = `SELECT sr.id, sr.order_id, sr.status, sr.deadline, sr.quote_deadline_notified_at, sr.sales_id, sr.categories, ` +
	`sr.quality_standard, sr.supplier_id, sr.selection_source, sr.quote_count, sr.selected_at, sr.cancelled_at, sr.created_at, sr.updated_at, ` +
	`EXISTS(SELECT 1 FROM bids b WHERE b.sourcing_id = sr.id AND b.supplier_id = ?) AS bid_submitted FROM sourcing_requests sr`

// ListSourcing 寻源单列表（§9.4）：内部角色全量；SUP 以邀约快照或当前 supplier_id 过滤
// （bid_submitted / win 参数只收窄）；created_at DESC, id ASC 稳定排序；分页经 db.Paginate 归一（GC23）。
func (s *mysqlStore) ListSourcing(ctx context.Context, filter model.SourcingListFilter) ([]model.SourcingListItem, int64, error) {
	limit, offset, err := db.Paginate(filter.Page, filter.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list sourcing paginate: %w", err)
	}
	conds, args, err := sourcingWhere(filter)
	if err != nil {
		return nil, 0, err
	}

	// 行查询：bid_submitted 的 actor 参数恒在首位（SELECT 投影先于 WHERE）。
	rowArgs := append([]any{filter.ActorID}, args...)
	rowArgs = append(rowArgs, limit, offset)
	query := listSelect
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY sr.created_at DESC, sr.id ASC LIMIT ? OFFSET ?"

	rows, err := s.db.QueryContext(ctx, query, rowArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list sourcing: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var listRows []*sourcingListRow
	if err := db.ScanRows(rows, &listRows); err != nil {
		return nil, 0, err
	}
	items := make([]model.SourcingListItem, 0, len(listRows))
	for _, r := range listRows {
		item, err := r.toListItem()
		if err != nil {
			return nil, 0, err
		}
		items = append(items, *item)
	}

	countQuery := "SELECT COUNT(*) FROM sourcing_requests sr"
	if len(conds) > 0 {
		countQuery += " WHERE " + strings.Join(conds, " AND ")
	}
	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, countQuery, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list sourcing count: %w", err)
	}
	return items, total, nil
}

// sourcingWhere 构建列表 WHERE 条件与参数（参数顺序与条件顺序一致）。
func sourcingWhere(filter model.SourcingListFilter) (conds []string, args []any, err error) {
	if len(filter.Statuses) > 0 {
		inClause, inArgs, err := db.InClause("sr.status", toStringAny(filter.Statuses))
		if err != nil {
			return nil, nil, fmt.Errorf("store: list sourcing statuses: %w", err)
		}
		conds = append(conds, inClause)
		args = append(args, inArgs...)
	}
	if filter.ActorRole == jwtx.RoleSupplier {
		conds = append(conds, "(EXISTS (SELECT 1 FROM sourcing_invitations si WHERE si.sourcing_id = sr.id AND si.supplier_id = ?) OR sr.supplier_id = ?)")
		args = append(args, filter.ActorID, filter.ActorID)
		if filter.BidSubmitted != nil {
			if *filter.BidSubmitted {
				conds = append(conds, "EXISTS (SELECT 1 FROM bids b WHERE b.sourcing_id = sr.id AND b.supplier_id = ?)")
			} else {
				conds = append(conds, "NOT EXISTS (SELECT 1 FROM bids b WHERE b.sourcing_id = sr.id AND b.supplier_id = ?)")
			}
			args = append(args, filter.ActorID)
		}
		if filter.Win != nil {
			if *filter.Win {
				conds = append(conds, "sr.supplier_id = ? AND sr.status = 'SUPPLIER_SELECTED'")
			} else {
				// NULL 安全取反：未选定（supplier_id IS NULL）的行不得在 win=false 下落选（S23 / §9.4）。
				conds = append(conds, "(sr.supplier_id IS NULL OR sr.supplier_id <> ? OR sr.status <> 'SUPPLIER_SELECTED')")
			}
			args = append(args, filter.ActorID)
		}
	}
	return conds, args, nil
}

func toStringAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// GetBidTx 读取供应商在指定寻源单的报价（未命中 (nil, nil)；forUpdate 供锁内 upsert 判定）。
func (s *mysqlStore) GetBidTx(ctx context.Context, tx *sql.Tx, sourcingID, supplierID string, forUpdate bool) (*model.Bid, error) {
	q := `SELECT id, sourcing_id, supplier_id, quote_amount, quote_lead_days, updated_at, created_at FROM bids WHERE sourcing_id = ? AND supplier_id = ?`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	row := &BidRow{}
	if err := tx.QueryRowContext(ctx, q, sourcingID, supplierID).Scan(
		&row.ID, &row.SourcingID, &row.SupplierID, &row.QuoteAmount, &row.QuoteLeadDays, &row.UpdatedAt, &row.CreatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get bid %s/%s: %w", sourcingID, supplierID, err)
	}
	return row.toBid(), nil
}

// ListBidsBySourcingTx 事务内报价列表（详情内部 / 截止排序 / 取消接收人解析均在行锁事务内读取；
// §9.4：quote_amount 数值升序、并列 supplier_id ASC——DECIMAL 列直接数值排序，不得按字符串排序）。
func (s *mysqlStore) ListBidsBySourcingTx(ctx context.Context, tx *sql.Tx, sourcingID string) ([]model.Bid, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, sourcing_id, supplier_id, quote_amount, quote_lead_days, updated_at, created_at `+
			`FROM bids WHERE sourcing_id = ? ORDER BY quote_amount ASC, supplier_id ASC`, sourcingID)
	if err != nil {
		return nil, fmt.Errorf("store: list bids by sourcing %s: %w", sourcingID, err)
	}
	defer func() { _ = rows.Close() }()
	var bidRows []*BidRow
	if err := db.ScanRows(rows, &bidRows); err != nil {
		return nil, err
	}
	bids := make([]model.Bid, 0, len(bidRows))
	for _, r := range bidRows {
		bids = append(bids, *r.toBid())
	}
	return bids, nil
}

// ListBidsBySupplier 我的历史报价（S23：仅本人；win 缺省不过滤、true=本人当前中标、
// false=非本人当前中标（NULL 安全取反）；COALESCE(updated_at, created_at) DESC,
// sourcing_id ASC 稳定排序）。
func (s *mysqlStore) ListBidsBySupplier(ctx context.Context, supplierID string, win *bool, page, pageSize int) ([]model.SupplierBid, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list bids by supplier paginate: %w", err)
	}
	conds := []string{}
	args := []any{supplierID}
	if win != nil {
		if *win {
			conds = append(conds, "sr.supplier_id = ? AND sr.status = 'SUPPLIER_SELECTED'")
		} else {
			conds = append(conds, "(sr.supplier_id IS NULL OR sr.supplier_id <> ? OR sr.status <> 'SUPPLIER_SELECTED')")
		}
		args = append(args, supplierID)
	}
	join := ` FROM bids b JOIN sourcing_requests sr ON sr.id = b.sourcing_id WHERE b.supplier_id = ?`
	where := ""
	if len(conds) > 0 {
		where = " AND " + strings.Join(conds, " AND ")
	}
	const selectPrefix = `SELECT b.sourcing_id, sr.status, b.quote_amount, b.quote_lead_days, b.created_at, b.updated_at, (sr.supplier_id = b.supplier_id AND sr.status = 'SUPPLIER_SELECTED') AS win`
	const orderSuffix = ` ORDER BY COALESCE(b.updated_at, b.created_at) DESC, b.sourcing_id ASC LIMIT ? OFFSET ?`

	rows, err := s.db.QueryContext(ctx, selectPrefix+join+where+orderSuffix, append(append([]any{}, args...), limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list bids by supplier: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var bidRows []*supplierBidRow
	if err := db.ScanRows(rows, &bidRows); err != nil {
		return nil, 0, err
	}
	items := make([]model.SupplierBid, 0, len(bidRows))
	for _, r := range bidRows {
		items = append(items, *r.toSupplierBid())
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+join+where, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list bids by supplier count: %w", err)
	}
	return items, total, nil
}

// deadlinePagePredicate 生成 (deadline,id) 键集分页条件；afterID 为空表示第一页。
// 成功或失败的记录都推进游标，避免持续失败的最早记录让后续到期单饥饿。
func deadlinePagePredicate(afterDeadline time.Time, afterID string) (string, []any) {
	if afterID == "" {
		return "", nil
	}
	return ` AND (deadline > ? OR (deadline = ? AND id > ?))`, []any{afterDeadline, afterDeadline, afterID}
}

// ListDeadlineReminderCandidates #8 提醒候选（S7：OPEN + 未标记 + deadline 在 [NOW, NOW+2h] 内）。
func (s *mysqlStore) ListDeadlineReminderCandidates(ctx context.Context, afterDeadline time.Time, afterID string, limit int) ([]model.SourcingRequest, error) {
	pageCond, args := deadlinePagePredicate(afterDeadline, afterID)
	query := `SELECT ` + sourcingRequestColumns +
		` FROM sourcing_requests WHERE status = 'OPEN' AND quote_deadline_notified_at IS NULL ` +
		`AND deadline BETWEEN NOW(3) AND DATE_ADD(NOW(3), INTERVAL 2 HOUR)` + pageCond +
		` ORDER BY deadline ASC, id ASC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("store: list deadline reminder candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanSourcingRows(rows)
}

// ListDueSourcing 到期待截止寻源单（S7：leader 逐单行锁处理的分页入口清单）。
func (s *mysqlStore) ListDueSourcing(ctx context.Context, afterDeadline time.Time, afterID string, limit int) ([]model.SourcingRequest, error) {
	pageCond, args := deadlinePagePredicate(afterDeadline, afterID)
	query := `SELECT id, deadline FROM sourcing_requests WHERE status = 'OPEN' AND deadline <= NOW(3)` + pageCond + ` ORDER BY deadline ASC, id ASC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("store: list due sourcing: %w", err)
	}
	defer func() { _ = rows.Close() }()
	items := make([]model.SourcingRequest, 0)
	for rows.Next() {
		var item model.SourcingRequest
		if err := rows.Scan(&item.ID, &item.Deadline); err != nil {
			return nil, fmt.Errorf("store: scan due sourcing: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: due sourcing rows: %w", err)
	}
	return items, nil
}

// ListInvitationSupplierIDs 邀约快照全集（#8 接收人 = 本集合 − 已报价者，S7）。
func (s *mysqlStore) ListInvitationSupplierIDs(ctx context.Context, sourcingID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT supplier_id FROM sourcing_invitations WHERE sourcing_id = ?`, sourcingID)
	if err != nil {
		return nil, fmt.Errorf("store: list invitations %s: %w", sourcingID, err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	if err := db.ScanValues(rows, &ids); err != nil {
		return nil, err
	}
	return ids, nil
}

// IsInvited 报价资格判据（S6：只认邀约快照，不放宽到当前中标者）。
func (s *mysqlStore) IsInvited(ctx context.Context, sourcingID, supplierID string) (bool, error) {
	var ok bool
	if err := db.ScanValue(s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sourcing_invitations WHERE sourcing_id = ? AND supplier_id = ?)`,
		sourcingID, supplierID), &ok); err != nil {
		return false, fmt.Errorf("store: is invited: %w", err)
	}
	return ok, nil
}

// IsInvitedOrSelected SUP 可见性判据（§9.4：邀约快照或当前 supplier_id 为自身，否则 403）。
func (s *mysqlStore) IsInvitedOrSelected(ctx context.Context, sourcingID, supplierID string) (bool, error) {
	var ok bool
	if err := db.ScanValue(s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sourcing_invitations WHERE sourcing_id = ? AND supplier_id = ?) OR EXISTS(SELECT 1 FROM sourcing_requests WHERE id = ? AND supplier_id = ?)`,
		sourcingID, supplierID, sourcingID, supplierID), &ok); err != nil {
		return false, fmt.Errorf("store: is invited or selected: %w", err)
	}
	return ok, nil
}

// scanSourcingRows 扫描完整 17 列寻源单行集合。
func scanSourcingRows(rows *sql.Rows) ([]model.SourcingRequest, error) {
	var rowPtrs []*SourcingRequestRow
	if err := db.ScanRows(rows, &rowPtrs); err != nil {
		return nil, err
	}
	out := make([]model.SourcingRequest, 0, len(rowPtrs))
	for _, r := range rowPtrs {
		sr, err := r.toSourcingRequest()
		if err != nil {
			return nil, err
		}
		out = append(out, *sr)
	}
	return out, nil
}
