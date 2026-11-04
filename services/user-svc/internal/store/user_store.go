package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// CreateUserTx 插入用户（事务内）。InsertRow 跳过零值字段，由列默认值兜底。
func (s *mysqlStore) CreateUserTx(ctx context.Context, tx *sql.Tx, u *model.User) error {
	if u == nil {
		return fmt.Errorf("store: CreateUserTx: user is nil")
	}
	if _, err := db.InsertRow(ctx, tx, "users", u); err != nil {
		return mapExecError(err)
	}
	return nil
}

// getUserBy 按指定 WHERE 片段查单行用户的共用样板（四枚 Get* 方法同构，
// 未命中返回 model.ErrUserNotFound；label 仅用于错误上下文）。
func (s *mysqlStore) getUserBy(ctx context.Context, label, where string, args ...any) (*model.User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+" FROM users WHERE "+where, args...)
	if err != nil {
		return nil, fmt.Errorf("store: get user by %s: %w", label, err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: get user by %s: scan: %w", label, err)
	}
	if len(users) == 0 {
		return nil, model.ErrUserNotFound
	}
	return users[0], nil
}

// GetUserByEmail 按邮箱查用户，未命中返回 model.ErrUserNotFound。
func (s *mysqlStore) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	return s.getUserBy(ctx, "email", "email = ?", email)
}

// GetUserByID 按 ID 查用户，未命中返回 model.ErrUserNotFound。
func (s *mysqlStore) GetUserByID(ctx context.Context, userID string) (*model.User, error) {
	return s.getUserBy(ctx, "id", "id = ?", userID)
}

// GetUserByEmployeeNo 按工号查用户（U3 显式销售绑定），未命中返回 model.ErrUserNotFound。
// 角色/状态校验是业务规则，由 service 层完成（store 不含业务规则）。
func (s *mysqlStore) GetUserByEmployeeNo(ctx context.Context, employeeNo string) (*model.User, error) {
	return s.getUserBy(ctx, "employee no", "employee_no = ?", employeeNo)
}

// GetUserByCertID 按证书冗余字段查用户（U13 吊销审计定位属主），
// 未命中返回 model.ErrUserNotFound。
func (s *mysqlStore) GetUserByCertID(ctx context.Context, certID string) (*model.User, error) {
	return s.getUserBy(ctx, "cert id", "cert_id = ?", certID)
}

// SetCertFields 补发路径三字段 CAS 覆盖（cert_id/cert_status/cert_issued_at = 新证，U21 ③）。
// issuedAt 为 nil 时写 NULL（防御异常态：不得伪造签发时间）。
func (s *mysqlStore) SetCertFields(ctx context.Context, userID, oldCertID, certID, certStatus string, issuedAt *time.Time, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		"UPDATE users SET cert_id = ?, cert_status = ?, cert_issued_at = ?, updated_at = ? WHERE id = ? AND cert_id = ?",
		certID, certStatus, issuedAt, now, userID, oldCertID)
	if err != nil {
		return false, fmt.Errorf("store: set cert fields: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: set cert fields: rows affected: %w", err)
	}
	return affected > 0, nil
}

// MarkCertRevoked 吊销落定回写（U4 守卫条件必须实现）：
// WHERE cert_id = ? 保证「用户已换发到新证时不回写」——补发路径吊销旧证时
// users.cert_id 已指向新证，本 UPDATE 不命中（affected=0），新证不会被误标 revoked。
func (s *mysqlStore) MarkCertRevoked(ctx context.Context, certID string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		"UPDATE users SET cert_status = 'revoked', updated_at = ? WHERE cert_id = ?",
		now, certID)
	if err != nil {
		return false, fmt.Errorf("store: mark cert revoked: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: mark cert revoked: rows affected: %w", err)
	}
	return affected > 0, nil
}

