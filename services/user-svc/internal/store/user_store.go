// Package store 定义 user-svc 的 MySQL 持久层。
// 仅做持久化（SQL + 扫描 + 事务包装），不含业务规则（§4.2 架构分层约定）；
// Store 接口集中定义于此文件顶部，service 层依赖接口便于 mock。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// userCols / tagCols 显式列清单，与迁移 SQL 列一一对应（U1 19 列）。
const userCols = "id, email, name, password_hash, region_id, country, language, role, status, sales_id, sales_bound_at, employee_no, cert_id, cert_status, cert_issued_at, must_change_password, disabled_at, created_at, updated_at"

const tagCols = "supplier_id, category, quality_standard, updated_at"

// ErrDeadLetterNotFound 死信行不存在（replay / 详情定位失败）。
var ErrDeadLetterNotFound = errors.New("store: dead letter not found")

// Store 定义 user-svc 的 MySQL 持久层接口（ca-svc Store 同款模式）。
type Store interface {
	// users 表
	CreateUserTx(ctx context.Context, tx *sql.Tx, u *model.User) error
	GetUserByID(ctx context.Context, userID string) (*model.User, error)
	GetUserByEmail(ctx context.Context, email string) (*model.User, error)
	GetUserByEmployeeNo(ctx context.Context, employeeNo string) (*model.User, error)
	GetUserByCertID(ctx context.Context, certID string) (*model.User, error)
	// SetCertFields 补发路径：仅当 users.cert_id 仍为 oldCertID 时三字段整体覆盖为新证
	// （cert_status 取签发响应，U21 ③）；返回 false = CAS 失败（并发补发/已换证）。
	SetCertFields(ctx context.Context, userID, oldCertID, certID, certStatus string, issuedAt *time.Time, now time.Time) (bool, error)
	// MarkCertRevoked 吊销落定回写（U4 守卫条件）：仅当 users.cert_id 仍等于被吊销
	// cert_id 时置 cert_status='revoked'；返回 affected（0 = 守卫不满足 / 无对应行）。
	MarkCertRevoked(ctx context.Context, certID string, now time.Time) (bool, error)
	// UpdateSalesID 原子绑定销售：同一条 UPDATE 校验客户角色与目标销售仍 active；
	// 返回 false = 条件不满足（并发禁用/改角色），调用方按冲突处理。
	UpdateSalesID(ctx context.Context, tx *sql.Tx, userID, salesID string, now time.Time) (bool, error)
	// EnsureActiveSalesTx 在注册事务内以共享锁复核目标销售仍为 active。
	EnsureActiveSalesTx(ctx context.Context, tx *sql.Tx, salesID string) (bool, error)
	// GetUserByIDTx 在事务内按 ID 读取用户；forUpdate=true 时加行锁，供事件快照与
	// 并发状态变更串行化。
	GetUserByIDTx(ctx context.Context, tx *sql.Tx, userID string, forUpdate bool) (*model.User, error)
	UpdateUserNameTx(ctx context.Context, tx *sql.Tx, userID, newName string, now time.Time) error
	// UpdateProfileTx 局部字段更新（U18 员工编辑 / U19 供应商编辑）：nil 指针 = 不变更；
	// 一律显式写 updated_at（GC56 ③：应用侧更新，SQL 不依赖 ON UPDATE）。
	UpdateProfileTx(ctx context.Context, tx *sql.Tx, userID string, name, language, country *string, regionID *int8, now time.Time) error
	// UpdatePasswordTx 改写口令哈希；mustChange 为该行 must_change_password 的新值
	// （改密 / 自助重置传 0，管理员重置口令传 1，U6 / U18b）。
	UpdatePasswordTx(ctx context.Context, tx *sql.Tx, userID, newHash string, mustChange bool, now time.Time) error
	UpdateStatus(ctx context.Context, userID, status string, now time.Time) error
	UpdateStatusTx(ctx context.Context, tx *sql.Tx, userID, fromStatus, status string, now time.Time) (bool, error)
	// ReactivateSeedAdminTx 恢复被禁用的 senior_admin 引导账号：重置口令与资料、
	// 置 active + must_change_password=1，并清空证书三字段（U18a）。
	ReactivateSeedAdminTx(ctx context.Context, tx *sql.Tx, userID, passwordHash, name, employeeNo, country, language string, regionID int8, now time.Time) (bool, error)

	// 角色（users.role 列，单角色模型）
	UpdateRoleTx(ctx context.Context, tx *sql.Tx, userID, role string, now time.Time) error
	GetUserIDsByRoles(ctx context.Context, roles []string, activeOnly bool) ([]string, error)
	// ListActiveUserIDsByRole 按角色列 active 用户 ID（gRPC ListUserIDsByRole，U10）；
	// regionID > 0 时叠加区域过滤，0 = 不限（哨兵口径）。
	ListActiveUserIDsByRole(ctx context.Context, role string, regionID int8) ([]string, error)
	// GetUserContacts 批量取联系信息（gRPC ListUsersByIDs，U10 ②：user_id/email/name/language）。
	GetUserContacts(ctx context.Context, ids []string) ([]UserContactRow, error)

	// 列表查询
	ListCustomers(ctx context.Context, q CustomerQuery) ([]*model.User, int64, error)
	ListCertificates(ctx context.Context, q CertQuery) ([]CertRow, int64, error)
	ListStaff(ctx context.Context, q StaffQuery) ([]*model.User, int64, error)
	ListSuppliers(ctx context.Context, q SupplierQuery) ([]SupplierRow, int64, error)
	ListActiveSales(ctx context.Context) ([]*model.User, error)
	GetSupplierByID(ctx context.Context, supplierID string) (*SupplierRow, error)
	// ListSuppliersWithTags 全量供应商（status != pending_review）+ 标签聚合，
	// 供 U22 每日全量快照（含无标签供应商）。
	ListSuppliersWithTags(ctx context.Context) ([]SupplierRow, error)
	// ListSuppliersWithTagsForSnapshotTx 在同一事务内加共享锁读取全量供应商与标签，
	// 保证快照载荷一致且阻塞并发状态/标签变更到快照提交之后。
	ListSuppliersWithTagsForSnapshotTx(ctx context.Context, tx *sql.Tx) ([]SupplierRow, error)
	// ListEmployeeOptions 员工选项（U18 options 端点：minimal {user_id, name, employee_no}，
	// 按 name 升序；role 由服务层校验后传入）。
	ListEmployeeOptions(ctx context.Context, role string) ([]EmployeeOption, error)

	// supplier_tags 表
	GetSupplierTags(ctx context.Context, supplierID string) ([]model.SupplierTag, error)
	GetSupplierTagsTx(ctx context.Context, tx *sql.Tx, supplierID string) ([]model.SupplierTag, error)
	UpsertSupplierTagTx(ctx context.Context, tx *sql.Tx, supplierID, category string, qualityStandard int, now time.Time) error
	DeleteSupplierTagTx(ctx context.Context, tx *sql.Tx, supplierID, category string) (bool, error)

	// 聚合查询
	CountCustomersBySales(ctx context.Context) (map[string]int64, error)
	CountNewCustomersBySalesSince(ctx context.Context, since time.Time) (map[string]int64, error)
	CountUnassignedCustomers(ctx context.Context, start, end *time.Time) (int64, error)
	GetUserStats(ctx context.Context, start, end *time.Time) (*UserStats, error)

	// 死信（发布侧 outbox_dead_letter，OR20 ④；user-svc 无消费侧死信）
	ListDeadLetters(ctx context.Context, page, pageSize int) ([]DeadLetterRow, int64, error)
	GetDeadLetter(ctx context.Context, id string) (*DeadLetterRow, error)

	// MarkSupplierSnapshotRunTx 占用某上海自然日的全量快照执行权。
	// 与全量 outbox 写入同一事务：唯一键冲突返回 false（当日已成功），事务回滚则下次可重试。
	MarkSupplierSnapshotRunTx(ctx context.Context, tx *sql.Tx, runDate string, now time.Time) (bool, error)
}

