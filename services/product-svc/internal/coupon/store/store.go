// Package store 定义优惠券域持久化接口（GC25：store 纯持久化，业务判据在 service）。
package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
)

// 哨兵错误（调用方以 errors.Is 判定）。
var (
	ErrNotFound        = errors.New("coupon store: not found")
	ErrNameExists      = errors.New("coupon store: template name already exists") // PR12 409
	ErrDuplicateIssue  = errors.New("coupon store: instance already issued")      // PR14 ① 唯一键冲突 → 跳过不中断
	ErrDuplicateRedeem = errors.New("coupon store: usage already exists")         // PR17 幂等键冲突
)

// IssueStatRow 是发放统计分组行（§9.2 GET /admin/coupons/stats 数据源，PR14 / AD59）。
type IssueStatRow struct {
	TemplateID   string
	IssuedCount  int64
	UsedCount    int64
	ExpiredCount int64
}

// DeadLetterRow 是消费侧死信行（OR20 ④ 响应字段）。
type DeadLetterRow struct {
	ID               string
	EventID          string
	EventType        string
	Topic            string
	ConsumerGroup    string
	Payload          []byte
	TraceContext     []byte
	ErrorMessage     string
	DeliveryAttempts int
	CreatedAt        time.Time
}

// Store 是优惠券域持久化接口（单库单服务聚合接口，ST10 ① 不拆大接口）。
type Store interface {
	// 模板
	CreateTemplateTx(ctx context.Context, tx *sql.Tx, t model.CouponTemplate) error // name UNIQUE 冲突 → ErrNameExists（PR12 409）
	UpdateTemplateTx(ctx context.Context, tx *sql.Tx, t model.CouponTemplate) error // 改名撞 uk_name 同 → ErrNameExists（含软删行）
	GetTemplate(ctx context.Context, id string) (*model.CouponTemplate, error)      // ErrNotFound
	ListTemplates(ctx context.Context, onlyEnabled bool, page, pageSize int) ([]model.CouponTemplate, int64, error)
	ListOrderTriggeredTemplates(ctx context.Context) ([]model.CouponTemplate, error) // enabled=1 AND trigger_type='order_completed'（PR14 ②）
	ListSchedulableTemplates(ctx context.Context) ([]model.CouponTemplate, error)    // enabled=1 AND schedule_type!='none'（PR14 ①）
	// 发放
	CountInstancesForUpdateTx(ctx context.Context, tx *sql.Tx, templateID string) (int64, error)                       // 先锁模板行再 COUNT(*)（PR14 配额串行点）
	ListIssuedCustomerIDsTx(ctx context.Context, tx *sql.Tx, templateID, scheduleDate string) (map[string]bool, error) // PR14 ①「已执行」判定：已覆盖接收人集合，服务层与当轮解析清单求差得未覆盖户（逐户续发）
	InsertInstanceTx(ctx context.Context, tx *sql.Tx, i model.CouponInstance) error                                    // UNIQUE 冲突 → ErrDuplicateIssue（续发跳过）
	GetInstance(ctx context.Context, id string) (*model.CouponInstance, error)
	ListAvailable(ctx context.Context, customerID string) ([]model.CouponInstance, error) // status='unused' AND NOW() ∈ [valid_from, expires_at] ORDER BY expires_at ASC
	// 核销 / 回滚
	MarkUsedTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) (bool, error)        // status='unused' 且 valid_from<=now<=expires_at → rows>0（PR17 行锁）
	InsertUsageTx(ctx context.Context, tx *sql.Tx, u model.CouponUsage) error                  // idempotency_key UNIQUE 冲突 → ErrDuplicateRedeem
	GetUsageByIdempotencyKey(ctx context.Context, orderID string) (*model.CouponUsage, error)  // 幂等查询权威源（PR18，读 DB）
	DeleteUsageTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.CouponUsage, error) // 回滚删除，返回被删行（PR19）
	RestoreInstanceTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) error         // status='unused', used_at=NULL, 视 expires_at 清 expiry_notified_at（PR19）
	// 定时扫描（PR10）
	ListExpiringInstances(ctx context.Context, windowStart, after time.Time, afterID string, limit int) ([]model.CouponInstance, error) // 3 天窗口内按 (expires_at,id) keyset 分页
	SetExpiryEventIDTx(ctx context.Context, tx *sql.Tx, id, eventID string) error
	MarkExpiryNotifiedTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) error
	FlipExpired(ctx context.Context) (int64, error) // 幂等翻转
	// 统计（§9.2）
	IssueStats(ctx context.Context, templateID *string, from, to *time.Time, page, pageSize int) ([]IssueStatRow, int64, error)
	ListUsages(ctx context.Context, page, pageSize int) ([]model.CouponUsage, int64, error)
	// 死信（OR20 ④ 消费侧）
	ListDeadLetters(ctx context.Context, page, pageSize int) ([]DeadLetterRow, int64, error)
	GetDeadLetter(ctx context.Context, id string) (*DeadLetterRow, error)
}

// NewMySQLStore 创建 MySQL 实现（*sql.DB 由组件⑨ 注入）。
func NewMySQLStore(db *sql.DB) Store {
	return &mysqlStore{db: db}
}
