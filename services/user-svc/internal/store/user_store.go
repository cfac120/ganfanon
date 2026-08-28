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
const userCols = "id, email, name, password_hash, region_id, country, language, role, status, sales_id, employee_no, cert_id, cert_status, cert_issued_at, must_change_password, disabled_at, created_at, updated_at"

const tagCols = "id, supplier_id, category, quality_standard, created_at, updated_at"

// Store 定义 user-svc 的 MySQL 持久层接口（ca-svc Store 同款模式）。
type Store interface {
	// users 表
	CreateUserTx(ctx context.Context, tx *sql.Tx, u *model.User) error
	GetUserByID(ctx context.Context, userID string) (*model.User, error)
	GetUserByEmail(ctx context.Context, email string) (*model.User, error)
	GetUserByEmployeeNo(ctx context.Context, employeeNo string) (*model.User, error)
	GetUserByCertID(ctx context.Context, certID string) (*model.User, error)
	UpdateCertFields(ctx context.Context, userID, certID, certStatus string, issuedAt *time.Time) error
	UpdateSalesID(ctx context.Context, tx *sql.Tx, userID, salesID string) error
	UpdateUserNameTx(ctx context.Context, tx *sql.Tx, userID, newName string) error
	UpdateUserTx(ctx context.Context, tx *sql.Tx, userID, name, language string) error
	UpdatePasswordTx(ctx context.Context, tx *sql.Tx, userID, newHash string) error
	UpdateStatus(ctx context.Context, userID, status string) error
	UpdateStatusTx(ctx context.Context, tx *sql.Tx, userID, fromStatus, status string) (bool, error)

	// 角色（users.role 列，单角色模型）
	UpdateRoleTx(ctx context.Context, tx *sql.Tx, userID, role string) error
	GetUserIDsByRoles(ctx context.Context, roles []string, activeOnly bool) ([]string, error)

	// 列表查询
	ListCustomers(ctx context.Context, q CustomerQuery) ([]*model.User, int64, error)
	ListCertificates(ctx context.Context, q CertQuery) ([]CertRow, int64, error)
	ListStaff(ctx context.Context, q StaffQuery) ([]*model.User, int64, error)
	ListSuppliers(ctx context.Context, q SupplierQuery) ([]SupplierRow, int64, error)
	ListActiveSales(ctx context.Context) ([]*model.User, error)
	GetSupplierByID(ctx context.Context, supplierID string) (*SupplierRow, error)

	// supplier_tags 表
	GetSupplierTags(ctx context.Context, supplierID string) ([]model.SupplierTag, error)
	GetSupplierTagsTx(ctx context.Context, tx *sql.Tx, supplierID string) ([]model.SupplierTag, error)
	UpsertSupplierTagTx(ctx context.Context, tx *sql.Tx, tag *model.SupplierTag) (bool, error)
	DeleteSupplierTagTx(ctx context.Context, tx *sql.Tx, supplierID, category string) error

	// 聚合查询
	CountCustomersBySales(ctx context.Context) (map[string]int64, error)
	CountNewCustomersBySalesSince(ctx context.Context, since time.Time) (map[string]int64, error)
	GetUserStats(ctx context.Context, start, end *time.Time) (*UserStats, error)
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

// CertQuery 证书列表查询（U13：仅查已签发证书，即 cert_id IS NOT NULL）。
type CertQuery struct {
	Search   string // 邮箱/姓名模糊搜索（LIKE，通配符转义），空=不过滤
	Status   string // cert_status 筛选（active/revoked），空=不过滤
	Page     int
	PageSize int
}

// CertRow 证书列表行（users 冗余三字段 + 邮箱/姓名，GC20 不跨库查 ca_db）。
type CertRow struct {
	UserID       string    `db:"id"`
	Email        string    `db:"email"`
	Name         string    `db:"name"`
	CertID       string    `db:"cert_id"`
	CertStatus   string    `db:"cert_status"`
	CertIssuedAt time.Time `db:"cert_issued_at"`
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

// GetUserByCertID 按证书冗余字段查用户（U13 吊销时定位 users 行），
// 未命中返回 model.ErrUserNotFound。
func (s *mysqlStore) GetUserByCertID(ctx context.Context, certID string) (*model.User, error) {
	return s.getUserBy(ctx, "cert id", "cert_id = ?", certID)
}

// UpdateCertFields 覆盖证书冗余三字段（吊销/补发后同步，U13/U21）。
// 单条 UPDATE 自带原子性，无需事务参数（与 UpdateStatus 同款）。
// issuedAt 为 nil 时写 NULL（防御异常态：不得伪造签发时间，见 certadmin.Revoke）。
func (s *mysqlStore) UpdateCertFields(ctx context.Context, userID, certID, certStatus string, issuedAt *time.Time) error {
	_, err := s.db.ExecContext(ctx,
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

// UpdateUserTx 员工编辑基本信息（U18：与 name 变更事件/同事务；
// 非事务变体已删——客户/员工写入路径均需同事务配 outbox 事件）。
func (s *mysqlStore) UpdateUserTx(ctx context.Context, tx *sql.Tx, userID, name, language string) error {
	_, err := tx.ExecContext(ctx, "UPDATE users SET name = ?, language = ? WHERE id = ?", name, language, userID)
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

// UpdateStatus 变更账号状态（U18 禁用/启用）：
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

// UpdateStatusTx 事务内按前置状态变更账号状态（U20 审核：与 outbox 同事务）。
// 仅当当前状态等于 fromStatus 时更新并返回 true；并发下已被他人变更（或行不存在）
// 则 RowsAffected=0 返回 false——调用方据此拒绝重复审核，防止两个并发审核
// 都通过事务外前置检查后各自写入并发布冲突事件（TOCTOU）。
// MySQL 默认 RowsAffected 语义安全：fromStatus→status 必为真实变更，无"值未变报 0"歧义。
func (s *mysqlStore) UpdateStatusTx(ctx context.Context, tx *sql.Tx, userID, fromStatus, status string) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"UPDATE users SET status = ?, disabled_at = IF(? = 'disabled', NOW(), NULL) WHERE id = ? AND status = ?",
		status, status, userID, fromStatus)
	if err != nil {
		return false, fmt.Errorf("store: update status: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: update status: rows affected: %w", err)
	}
	return affected > 0, nil
}

// ListCustomers 分页查询客户（role=customer），支持邮箱/姓名模糊搜索（通配符转义）
// 与销售过滤。
func (s *mysqlStore) ListCustomers(ctx context.Context, q CustomerQuery) ([]*model.User, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list customers: %w", err)
	}
	base := " FROM users u WHERE u.role = 'customer'"
	args := make([]any, 0, 4)
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := escapeLike(q.Search)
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

	// 三索引切片强制拷贝：args 余量未定时 append 会写穿原底层数组（别名隐患）
	pageArgs := append(args[:len(args):len(args)], limit, offset)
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

// ListCertificates 分页查询已签发证书（U13：cert_id IS NOT NULL，查 users 冗余字段，
// GC20 不跨库查 ca_db），支持状态筛选与邮箱/姓名模糊搜索（通配符转义），
// 按签发时间倒序。
func (s *mysqlStore) ListCertificates(ctx context.Context, q CertQuery) ([]CertRow, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list certificates: %w", err)
	}
	base := " FROM users u WHERE u.cert_id IS NOT NULL"
	args := make([]any, 0, 3)
	if q.Status != "" {
		base += " AND u.cert_status = ?"
		args = append(args, q.Status)
	}
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := escapeLike(q.Search)
		args = append(args, like, like)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list certificates: count: %w", err)
	}

	pageArgs := append(args[:len(args):len(args)], limit, offset)
	rows, err := s.db.QueryContext(ctx,
		"SELECT u.id, u.email, u.name, u.cert_id, u.cert_status, u.cert_issued_at"+base+" ORDER BY u.cert_issued_at DESC LIMIT ? OFFSET ?",
		pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list certificates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var scanned []*CertRow
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, 0, fmt.Errorf("store: list certificates: scan: %w", err)
	}
	items := make([]CertRow, 0, len(scanned))
	for _, r := range scanned {
		items = append(items, *r)
	}
	return items, total, nil
}

// escapeLike 转义 LIKE 通配符（%/\）并包裹 %（U13 证书列表搜索：
// 防用户输入通配符改变匹配语义）；MySQL 默认转义符为反斜杠，无需 ESCAPE 子句。
func escapeLike(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
	return "%" + s + "%"
}

// ListStaff 分页查询员工（5 种员工角色），支持模糊搜索与精确角色过滤。
func (s *mysqlStore) ListStaff(ctx context.Context, q StaffQuery) ([]*model.User, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list staff: %w", err)
	}
	base := " FROM users u WHERE u.role IN ('sales','order_tracker','inspector','admin','senior_admin')"
	args := make([]any, 0, 4)
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := escapeLike(q.Search)
		args = append(args, like, like)
	}
	if q.Role != "" {
		base += " AND u.role = ?"
		args = append(args, q.Role)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list staff: count: %w", err)
	}

	pageArgs := append(args[:len(args):len(args)], limit, offset)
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
	base := " FROM users u WHERE u.role = 'supplier'"
	args := make([]any, 0, 5)
	if q.Status != "" {
		base += " AND u.status = ?"
		args = append(args, q.Status)
	}
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := escapeLike(q.Search)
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

	pageArgs := append(args[:len(args):len(args)], limit, offset)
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