// UpdateSalesID 覆盖绑定销售并同语句写 sales_bound_at（U3/U17：显式或自动分配成功
// 均写绑定时刻，U8 业绩因子 90 天窗口的聚合依据）。
func (s *mysqlStore) UpdateSalesID(ctx context.Context, tx *sql.Tx, userID, salesID string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE users c
		 JOIN users s ON s.id = ? AND s.role = 'sales' AND s.status = 'active'
		 SET c.sales_id = ?, c.sales_bound_at = ?, c.updated_at = ?
		 WHERE c.id = ? AND c.role = 'customer'`,
		salesID, salesID, now, now, userID)
	if err != nil {
		return false, fmt.Errorf("store: update sales id: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: update sales id: rows affected: %w", err)
	}
	return affected > 0, nil
}

func (s *mysqlStore) EnsureActiveSalesTx(ctx context.Context, tx *sql.Tx, salesID string) (bool, error) {
	var id string
	err := tx.QueryRowContext(ctx,
		"SELECT id FROM users WHERE id = ? AND role = 'sales' AND status = 'active' FOR SHARE",
		salesID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: ensure active sales: %w", err)
	}
	return true, nil
}

func (s *mysqlStore) GetUserByIDTx(ctx context.Context, tx *sql.Tx, userID string, forUpdate bool) (*model.User, error) {
	query := "SELECT " + userCols + " FROM users WHERE id = ?"
	if forUpdate {
		query += " FOR UPDATE"
	}
	rows, err := tx.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("store: get user by id tx: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: get user by id tx: scan: %w", err)
	}
	if len(users) == 0 {
		return nil, model.ErrUserNotFound
	}
	return users[0], nil
}

// UpdateUserNameTx 姓名变更（U16 本人改名/U18 员工编辑，事件 Append 由 service 同事务调用）。
func (s *mysqlStore) UpdateUserNameTx(ctx context.Context, tx *sql.Tx, userID, newName string, now time.Time) error {
	_, err := tx.ExecContext(ctx,
		"UPDATE users SET name = ?, updated_at = ? WHERE id = ?", newName, now, userID)
	if err != nil {
		return fmt.Errorf("store: update user name: %w", err)
	}
	return nil
}

// UpdateProfileTx 局部字段更新（nil = 不变更），供员工/供应商编辑共用。
// 动态 SET 仅拼接固定白名单列名（无用户可控标识符），参数一律占位符（GC7）。
func (s *mysqlStore) UpdateProfileTx(ctx context.Context, tx *sql.Tx, userID string, name, language, country *string, regionID *int8, now time.Time) error {
	sets := make([]string, 0, 5)
	args := make([]any, 0, 6)
	if name != nil {
		sets = append(sets, "name = ?")
		args = append(args, *name)
	}
	if language != nil {
		sets = append(sets, "language = ?")
		args = append(args, *language)
	}
	if country != nil {
		sets = append(sets, "country = ?")
		args = append(args, *country)
	}
	if regionID != nil {
		sets = append(sets, "region_id = ?")
		args = append(args, *regionID)
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, now)
	args = append(args, userID)
	if _, err := tx.ExecContext(ctx,
		"UPDATE users SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
		return fmt.Errorf("store: update profile: %w", err)
	}
	return nil
}

// UpdatePasswordTx 改写口令哈希 + must_change_password 新值同事务（U6 / U18b）。
func (s *mysqlStore) UpdatePasswordTx(ctx context.Context, tx *sql.Tx, userID, newHash string, mustChange bool, now time.Time) error {
	_, err := tx.ExecContext(ctx,
		"UPDATE users SET password_hash = ?, must_change_password = ?, updated_at = ? WHERE id = ?",
		newHash, mustChange, now, userID)
	if err != nil {
		return fmt.Errorf("store: update password: %w", err)
	}
	return nil
}

// UpdateStatus 变更账号状态（U18 禁用/启用、U19 供应商状态）：
// 禁用时同步写 disabled_at（应用侧时刻，GC56 ③），其他状态清空。
func (s *mysqlStore) UpdateStatus(ctx context.Context, userID, status string, now time.Time) error {
	var disabledAt *time.Time
	if status == model.UserStatusDisabled {
		t := now
		disabledAt = &t
	}
	_, err := s.db.ExecContext(ctx,
		"UPDATE users SET status = ?, disabled_at = ?, updated_at = ? WHERE id = ?",
		status, disabledAt, now, userID)
	if err != nil {
		return fmt.Errorf("store: update status: %w", err)
	}
	return nil
}

// UpdateStatusTx 事务内按前置状态变更账号状态（U20 审核并发双防线 / U19 状态迁移：
// 与 outbox 事件同事务）。仅当当前状态等于 fromStatus 时更新并返回 true；
// 并发下已被他人变更（或行不存在）则 RowsAffected=0 返回 false。
func (s *mysqlStore) UpdateStatusTx(ctx context.Context, tx *sql.Tx, userID, fromStatus, status string, now time.Time) (bool, error) {
	var disabledAt *time.Time
	if status == model.UserStatusDisabled {
		t := now
		disabledAt = &t
	}
	res, err := tx.ExecContext(ctx,
		"UPDATE users SET status = ?, disabled_at = ?, updated_at = ? WHERE id = ? AND status = ?",
		status, disabledAt, now, userID, fromStatus)
	if err != nil {
		return false, fmt.Errorf("store: update status: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: update status: rows affected: %w", err)
	}
	return affected > 0, nil
}

// ReactivateSeedAdminTx 事务内把禁用的 senior_admin 恢复为可引导账号。
// WHERE 条件保证只恢复同一角色且确实禁用的行，避免误覆盖普通账号。
func (s *mysqlStore) ReactivateSeedAdminTx(ctx context.Context, tx *sql.Tx, userID, passwordHash, name, employeeNo, country, language string, regionID int8, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, name = ?, employee_no = ?, region_id = ?, country = ?,
		 language = ?, status = 'active', disabled_at = NULL, must_change_password = 1,
		 cert_id = NULL, cert_status = NULL, cert_issued_at = NULL, updated_at = ?
		 WHERE id = ? AND role = 'senior_admin' AND status = 'disabled'`,
		passwordHash, name, employeeNo, regionID, country, language, now, userID)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			return false, model.ErrEmployeeNoDuplicate
		}
		return false, fmt.Errorf("store: reactivate seed admin: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: reactivate seed admin: rows affected: %w", err)
	}
	return affected > 0, nil
}