// CustomerQuery 客户列表查询（role 固定 customer；§9.1 L979 筛选参数集）。
type CustomerQuery struct {
	Search   string // 邮箱/姓名模糊搜索（LIKE），空=不过滤
	Status   string // 状态过滤，空=不过滤
	RegionID int    // 区域过滤，0=不过滤
	SalesID  string // 仅查绑定该销售的客户，空=不过滤
	// SalesIDUnassigned：sales_id=unassigned 待分配清单（§9.1 L979）——
	// 取 sales_id IS NULL 的客户，不受销售数据范围限制（其本就无归属销售）。
	SalesIDUnassigned bool
	Page              int // 1-based，经 db.Paginate 归一化
	PageSize          int
}

// StaffQuery 员工列表查询（role 限定 4 种员工角色；§9.1 L982 筛选参数集）。
type StaffQuery struct {
	Search   string // 姓名/邮箱/工号模糊搜索，空=不过滤
	Role     string // 精确角色过滤，空=全部员工角色
	Status   string // 状态过滤，空=不过滤
	Page     int
	PageSize int
}

// SupplierQuery 供应商列表查询（role 固定 supplier；§9.1 L989 筛选参数集）。
type SupplierQuery struct {
	Search      string // 姓名/邮箱模糊搜索，空=不过滤
	Status      string // 账号状态过滤（U20 待审核列表），空=不过滤
	RegionID    int    // 区域过滤，0=不过滤
	TagCategory string // category（L1 材质 code），命中含该标签者，空=不过滤
	Page        int
	PageSize    int
}