// ListActiveSales 查询全部 active 状态的销售（U8 自动分配候选集）。
// 语言两级过滤与负载/业绩打分在 service 层完成；按创建时间升序返回，
// 保证平分取先创建者时结果确定。
func (s *mysqlStore) ListActiveSales(ctx context.Context) ([]*model.User, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+userCols+" FROM users WHERE role = 'sales' AND status = 'active' ORDER BY created_at ASC, id ASC")
	if err != nil {
		return nil, fmt.Errorf("store: list active sales: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: list active sales: scan: %w", err)
	}
	return users, nil
}

// GetSupplierByID 按 ID 查供应商（含能力标签），非供应商或不存在返回 model.ErrUserNotFound。
func (s *mysqlStore) GetSupplierByID(ctx context.Context, supplierID string) (*SupplierRow, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+userCols+" FROM users WHERE id = ? AND role = 'supplier'",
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

// salesCountRow 按销售 COUNT 聚合行（两个 Count*BySales 方法共用）。
type salesCountRow struct {
	SalesID string `db:"sales_id"`
	Cnt     int64  `db:"cnt"`
}

// scanSalesCounts 执行按销售分组的 COUNT 聚合查询并转为 map（label 仅用于错误上下文）。
func (s *mysqlStore) scanSalesCounts(ctx context.Context, label, query string, args ...any) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", label, err)
	}
	defer func() { _ = rows.Close() }()

	var scanned []*salesCountRow
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("store: %s: scan: %w", label, err)
	}
	counts := make(map[string]int64, len(scanned))
	for _, r := range scanned {
		counts[r.SalesID] = r.Cnt
	}
	return counts, nil
}

