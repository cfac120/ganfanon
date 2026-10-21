package certificate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
)

// ErrStatusNotChanged 表示 UPDATE 条件未命中任何行（如证书已被并发吊销）。
// 调用方应重读记录状态以区分"并发幂等成功"与"记录不存在"。
var ErrStatusNotChanged = errors.New("store: update affected 0 rows")

// RootCARecord 对应 ca_root 表（id=1 单行，存储 CA 根证书和加密私钥）。
type RootCARecord struct {
	ID            int8      `db:"id"`
	CertPEM       string    `db:"cert_pem"`
	PrivateKeyEnc string    `db:"private_key_enc"`
	CreatedAt     time.Time `db:"created_at"`
	UpdatedAt     time.Time `db:"updated_at"`
}

// CertRecord 对应 certificates 表。
// Reason 和 RevokedAt 为指针类型以支持 NULL 值（pkg/db.ScanRows 原生支持指针扫描）。
type CertRecord struct {
	CertID         string     `db:"cert_id"`
	UserID         string     `db:"user_id"`
	Email          string     `db:"email"`
	PublicKeyPEM   string     `db:"public_key_pem"`
	CertificatePEM string     `db:"certificate_pem"`
	SerialNumber   string     `db:"serial_number"`
	Status         string     `db:"status"`
	Reason         *string    `db:"reason"`
	IssuedAt       time.Time  `db:"issued_at"`
	RevokedAt      *time.Time `db:"revoked_at"`
	NotBefore      time.Time  `db:"not_before"`
	NotAfter       time.Time  `db:"not_after"`
	CreatedAt      time.Time  `db:"created_at"`
	UpdatedAt      time.Time  `db:"updated_at"`
}

// Store 定义证书和根 CA 的 MySQL 持久层接口。
type Store interface {
	// Insert 插入一条证书记录。
	Insert(ctx context.Context, r *CertRecord) error

	// FindByCertID 按 cert_id 查询证书，未找到返回 nil, nil。
	FindByCertID(ctx context.Context, certID string) (*CertRecord, error)

	// UpdateStatus 将 active 证书更新为 revoked，同步设置 revoked_at 和 reason。
	// revoked_at 由方法内部取 NOW()，调用方无需传入。
	// 带 status='active' 条件防并发双吊销竞态；affected=0 时返回 ErrStatusNotChanged。
	UpdateStatus(ctx context.Context, certID string, status string, reason string) error

	// GetRootCA 获取根 CA 记录（id=1），未找到返回 nil, nil。
	GetRootCA(ctx context.Context) (*RootCARecord, error)

	// InsertRootCAIgnore 以 INSERT IGNORE 写入根 CA 记录，返回是否实际插入（affected=1）。
	InsertRootCAIgnore(ctx context.Context, r *RootCARecord) (bool, error)
}

// mysqlStore 是 Store 的 *sql.DB 实现。
type mysqlStore struct {
	db *sql.DB
}

// NewMySQLStore 创建 mysqlStore。
func NewMySQLStore(database *sql.DB) *mysqlStore {
	return &mysqlStore{db: database}
}

// Insert 使用 pkg/db.InsertRow 插入证书记录，自动从 db: 标签提取列名。
func (s *mysqlStore) Insert(ctx context.Context, r *CertRecord) error {
	if r == nil {
		return fmt.Errorf("store: Insert: record is nil")
	}
	_, err := db.InsertRow(ctx, s.db, "certificates", r)
	if err != nil {
		return fmt.Errorf("store: insert certificate: %w", err)
	}
	return nil
}

// FindByCertID 按 cert_id 查询证书记录。
func (s *mysqlStore) FindByCertID(ctx context.Context, certID string) (*CertRecord, error) {
	if certID == "" {
		return nil, fmt.Errorf("store: FindByCertID: certID must not be empty")
	}

	rows, err := s.db.QueryContext(ctx,
		"SELECT * FROM certificates WHERE cert_id = ?", certID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: find certificate by id: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []*CertRecord
	if err := db.ScanRows(rows, &results); err != nil {
		return nil, fmt.Errorf("store: scan certificate: %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// UpdateStatus 将 active 证书更新为 revoked 并设置 revoked_at = NOW()。
// revoked_at 由方法内部计算，调用方无需传入——吊销操作总是取当前时间。
// WHERE 带 status='active' 条件：并发双吊销时仅一方 affected=1，
// 另一方 affected=0 返回 ErrStatusNotChanged，由 handler 重读后幂等返回成功。
func (s *mysqlStore) UpdateStatus(ctx context.Context, certID string, status string, reason string) error {
	if certID == "" {
		return fmt.Errorf("store: UpdateStatus: certID must not be empty")
	}

	// NULLIF(?, '') 将空字符串 reason 转为 NULL
	// updated_at = NOW()：000003 去 DEFAULT / ON UPDATE 后由应用侧显式更新（GC56 ③）
	result, err := s.db.ExecContext(ctx,
		`UPDATE certificates
		 SET status = ?, revoked_at = NOW(), reason = NULLIF(?, ''), updated_at = NOW()
		 WHERE cert_id = ? AND status = 'active'`,
		status, reason, certID,
	)
	if err != nil {
		return fmt.Errorf("store: update certificate status: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update certificate status: rows affected: %w", err)
	}
	if affected == 0 {
		return ErrStatusNotChanged
	}
	return nil
}

// GetRootCA 获取根 CA 记录（id=1 单行），未找到返回 nil, nil。
func (s *mysqlStore) GetRootCA(ctx context.Context) (*RootCARecord, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT * FROM ca_root WHERE id = 1",
	)
	if err != nil {
		return nil, fmt.Errorf("store: get root ca: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []*RootCARecord
	if err := db.ScanRows(rows, &results); err != nil {
		return nil, fmt.Errorf("store: scan root ca: %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// InsertRootCAIgnore 以 INSERT IGNORE 写入根 CA 记录，返回是否实际插入。
// 并发场景：多副本同时启动时仅一方 inserted=true，其余方应重新 SELECT 读回胜出者。
func (s *mysqlStore) InsertRootCAIgnore(ctx context.Context, r *RootCARecord) (bool, error) {
	if r == nil {
		return false, fmt.Errorf("store: InsertRootCAIgnore: record is nil")
	}

	// created_at / updated_at 显式写入：000003 去掉列 DEFAULT 后 strict mode 下依赖默认值必失败
	result, err := s.db.ExecContext(ctx,
		`INSERT IGNORE INTO ca_root (id, cert_pem, private_key_enc, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?)`,
		r.ID, r.CertPEM, r.PrivateKeyEnc, r.CreatedAt, r.UpdatedAt,
	)
	if err != nil {
		return false, fmt.Errorf("store: insert root ca ignore: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: insert root ca ignore: rows affected: %w", err)
	}
	return affected == 1, nil
}
