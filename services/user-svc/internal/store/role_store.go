package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
)

// UpdateRoleTx 变更用户角色（U18 角色变更，事务内）：单角色模型下就是一条
// UPDATE users.role（替代旧 user_roles DELETE+INSERT 语义）。
func (s *mysqlStore) UpdateRoleTx(ctx context.Context, tx *sql.Tx, userID, role string, now time.Time) error {
	if _, err := tx.ExecContext(ctx,
		"UPDATE users SET role = ?, updated_at = ? WHERE id = ?", role, now, userID); err != nil {
		return fmt.Errorf("store: update role: %w", err)
	}
	return nil
}

// GetUserIDsByRoles 按角色查 user_id 列表
// （供应商注册 #31 / 审核 #32 事件的 target_user_ids 本地解析，N18 发布方解析口径）。
// activeOnly=true 时仅返 active 状态用户——事件目标/引导存在性检查不得命中
// 禁用账号（禁用管理员不应收到待审事件；禁用中的 senior_admin 不应阻塞重新引导）。
func (s *mysqlStore) GetUserIDsByRoles(ctx context.Context, roles []string, activeOnly bool) ([]string, error) {
	clause, args, err := db.InClause("role", toAnySlice(roles))
	if err != nil {
		return nil, fmt.Errorf("store: get user ids by roles: %w", err)
	}
	query := "SELECT id FROM users WHERE " + clause
	if activeOnly {
		query += " AND status = 'active'"
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: get user ids by roles: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	if err := db.ScanValues(rows, &ids); err != nil {
		return nil, fmt.Errorf("store: get user ids by roles: scan: %w", err)
	}
	return ids, nil
}

// toAnySlice 将 []string 转为 []any（InClause 参数要求）。
func toAnySlice(values []string) []any {
	args := make([]any, len(values))
	for i, v := range values {
		args[i] = v
	}
	return args
}