// CountCustomersBySales 按销售分组统计当前绑定的 active 客户数（U8 负载因子）。
func (s *mysqlStore) CountCustomersBySales(ctx context.Context) (map[string]int64, error) {
	return s.scanSalesCounts(ctx, "count customers by sales",
		"SELECT sales_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' AND status = 'active' AND sales_id IS NOT NULL GROUP BY sales_id")
}

// CountNewCustomersBySalesSince 按销售分组统计 since 之后新绑定的客户数（U8 业绩因子，近 90 天）。
func (s *mysqlStore) CountNewCustomersBySalesSince(ctx context.Context, since time.Time) (map[string]int64, error) {
	return s.scanSalesCounts(ctx, "count new customers by sales",
		"SELECT sales_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' AND sales_id IS NOT NULL AND created_at >= ? GROUP BY sales_id",
		since)
}

// GetUserStats 聚合 5 维用户统计（GetUserStats gRPC 数据源）。
// start/end 对应 TimeRange 含下限/含上限，非 nil 时全部维度按
// users.created_at 过滤（nil = 该侧不限）。
func (s *mysqlStore) GetUserStats(ctx context.Context, start, end *time.Time) (*UserStats, error) {
	stats := &UserStats{
		RoleDistribution:   make(map[string]int64),
		RegionDistribution: make(map[int8]int64),
	}

	// 1. 总用户数
	if err := s.scanCount(ctx, "SELECT COUNT(*) FROM users", false, start, end, &stats.TotalUsers); err != nil {
		return nil, err
	}

	// 2. 角色分布
	roleSQL, roleArgs := timeFilter("SELECT role, COUNT(*) AS cnt FROM users", false, start, end)
	roleSQL += " GROUP BY role"
	roleRows, err := s.db.QueryContext(ctx, roleSQL, roleArgs...)
	if err != nil {
		return nil, fmt.Errorf("store: get user stats: role distribution: %w", err)
	}
	type roleCount struct {
		RoleName string `db:"role"`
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
		"SELECT COUNT(*) FROM users WHERE role = 'customer' AND status = 'active'",
		true, start, end, &stats.ActiveCustomers); err != nil {
		return nil, err
	}

	// 4. 供应商总数
	if err := s.scanCount(ctx,
		"SELECT COUNT(*) FROM users WHERE role = 'supplier'",
		true, start, end, &stats.TotalSuppliers); err != nil {
		return nil, err
	}

	// 5. 区域分布（customer 角色按 region_id 分组，名称映射由 service 层完成）
	regionSQL, regionArgs := timeFilter("SELECT region_id, COUNT(*) AS cnt FROM users WHERE role = 'customer'", true, start, end)
	regionSQL += " GROUP BY region_id"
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

// scanCount 执行单值 COUNT 查询（含 TimeRange 时间过滤，同 GetUserStats）。
// hasWhere=true 时时间条件用 AND 追加（已有 WHERE），否则用 WHERE。
func (s *mysqlStore) scanCount(ctx context.Context, sqlBase string, hasWhere bool, start, end *time.Time, dest *int64) error {
	query, args := timeFilter(sqlBase, hasWhere, start, end)
	if err := db.ScanValue(s.db.QueryRowContext(ctx, query, args...), dest); err != nil {
		return fmt.Errorf("store: get user stats: count: %w", err)
	}
	return nil
}

// timeFilter 拼接 users.created_at 时间区间过滤片段与参数：
// start/end 均含边界（TimeRange 口径），nil = 该侧不限；
// hasWhere 决定首个条件用 WHERE 还是 AND（GROUP BY 等子句由调用方在返回后追加）。
func timeFilter(base string, hasWhere bool, start, end *time.Time) (string, []any) {
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if start != nil {
		conds = append(conds, "created_at >= ?")
		args = append(args, *start)
	}
	if end != nil {
		conds = append(conds, "created_at <= ?")
		args = append(args, *end)
	}
	if len(conds) == 0 {
		return base, args
	}
	sep := " WHERE "
	if hasWhere {
		sep = " AND "
	}
	return base + sep + strings.Join(conds, " AND "), args
}