// CertQuery 证书列表查询（U21 ①：仅查已签发证书，即 cert_id IS NOT NULL）。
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

// EmployeeOption 员工选项行（U18 options 端点 minimal 结构）。
type EmployeeOption struct {
	ID         string  `db:"id"`
	Name       string  `db:"name"`
	EmployeeNo *string `db:"employee_no"`
}

// UserContactRow gRPC ListUsersByIDs 的联系信息行（U10 ②）。
type UserContactRow struct {
	ID       string `db:"id"`
	Email    string `db:"email"`
	Name     string `db:"name"`
	Language string `db:"language"`
}

// DeadLetterRow 发布侧死信行（outbox_dead_letter，OB5 / OR20 ④）。
type DeadLetterRow struct {
	ID                string          `db:"id"`
	OriginalID        string          `db:"original_id"`
	AggregateID       string          `db:"aggregate_id"`
	EventType         string          `db:"event_type"`
	Payload           json.RawMessage `db:"payload"`
	DeliveryAttempts  int             `db:"delivery_attempts"`
	TraceContext      json.RawMessage `db:"trace_context"`
	ErrorMessage      string          `db:"error_message"`
	OriginalCreatedAt time.Time       `db:"original_created_at"`
	MovedAt           time.Time       `db:"moved_at"`
}

// UserStats GetUserStats 的聚合结果（proto GetUserStatsResponse 对应）。
// region_distribution 存 region_id→count，区域名称映射由 grpc 层用 locale.RegionName 完成。
type UserStats struct {
	TotalUsers          int64
	RoleDistribution    map[string]int64
	ActiveCustomers     int64
	TotalSuppliers      int64
	RegionDistribution  map[int16]int64
	UnassignedCustomers int64
}

// queryer 统一 *sql.DB / *sql.Tx 的查询面，供事务内外共用同一读实现。
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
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

