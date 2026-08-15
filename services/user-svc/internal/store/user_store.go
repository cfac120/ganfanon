// Package store 定义 user-svc 的 MySQL 持久层。
// 仅做持久化（SQL + 扫描 + 事务包装），不含业务规则（§4.2 架构分层约定）；
// Store 接口集中定义于此文件顶部，service 层依赖接口便于 mock。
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

// userCols / tagCols 显式列清单，与迁移 SQL 列一一对应。
const userCols = "id, email, name, password_hash, region_id, country, language, status, sales_id, employee_no, cert_id, cert_status, cert_issued_at, must_change_password, disabled_at, created_at, updated_at"

const tagCols = "id, supplier_id, category, quality_standard, created_at, updated_at"

// Store 定义 user-svc 的 MySQL 持久层接口（ca-svc Store 同款模式）。
type Store interface {
	// users 表
	CreateUserTx(ctx context.Context, tx *sql.Tx, u *model.User) error
	GetUserByID(ctx context.Context, userID string) (*model.User, error)
	GetUserByEmail(ctx context.Context, email string) (*model.User, error)
	UpdateCertFields(ctx context.Context, tx *sql.Tx, userID, certID, certStatus string, issuedAt time.Time) error
	UpdateSalesID(ctx context.Context, tx *sql.Tx, userID, salesID string) error
	UpdateUserNameTx(ctx context.Context, tx *sql.Tx, userID, newName string) error
	UpdateUser(ctx context.Context, userID, name, language string) error
	UpdatePasswordTx(ctx context.Context, tx *sql.Tx, userID, newHash string) error
	UpdateStatus(ctx context.Context, userID, status string) error

	// 角色
	AssignRoleTx(ctx context.Context, tx *sql.Tx, userID, roleName string) error
	GetRoleByUserID(ctx context.Context, userID string) (string, error)
	GetUserIDsByRoles(ctx context.Context, roles []string) ([]string, error)

	// 列表查询
	ListCustomers(ctx context.Context, q CustomerQuery) ([]*model.User, int64, error)
	ListStaff(ctx context.Context, q StaffQuery) ([]*model.User, int64, error)
	ListSuppliers(ctx context.Context, q SupplierQuery) ([]SupplierRow, int64, error)
	GetSupplierByID(ctx context.Context, supplierID string) (*SupplierRow, error)

	// supplier_tags 表
	GetSupplierTags(ctx context.Context, supplierID string) ([]model.SupplierTag, error)
	UpsertSupplierTagTx(ctx context.Context, tx *sql.Tx, tag *model.SupplierTag) (bool, error)
	DeleteSupplierTagTx(ctx context.Context, tx *sql.Tx, supplierID, category string) error

	// 聚合查询
	CountCustomersBySales(ctx context.Context) (map[string]int64, error)
	CountNewCustomersBySalesSince(ctx context.Context, since time.Time) (map[string]int64, error)
	GetUserStats(ctx context.Context, since *time.Time) (*UserStats, error)
}

// CustomerQuery 客户列表查询（role 固定 customer）。
type CustomerQuery struct {
	Search   string // 邮箱/姓名模糊搜索（LIKE），空=不过滤
	SalesID  string // 仅查绑定该销售的客户（sales 角色数据范围），空=不过滤
	Page     int    // 1-based，经 db.Paginate 归一化
	PageSize int
}

// StaffQuery 员工列表查询（role 限定 5 种员工角色）。
type StaffQuery struct {
	Search   string // 邮箱/姓名模糊搜索，空=不过滤
	Role     string // 精确角色过滤，空=全部员工角色
	Page     int
	PageSize int
}

// SupplierQuery 供应商列表查询（role 固定 supplier）。
type SupplierQuery struct {
	Search      string // 邮箱/姓名模糊搜索，空=不过滤
	Status      string // 账号状态过滤（U20 待审核列表），空=不过滤
	TagCategory string // 只查持有该品类能力标签的供应商，空=不过滤
	Page        int
	PageSize    int
}

// SupplierRow 供应商及其能力标签聚合（U19 列表/详情）。
type SupplierRow struct {
	User model.User
	Tags []model.SupplierTag
}

// UserStats GetUserStats 的 5 维聚合结果（proto GetUserStatsResponse 对应）。
// region_distribution 存 region_id→count，区域名称映射由 service 层用 model.RegionName 完成。
type UserStats struct {
	TotalUsers         int64
	RoleDistribution   map[string]int64
	ActiveCustomers    int64
	TotalSuppliers     int64
	RegionDistribution map[int8]int64
}

// mysqlStore 是 Store 的 *sql.DB 实现。
type mysqlStore struct {
	db *sql.DB
}

