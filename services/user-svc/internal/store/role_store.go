package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// AssignRoleTx 单角色替换语义：事务内 DELETE 该用户全部旧角色行 + INSERT 新角色行，
// 保证 user_roles 每用户恒一行（注册初始分配 / seed-admin / U18 角色变更共用）。
func (s *mysqlStore) AssignRoleTx(ctx context.Context, tx *sql.Tx, userID, roleName string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM user_roles WHERE user_id = ?", userID); err != nil {
		return fmt.Errorf("store: assign role: delete: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO user_roles (user_id, role_name) VALUES (?,?)",
		userID, roleName); err != nil {
		return fmt.Errorf("store: assign role: insert: %w", err)
	}
	return nil
}

// GetRoleByUserID 查用户唯一角色行（登录签发 JWT 用），未命中返回 model.ErrUserNotFound。
func (s *mysqlStore) GetRoleByUserID(ctx context.Context, userID string) (string, error) {
	var role string
	if err := db.ScanValue(s.db.QueryRowContext(ctx,
		"SELECT role_name FROM user_roles WHERE user_id = ?", userID), &role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", model.ErrUserNotFound
		}
		return "", fmt.Errorf("store: get role by user id: %w", err)
	}
	return role, nil
}

// GetUserIDsByRoles 按角色查 user_id 列表
// （供应商注册 #31 / 审核 #32 事件的 target_user_ids 本地解析，N18 发布方解析口径）。
func (s *mysqlStore) GetUserIDsByRoles(ctx context.Context, roles []string) ([]string, error) {
	clause, args, err := db.InClause("role_name", toAnySlice(roles))
	if err != nil {
		return nil, fmt.Errorf("store: get user ids by roles: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT user_id FROM user_roles WHERE "+clause, args...)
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