// ListCustomers 分页查询客户（role=customer），支持邮箱/姓名模糊搜索（通配符转义）、
// 状态 / 区域 / 销售过滤与 sales_id=unassigned 待分配清单（§9.1 L979）。
func (s *mysqlStore) ListCustomers(ctx context.Context, q CustomerQuery) ([]*model.User, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list customers: %w", err)
	}
	base := " FROM users u WHERE u.role = 'customer'"
	args := make([]any, 0, 6)
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ?)"
		like := escapeLike(q.Search)
		args = append(args, like, like)
	}
	if q.Status != "" {
		base += " AND u.status = ?"
		args = append(args, q.Status)
	}
	if q.RegionID != 0 {
		base += " AND u.region_id = ?"
		args = append(args, q.RegionID)
	}
	switch {
	case q.SalesIDUnassigned:
		base += " AND u.sales_id IS NULL"
	case q.SalesID != "":
		base += " AND u.sales_id = ?"
		args = append(args, q.SalesID)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list customers: count: %w", err)
	}

	// 三索引切片强制拷贝：args 余量未定时 append 会写穿原底层数组（别名隐患）
	pageArgs := append(args[:len(args):len(args)], limit, offset)
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+base+" ORDER BY u.created_at DESC, u.id DESC LIMIT ? OFFSET ?", pageArgs...)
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

// ListCertificates 分页查询已签发证书（U21 ①：cert_id IS NOT NULL，查 users 冗余字段，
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
		"SELECT u.id, u.email, u.name, u.cert_id, u.cert_status, u.cert_issued_at"+base+" ORDER BY u.cert_issued_at DESC, u.id DESC LIMIT ? OFFSET ?",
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

// escapeLike 转义 LIKE 通配符（%/\）并包裹 %（U21 ① 搜索：
// 防用户输入通配符改变匹配语义）；MySQL 默认转义符为反斜杠，无需 ESCAPE 子句。
func escapeLike(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
	return "%" + s + "%"
}