// NewMySQLStore 创建 mysqlStore。
func NewMySQLStore(database *sql.DB) *mysqlStore {
	return &mysqlStore{db: database}
}

// mapExecError 将 MySQL 唯一键冲突（1062）翻译为 model 哨兵错误，其余原样返回。
func mapExecError(err error) error {
	var me *mysql.MySQLError
	if !errors.As(err, &me) || me.Number != 1062 {
		return err
	}
	switch {
	case strings.Contains(me.Message, "uk_email"):
		return fmt.Errorf("store: create user: %w", model.ErrEmailDuplicate)
	case strings.Contains(me.Message, "uk_employee_no"):
		return fmt.Errorf("store: create user: %w", model.ErrEmployeeNoDuplicate)
	}
	return err
}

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

// GetUserByEmail 按邮箱查用户，未命中返回 model.ErrUserNotFound。
func (s *mysqlStore) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+" FROM users WHERE email = ?", email)
	if err != nil {
		return nil, fmt.Errorf("store: get user by email: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: get user by email: scan: %w", err)
	}
	if len(users) == 0 {
		return nil, model.ErrUserNotFound
	}
	return users[0], nil
}

// GetUserByID 按 ID 查用户，未命中返回 model.ErrUserNotFound。
func (s *mysqlStore) GetUserByID(ctx context.Context, userID string) (*model.User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+" FROM users WHERE id = ?", userID)
	if err != nil {
		return nil, fmt.Errorf("store: get user by id: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: get user by id: scan: %w", err)
	}
	if len(users) == 0 {
		return nil, model.ErrUserNotFound
	}
	return users[0], nil
}

// UpdateCertFields 覆盖证书冗余三字段（签发/补发后同步，U4/U21）。
func (s *mysqlStore) UpdateCertFields(ctx context.Context, tx *sql.Tx, userID, certID, certStatus string, issuedAt time.Time) error {
	_, err := tx.ExecContext(ctx,
		"UPDATE users SET cert_id = ?, cert_status = ?, cert_issued_at = ? WHERE id = ?",
		certID, certStatus, issuedAt, userID)
	if err != nil {
		return fmt.Errorf("store: update cert fields: %w", err)
	}
	return nil
}

// UpdateSalesID 简单覆盖绑定销售（U17 换绑语义；注册路径随 INSERT 直写）。
func (s *mysqlStore) UpdateSalesID(ctx context.Context, tx *sql.Tx, userID, salesID string) error {
	_, err := tx.ExecContext(ctx, "UPDATE users SET sales_id = ? WHERE id = ?", salesID, userID)
	if err != nil {
		return fmt.Errorf("store: update sales id: %w", err)
	}
	return nil
}

// UpdateUserNameTx 姓名变更（U16 本人改名/U18 员工编辑，事件 Append 由 service 同事务调用）。
func (s *mysqlStore) UpdateUserNameTx(ctx context.Context, tx *sql.Tx, userID, newName string) error {
	_, err := tx.ExecContext(ctx, "UPDATE users SET name = ? WHERE id = ?", newName, userID)
	if err != nil {
		return fmt.Errorf("store: update user name: %w", err)
	}
	return nil
}

// UpdateUser 员工编辑基本信息（name/language，U18）。
func (s *mysqlStore) UpdateUser(ctx context.Context, userID, name, language string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE users SET name = ?, language = ? WHERE id = ?", name, language, userID)
	if err != nil {
		return fmt.Errorf("store: update user: %w", err)
	}
	return nil
}

// UpdatePasswordTx 改密（U6）：password_hash 覆盖 + must_change_password 置 0 同事务。
func (s *mysqlStore) UpdatePasswordTx(ctx context.Context, tx *sql.Tx, userID, newHash string) error {
	_, err := tx.ExecContext(ctx,
		"UPDATE users SET password_hash = ?, must_change_password = 0 WHERE id = ?",
		newHash, userID)
	if err != nil {
		return fmt.Errorf("store: update password: %w", err)
	}
	return nil
}

// UpdateStatus 变更账号状态（U18 禁用/启用、U20 审核）：
// 禁用时同步记录 disabled_at，启用/其他状态时清空。
func (s *mysqlStore) UpdateStatus(ctx context.Context, userID, status string) error {
	_, err := s.db.ExecContext(ctx,
		"UPDATE users SET status = ?, disabled_at = IF(? = 'disabled', NOW(), NULL) WHERE id = ?",
		status, status, userID)
	if err != nil {
		return fmt.Errorf("store: update status: %w", err)
	}
	return nil
}

