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

	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
)

// userCols / tagCols 显式列清单，与迁移 SQL 列一一对应（U1 19 列）。
const userCols = "id, email, name, password_hash, region_id, country, language, role, status, sales_id, sales_bound_at, employee_no, cert_id, cert_status, cert_issued_at, must_change_password, disabled_at, created_at, updated_at"

const tagCols = "supplier_id, category, quality_standard, updated_at"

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
