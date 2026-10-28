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

	// Revoke 把 active 证书置为 revoked，同语句写 revoked_at / updated_at 与 reason。
	// 方法名只表达「吊销」这一个合法迁移（CA4 / CA7 ENUM('active','revoked')），
	// 不接 status 形参——否则调用方可传 'active' 产出「status=active 但 revoked_at 非空」的矛盾行，
	// 而 CA9 as-of 的第 ③ 段判据正是 revoked_at。
	// 时刻由调用方传入（GC56 ③ 应用侧显式更新 + ④ 时钟域单一：不得同一语句内混用 DB NOW()
	// 与应用侧参数时间，否则 revoked_at 与调用方 verify_at 不在同一时钟域）。
	// 带 status='active' 条件防并发双吊销；affected=0 时返回 ErrStatusNotChanged。
	Revoke(ctx context.Context, certID string, reason string, revokedAt time.Time) error

	// GetRootCA 获取根 CA 记录（id=1），未找到返回 nil, nil。
	GetRootCA(ctx context.Context) (*RootCARecord, error)

	// InsertRootCAIgnore 以 INSERT IGNORE 写入根 CA 记录，返回是否实际插入（affected=1）。
	InsertRootCAIgnore(ctx context.Context, r *RootCARecord) (bool, error)
}

// mysqlStore 是 Store 的 *sql.DB 实现。
type mysqlStore struct {
	db *sql.DB
}

// NewMySQLStore 创建 Store 的 MySQL 实现（返回接口而非具体类型，便于调用方声明与替换）。
func NewMySQLStore(database *sql.DB) Store {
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

// Revoke 把 active 证书置为 revoked，revoked_at / updated_at 均取调用方传入的时刻。
// 时刻不取 DB NOW()：GC56 ③ 要求时间列应用侧显式更新，④ 钉死 UTC——CA9 as-of 拿
// revoked_at 与调用方传入的 verify_at 比较，两者必须同处应用时钟域（与 contract.MarkSignedTx 同源）。
// WHERE 带 status='active' 条件：并发双吊销时仅一方 affected=1，
// 另一方 affected=0 返回 ErrStatusNotChanged，由调用方重读后幂等返回成功。
func (s *mysqlStore) Revoke(ctx context.Context, certID string, reason string, revokedAt time.Time) error {
	if certID == "" {
		return fmt.Errorf("store: Revoke: certID must not be empty")
	}
	if revokedAt.IsZero() {
		return fmt.Errorf("store: Revoke: revokedAt must not be zero")
	}

	// NULLIF(?, '') 将空字符串 reason 转为 NULL
	// 三列同取一个时刻：status / revoked_at / updated_at 的变更属同一次吊销操作（GC56 ③）
	result, err := s.db.ExecContext(ctx,
		`UPDATE certificates
		 SET status = 'revoked', revoked_at = ?, updated_at = ?, reason = NULLIF(?, '')
		 WHERE cert_id = ? AND status = 'active'`,
		revokedAt, revokedAt, reason, certID,
	)
	if err != nil {
		return fmt.Errorf("store: revoke certificate: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: revoke certificate: rows affected: %w", err)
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

	// created_at / updated_at 显式写入：CA1 列无 DEFAULT，strict mode 下依赖默认值必失败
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