// ListCustomers 分页查询客户（role=customer），支持邮箱/姓名模糊搜索与销售过滤。
func (s *mysqlStore) ListCustomers(ctx context.Context, q CustomerQuery) ([]*model.User, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list customers: %w", err)
	}
	base := " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer'"
	args := make([]any, 0, 4)
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := "%" + q.Search + "%"
		args = append(args, like, like)
	}
	if q.SalesID != "" {
		base += " AND u.sales_id = ?"
		args = append(args, q.SalesID)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list customers: count: %w", err)
	}

	pageArgs := append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+base+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list customers: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var items []*model.User
	if err := db.ScanRows(rows, &items); err != nil {
		return nil, 0, fmt.Errorf("store: list customers: scan: %w", err)
	}
	return items, total, nil
}

// ListStaff 分页查询员工（5 种员工角色），支持模糊搜索与精确角色过滤。
func (s *mysqlStore) ListStaff(ctx context.Context, q StaffQuery) ([]*model.User, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list staff: %w", err)
	}
	base := " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name IN ('sales','order_tracker','inspector','admin','senior_admin')"
	args := make([]any, 0, 4)
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := "%" + q.Search + "%"
		args = append(args, like, like)
	}
	if q.Role != "" {
		base += " AND ur.role_name = ?"
		args = append(args, q.Role)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list staff: count: %w", err)
	}

	pageArgs := append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+base+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list staff: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var items []*model.User
	if err := db.ScanRows(rows, &items); err != nil {
		return nil, 0, fmt.Errorf("store: list staff: scan: %w", err)
	}
	return items, total, nil
}

// ListSuppliers 分页查询供应商（role=supplier），列表项含能力标签
// （按页内 supplier_id 集合一次查询聚合，避免逐行 N+1）。
func (s *mysqlStore) ListSuppliers(ctx context.Context, q SupplierQuery) ([]SupplierRow, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list suppliers: %w", err)
	}
	base := " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'supplier'"
	args := make([]any, 0, 5)
	if q.Status != "" {
		base += " AND u.status = ?"
		args = append(args, q.Status)
	}
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := "%" + q.Search + "%"
		args = append(args, like, like)
	}
	if q.TagCategory != "" {
		base += " AND EXISTS (SELECT 1 FROM supplier_tags t WHERE t.supplier_id = u.id AND t.category = ?)"
		args = append(args, q.TagCategory)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list suppliers: count: %w", err)
	}

	pageArgs := append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+base+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list suppliers: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, 0, fmt.Errorf("store: list suppliers: scan: %w", err)
	}

	tagsBySupplier, err := s.tagsBySuppliers(ctx, users)
	if err != nil {
		return nil, 0, err
	}

	items := make([]SupplierRow, 0, len(users))
	for _, u := range users {
		items = append(items, SupplierRow{User: *u, Tags: tagsBySupplier[u.ID]})
	}
	return items, total, nil
}

// GetSupplierByID 按 ID 查供应商（含能力标签），非供应商或不存在返回 model.ErrUserNotFound。
func (s *mysqlStore) GetSupplierByID(ctx context.Context, supplierID string) (*SupplierRow, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+userCols+" FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE u.id = ? AND ur.role_name = 'supplier'",
		supplierID)
	if err != nil {
		return nil, fmt.Errorf("store: get supplier by id: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: get supplier by id: scan: %w", err)
	}
	if len(users) == 0 {
		return nil, model.ErrUserNotFound
	}

	tags, err := s.GetSupplierTags(ctx, supplierID)
	if err != nil {
		return nil, err
	}
	return &SupplierRow{User: *users[0], Tags: tags}, nil
}

// CountCustomersBySales 按销售分组统计当前绑定的 active 客户数（U8 负载因子）。
func (s *mysqlStore) CountCustomersBySales(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT sales_id, COUNT(*) AS cnt FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' AND u.status = 'active' AND u.sales_id IS NOT NULL GROUP BY sales_id")
	if err != nil {
		return nil, fmt.Errorf("store: count customers by sales: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type row struct {
		SalesID string `db:"sales_id"`
		Cnt     int64  `db:"cnt"`
	}
	var scanned []*row
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("store: count customers by sales: scan: %w", err)
	}
	counts := make(map[string]int64, len(scanned))
	for _, r := range scanned {
		counts[r.SalesID] = r.Cnt
	}
	return counts, nil
}