// ListStaff 分页查询员工（4 种内部员工角色），支持姓名/邮箱/工号模糊搜索、
// 精确角色与状态过滤（§9.1 L982）。
func (s *mysqlStore) ListStaff(ctx context.Context, q StaffQuery) ([]*model.User, int64, error) {
	limit, offset, err := db.Paginate(q.Page, q.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list staff: %w", err)
	}
	base := " FROM users u WHERE u.role IN ('sales','inspector','admin','senior_admin')"
	args := make([]any, 0, 5)
	if q.Search != "" {
		base += " AND (u.email LIKE ? OR u.name LIKE ? OR u.employee_no LIKE ?)"
		like := escapeLike(q.Search)
		args = append(args, like, like, like)
	}
	if q.Role != "" {
		base += " AND u.role = ?"
		args = append(args, q.Role)
	}
	if q.Status != "" {
		base += " AND u.status = ?"
		args = append(args, q.Status)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*)"+base, args...), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list staff: count: %w", err)
	}

	pageArgs := append(args[:len(args):len(args)], limit, offset)
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+base+" ORDER BY u.created_at DESC, u.id DESC LIMIT ? OFFSET ?", pageArgs...)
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
	args := make([]any, 0, 6)
	if q.Status != "" {
		base += " AND u.status = ?"
		args = append(args, q.Status)
	}
	if q.RegionID != 0 {
		base += " AND u.region_id = ?"
		args = append(args, q.RegionID)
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
	rows, err := s.db.QueryContext(ctx, "SELECT "+userCols+base+" ORDER BY u.created_at DESC, u.id DESC LIMIT ? OFFSET ?", pageArgs...)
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

// ListSuppliersWithTags 全量供应商（status != pending_review，含 disabled）+ 标签聚合，
// 供 U22 每日 00:00 full_snapshot=true 全量快照（pending_review 不进 sourcing 名录）。
func (s *mysqlStore) ListSuppliersWithTags(ctx context.Context) ([]SupplierRow, error) {
	return s.listSuppliersWithTags(ctx, s.db, "")
}

func (s *mysqlStore) ListSuppliersWithTagsForSnapshotTx(ctx context.Context, tx *sql.Tx) ([]SupplierRow, error) {
	return s.listSuppliersWithTags(ctx, tx, " FOR SHARE")
}

func (s *mysqlStore) listSuppliersWithTags(ctx context.Context, q queryer, suffix string) ([]SupplierRow, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT "+userCols+" FROM users WHERE role = 'supplier' AND status != 'pending_review' ORDER BY id ASC"+suffix)
	if err != nil {
		return nil, fmt.Errorf("store: list suppliers with tags: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var users []*model.User
	if err := db.ScanRows(rows, &users); err != nil {
		return nil, fmt.Errorf("store: list suppliers with tags: scan: %w", err)
	}

	tagsBySupplier, err := s.tagsBySuppliersWith(ctx, q, users, suffix)
	if err != nil {
		return nil, err
	}

	items := make([]SupplierRow, 0, len(users))
	for _, u := range users {
		items = append(items, SupplierRow{User: *u, Tags: tagsBySupplier[u.ID]})
	}
	return items, nil
}

// ListEmployeeOptions 员工选项查询（U18 options：OR15 指派驻场监造下拉数据源，
// 按 name 升序）；role 由服务层限定（§9.1 L985 仅 inspector），此处不复核。
func (s *mysqlStore) ListEmployeeOptions(ctx context.Context, role string) ([]EmployeeOption, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, name, employee_no FROM users WHERE role = ? AND status = 'active' ORDER BY name ASC, id ASC",
		role)
	if err != nil {
		return nil, fmt.Errorf("store: list employee options: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var opts []*EmployeeOption
	if err := db.ScanRows(rows, &opts); err != nil {
		return nil, fmt.Errorf("store: list employee options: scan: %w", err)
	}
	items := make([]EmployeeOption, 0, len(opts))
	for _, o := range opts {
		items = append(items, *o)
	}
	return items, nil
}

// ListActiveUserIDsByRole 按角色列 active 用户 ID（gRPC ListUserIDsByRole，U10 /
// PR14 发券客户清单）；regionID > 0 时叠加区域过滤（0 = 不限区域，U10 ④ 哨兵）。
func (s *mysqlStore) ListActiveUserIDsByRole(ctx context.Context, role string, regionID int8) ([]string, error) {
	query := "SELECT id FROM users WHERE role = ? AND status = 'active'"
	args := []any{role}
	if regionID > 0 {
		query += " AND region_id = ?"
		args = append(args, regionID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list active user ids by role: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	if err := db.ScanValues(rows, &ids); err != nil {
		return nil, fmt.Errorf("store: list active user ids by role: scan: %w", err)
	}
	return ids, nil
}

// GetUserContacts 批量取联系信息（gRPC ListUsersByIDs，U10 ②）：
// 未命中的 id 自然省略（IN 子句不命中即无行），返回顺序不保证与请求同序。
func (s *mysqlStore) GetUserContacts(ctx context.Context, ids []string) ([]UserContactRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	clause, args, err := db.InClause("id", toAnySlice(ids))
	if err != nil {
		return nil, fmt.Errorf("store: get user contacts: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, email, name, language FROM users WHERE "+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("store: get user contacts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var contacts []*UserContactRow
	if err := db.ScanRows(rows, &contacts); err != nil {
		return nil, fmt.Errorf("store: get user contacts: scan: %w", err)
	}
	items := make([]UserContactRow, 0, len(contacts))
	for _, c := range contacts {
		items = append(items, *c)
	}
	return items, nil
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

// CountNewCustomersBySalesSince 按销售分组统计 since 之后新绑定的客户数
// （U8 业绩因子，近 90 天；聚合依据 sales_bound_at——绑定时刻，U1 / U3 / U17）。
func (s *mysqlStore) CountNewCustomersBySalesSince(ctx context.Context, since time.Time) (map[string]int64, error) {
	return s.scanSalesCounts(ctx, "count new customers by sales",
		"SELECT sales_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' AND sales_id IS NOT NULL AND sales_bound_at >= ? GROUP BY sales_id",
		since)
}

// CountUnassignedCustomers 无绑定销售客户数（U8 / U14：账号全量计数，
// 仅叠加 role=customer + sales_id IS NULL，不加 status 过滤）。
func (s *mysqlStore) CountUnassignedCustomers(ctx context.Context, start, end *time.Time) (int64, error) {
	query, args := timeFilter("SELECT COUNT(*) FROM users WHERE role = 'customer' AND sales_id IS NULL", true, start, end)
	var n int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, query, args...), &n); err != nil {
		return 0, fmt.Errorf("store: count unassigned customers: %w", err)
	}
	return n, nil
}

// GetUserStats 聚合 Dashboard 统计（GetUserStats gRPC 数据源，U14）。
// start/end 对应 TimeRange 含下限/含上限，非 nil 时全部维度按
// users.created_at 过滤（nil = 该侧不限）。各维度 status 口径见 U14：
// 仅 active_customers 叠加 status='active'，其余（含 unassigned）为账号全量计数。
func (s *mysqlStore) GetUserStats(ctx context.Context, start, end *time.Time) (*UserStats, error) {
	stats := &UserStats{
		RoleDistribution:   make(map[string]int64),
		RegionDistribution: make(map[int16]int64),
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

	// 3. 活跃客户数（role=customer 且 status=active——唯一叠加 status 的维度）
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

	// 5. 区域分布（customer 角色按 region_id 分组，名称映射由 grpc 层完成）
	regionSQL, regionArgs := timeFilter("SELECT region_id, COUNT(*) AS cnt FROM users WHERE role = 'customer'", true, start, end)
	regionSQL += " GROUP BY region_id"
	regionRows, err := s.db.QueryContext(ctx, regionSQL, regionArgs...)
	if err != nil {
		return nil, fmt.Errorf("store: get user stats: region distribution: %w", err)
	}
	type regionCount struct {
		RegionID int16 `db:"region_id"`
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

	// 6. 无绑定销售客户数（U8 / U14）
	unassigned, err := s.CountUnassignedCustomers(ctx, start, end)
	if err != nil {
		return nil, err
	}
	stats.UnassignedCustomers = unassigned

	return stats, nil
}

// ListDeadLetters 分页查询发布侧死信（OR20 ④：user-svc 仅覆盖 outbox_dead_letter），
// 按 moved_at 倒序。
// MarkSupplierSnapshotRunTx 以 run_date 主键占用当日快照执行权；唯一冲突即当日已成功。
func (s *mysqlStore) MarkSupplierSnapshotRunTx(ctx context.Context, tx *sql.Tx, runDate string, now time.Time) (bool, error) {
	_, err := tx.ExecContext(ctx,
		"INSERT INTO supplier_snapshot_runs (run_date, created_at) VALUES (?, ?)",
		runDate, now)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			return false, nil
		}
		return false, fmt.Errorf("store: mark supplier snapshot run: %w", err)
	}
	return true, nil
}

func (s *mysqlStore) ListDeadLetters(ctx context.Context, page, pageSize int) ([]DeadLetterRow, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters: %w", err)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM outbox_dead_letter"), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters: count: %w", err)
	}

	rows, err := s.db.QueryContext(ctx,
		"SELECT id, original_id, aggregate_id, event_type, payload, delivery_attempts, trace_context, error_message, original_created_at, moved_at FROM outbox_dead_letter ORDER BY moved_at DESC, id DESC LIMIT ? OFFSET ?",
		limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var scanned []*DeadLetterRow
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters: scan: %w", err)
	}
	items := make([]DeadLetterRow, 0, len(scanned))
	for _, r := range scanned {
		items = append(items, *r)
	}
	return items, total, nil
}

// GetDeadLetter 按 ID 查发布侧死信行，未命中返回 ErrDeadLetterNotFound。
func (s *mysqlStore) GetDeadLetter(ctx context.Context, id string) (*DeadLetterRow, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, original_id, aggregate_id, event_type, payload, delivery_attempts, trace_context, error_message, original_created_at, moved_at FROM outbox_dead_letter WHERE id = ?",
		id)
	if err != nil {
		return nil, fmt.Errorf("store: get dead letter: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var scanned []*DeadLetterRow
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("store: get dead letter: scan: %w", err)
	}
	if len(scanned) == 0 {
		return nil, ErrDeadLetterNotFound
	}
	return scanned[0], nil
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