// CountNewCustomersBySalesSince 按销售分组统计 since 之后新绑定的客户数（U8 业绩因子，近 90 天）。
func (s *mysqlStore) CountNewCustomersBySalesSince(ctx context.Context, since time.Time) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT sales_id, COUNT(*) AS cnt FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' AND u.sales_id IS NOT NULL AND u.created_at >= ? GROUP BY sales_id",
		since)
	if err != nil {
		return nil, fmt.Errorf("store: count new customers by sales: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type row struct {
		SalesID string `db:"sales_id"`
		Cnt     int64  `db:"cnt"`
	}
	var scanned []*row
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("store: count new customers by sales: scan: %w", err)
	}
	counts := make(map[string]int64, len(scanned))
	for _, r := range scanned {
		counts[r.SalesID] = r.Cnt
	}
	return counts, nil
}

// GetUserStats 聚合 5 维用户统计（GetUserStats gRPC 数据源）。
// since 非 nil 时全部维度按 users.created_at >= since 过滤（TimeRange）。
func (s *mysqlStore) GetUserStats(ctx context.Context, since *time.Time) (*UserStats, error) {
	stats := &UserStats{
		RoleDistribution:   make(map[string]int64),
		RegionDistribution: make(map[int8]int64),
	}

	// 1. 总用户数
	if err := s.scanCount(ctx, "SELECT COUNT(*) FROM users", since, false, &stats.TotalUsers); err != nil {
		return nil, err
	}

	// 2. 角色分布
	roleSQL := "SELECT ur.role_name, COUNT(*) AS cnt FROM user_roles ur JOIN users u ON u.id = ur.user_id"
	roleArgs := []any{}
	if since != nil {
		roleSQL += " WHERE u.created_at >= ?"
		roleArgs = append(roleArgs, *since)
	}
	roleSQL += " GROUP BY ur.role_name"
	roleRows, err := s.db.QueryContext(ctx, roleSQL, roleArgs...)
	if err != nil {
		return nil, fmt.Errorf("store: get user stats: role distribution: %w", err)
	}
	type roleCount struct {
		RoleName string `db:"role_name"`
		Cnt      int64  `db:"cnt"`
	}
	var roleCounts []*roleCount
	scanErr := db.ScanRows(roleRows, &roleCounts)
	closeErr := roleRows.Close()
	if scanErr != nil {
		return nil, fmt.Errorf("store: get user stats: role distribution: scan: %w", scanErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("store: get user stats: role distribution: close: %w", closeErr)
	}
	for _, rc := range roleCounts {
		stats.RoleDistribution[rc.RoleName] = rc.Cnt
	}

	// 3. 活跃客户数（role=customer 且 status=active）
	if err := s.scanCount(ctx,
		"SELECT COUNT(*) FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' AND u.status = 'active'",
		since, true, &stats.ActiveCustomers); err != nil {
		return nil, err
	}

	// 4. 供应商总数
	if err := s.scanCount(ctx,
		"SELECT COUNT(*) FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'supplier'",
		since, true, &stats.TotalSuppliers); err != nil {
		return nil, err
	}

	// 5. 区域分布（customer 角色按 region_id 分组，名称映射由 service 层完成）
	regionSQL := "SELECT u.region_id, COUNT(*) AS cnt FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer'"
	regionArgs := []any{}
	if since != nil {
		regionSQL += " AND u.created_at >= ?"
		regionArgs = append(regionArgs, *since)
	}
	regionSQL += " GROUP BY u.region_id"
	regionRows, err := s.db.QueryContext(ctx, regionSQL, regionArgs...)
	if err != nil {
		return nil, fmt.Errorf("store: get user stats: region distribution: %w", err)
	}
	type regionCount struct {
		RegionID int8  `db:"region_id"`
		Cnt      int64 `db:"cnt"`
	}
	var regionCounts []*regionCount
	scanErr = db.ScanRows(regionRows, &regionCounts)
	closeErr = regionRows.Close()
	if scanErr != nil {
		return nil, fmt.Errorf("store: get user stats: region distribution: scan: %w", scanErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("store: get user stats: region distribution: close: %w", closeErr)
	}
	for _, rc := range regionCounts {
		stats.RegionDistribution[rc.RegionID] = rc.Cnt
	}

	return stats, nil
}

// scanCount 执行单值 COUNT 查询。hasJoin=true 时 since 过滤用 AND 追加（已有 WHERE），否则用 WHERE。
func (s *mysqlStore) scanCount(ctx context.Context, sqlBase string, since *time.Time, hasJoin bool, dest *int64) error {
	query := sqlBase
	args := []any{}
	if since != nil {
		if hasJoin {
			query += " AND u.created_at >= ?"
		} else {
			query += " WHERE created_at >= ?"
		}
		args = append(args, *since)
	}
	if err := db.ScanValue(s.db.QueryRowContext(ctx, query, args...), dest); err != nil {
		return fmt.Errorf("store: get user stats: count: %w", err)
	}
	return nil
}
