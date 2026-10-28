package contract

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/go-sql-driver/mysql"
)

// ErrDuplicateKey 表示 INSERT 命中 UNIQUE 约束（MySQL 1062）。
// contracts.order_id / signatures.order_id 的 UNIQUE 索引是 CT8 幂等的数据库层权威判据，
// 应用层 errors.Is(err, ErrDuplicateKey) 即可走幂等返回分支（判空只是加速）。
var ErrDuplicateKey = errors.New("store: duplicate key")

// ErrStatusNotChanged 表示 UPDATE 的 CAS 条件未命中任何行。
// 调用方须重读记录分类：已 voided → 幂等成功；记录不存在 → NotFound；其余 → 服务端不一致。
var ErrStatusNotChanged = errors.New("store: update affected 0 rows")

// IsDuplicateKey 判定错误是否为 MySQL 1062（重复键），支持 %w 包装链。
func IsDuplicateKey(err error) bool {
	mysqlErr, ok := errors.AsType[*mysql.MySQLError](err)
	return ok && mysqlErr.Number == 1062
}

// Store 定义合同与签名的 MySQL 持久层接口。
// 事务由 service 层经注入的 TxFunc（pkg/db.WithTx 抽象，D8）开启——store 不开事务、
// 不含业务规则（GC25：store 纯持久化）。
type Store interface {
	// CreateContract 插入一条合同记录；order_id 冲突（1062）→ ErrDuplicateKey。
	CreateContract(ctx context.Context, r *ContractRecord) error

	// FindContractByOrderID 按 order_id 查询合同全行（含 content，仅渲染幂等命中与
	// 签章重算哈希用），未找到返回 (nil, nil)（同 FindByCertID 范式）。
	FindContractByOrderID(ctx context.Context, orderID string) (*ContractRecord, error)

	// FindContractMetaByOrderID 按 order_id 查询合同元数据（显式列清单、不取 content LONGTEXT），
	// 未找到返回 (nil, nil)。作废 / 状态查询两条只读路径走本方法。
	FindContractMetaByOrderID(ctx context.Context, orderID string) (*ContractMeta, error)

	// VoidContract 将 generated / signed 合同 CAS 置为 voided，同语句写 voided_at 与 updated_at。
	// 两列取同一应用侧时刻（GC56 ③/④）：不在 SQL 里取 NOW()，否则同一 UPDATE 内混用两套
	// 时钟，与 MarkSignedTx / certificate.Revoke 的口径也不一致。
	// affected=0 → ErrStatusNotChanged（调用方重读分类：已 voided 幂等 / 不存在 NotFound）。
	VoidContract(ctx context.Context, orderID string, voidedAt time.Time) error

	// FindSignatureByOrderID 按 order_id 查询签名行，未找到返回 (nil, nil)。
	FindSignatureByOrderID(ctx context.Context, orderID string) (*SignatureRecord, error)

	// 以下为事务变体（接受 *sql.Tx，由 service 层在 WithTx 闭包内调用）：
	FindContractByOrderIDTx(ctx context.Context, tx *sql.Tx, orderID string) (*ContractRecord, error)
	FindSignatureByOrderIDTx(ctx context.Context, tx *sql.Tx, orderID string) (*SignatureRecord, error)

	// MarkSignedTx 将 generated 合同 CAS 置为 signed（status='generated' 条件），
	// 同步写 signed_at 与 updated_at；affected=0 → ErrStatusNotChanged。
	MarkSignedTx(ctx context.Context, tx *sql.Tx, orderID string, signedAt time.Time) error

	// InsertSignatureTx 事务内插入签名行；order_id 冲突（1062）→ ErrDuplicateKey。
	InsertSignatureTx(ctx context.Context, tx *sql.Tx, r *SignatureRecord) error
}

// mysqlStore 是 Store 的 *sql.DB 实现。
type mysqlStore struct {
	db *sql.DB
}

// NewMySQLStore 创建 Store 的 MySQL 实现（返回接口而非具体类型，便于调用方声明与替换）。
func NewMySQLStore(database *sql.DB) Store {
	return &mysqlStore{db: database}
}

// CreateContract 使用 pkg/db.InsertRow 插入合同记录，自动从 db: 标签提取列名。
func (s *mysqlStore) CreateContract(ctx context.Context, r *ContractRecord) error {
	if r == nil {
		return fmt.Errorf("store: CreateContract: record is nil")
	}
	if _, err := db.InsertRow(ctx, s.db, "contracts", r); err != nil {
		if IsDuplicateKey(err) {
			return fmt.Errorf("%w: %w", ErrDuplicateKey, err)
		}
		return fmt.Errorf("store: insert contract: %w", err)
	}
	return nil
}

// FindContractByOrderID 按 order_id 查询合同记录。
func (s *mysqlStore) FindContractByOrderID(ctx context.Context, orderID string) (*ContractRecord, error) {
	if orderID == "" {
		return nil, fmt.Errorf("store: FindContractByOrderID: orderID must not be empty")
	}
	rows, err := s.db.QueryContext(ctx, "SELECT * FROM contracts WHERE order_id = ?", orderID)
	if err != nil {
		return nil, fmt.Errorf("store: find contract by order id: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []*ContractRecord
	if err := db.ScanRows(rows, &results); err != nil {
		return nil, fmt.Errorf("store: scan contract: %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// FindContractMetaByOrderID 按 order_id 查询合同元数据。
// 列清单显式排除 content（LONGTEXT，CT2 闸门 ≤2MB）：作废 / 状态查询不读正文，
// 用 SELECT * 会把整份渲染快照拉进内存并参与扫描。
func (s *mysqlStore) FindContractMetaByOrderID(ctx context.Context, orderID string) (*ContractMeta, error) {
	if orderID == "" {
		return nil, fmt.Errorf("store: FindContractMetaByOrderID: orderID must not be empty")
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, order_id, customer_id, status, document_hash,
		        created_at, signed_at, voided_at, updated_at
		 FROM contracts WHERE order_id = ?`, orderID)
	if err != nil {
		return nil, fmt.Errorf("store: find contract meta by order id: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []*ContractMeta
	if err := db.ScanRows(rows, &results); err != nil {
		return nil, fmt.Errorf("store: scan contract meta: %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// VoidContract 将 generated / signed 合同 CAS 置为 voided。
// voided_at / updated_at 均取调用方传入的作废时刻（订单取消 Saga 的补偿时刻，GC56 ③）：
// 两个时间列属同一次状态写入，取同一应用侧时刻，不得同语句内再取 DB NOW()。
func (s *mysqlStore) VoidContract(ctx context.Context, orderID string, voidedAt time.Time) error {
	if orderID == "" {
		return fmt.Errorf("store: VoidContract: orderID must not be empty")
	}
	if voidedAt.IsZero() {
		return fmt.Errorf("store: VoidContract: voidedAt must not be zero")
	}
	result, err := s.db.ExecContext(ctx,
		`UPDATE contracts
		 SET status = 'voided', voided_at = ?, updated_at = ?
		 WHERE order_id = ? AND status IN ('generated','signed')`,
		voidedAt, voidedAt, orderID,
	)
	if err != nil {
		return fmt.Errorf("store: void contract: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: void contract: rows affected: %w", err)
	}
	if affected == 0 {
		return ErrStatusNotChanged
	}
	return nil
}

// FindSignatureByOrderID 按 order_id 查询签名行。
func (s *mysqlStore) FindSignatureByOrderID(ctx context.Context, orderID string) (*SignatureRecord, error) {
	if orderID == "" {
		return nil, fmt.Errorf("store: FindSignatureByOrderID: orderID must not be empty")
	}
	rows, err := s.db.QueryContext(ctx, "SELECT * FROM signatures WHERE order_id = ?", orderID)
	if err != nil {
		return nil, fmt.Errorf("store: find signature by order id: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []*SignatureRecord
	if err := db.ScanRows(rows, &results); err != nil {
		return nil, fmt.Errorf("store: scan signature: %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// FindContractByOrderIDTx 是 FindContractByOrderID 的事务变体。
func (s *mysqlStore) FindContractByOrderIDTx(ctx context.Context, tx *sql.Tx, orderID string) (*ContractRecord, error) {
	if orderID == "" {
		return nil, fmt.Errorf("store: FindContractByOrderIDTx: orderID must not be empty")
	}
	rows, err := tx.QueryContext(ctx, "SELECT * FROM contracts WHERE order_id = ?", orderID)
	if err != nil {
		return nil, fmt.Errorf("store: find contract by order id (tx): %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []*ContractRecord
	if err := db.ScanRows(rows, &results); err != nil {
		return nil, fmt.Errorf("store: scan contract (tx): %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// FindSignatureByOrderIDTx 是 FindSignatureByOrderID 的事务变体。
func (s *mysqlStore) FindSignatureByOrderIDTx(ctx context.Context, tx *sql.Tx, orderID string) (*SignatureRecord, error) {
	if orderID == "" {
		return nil, fmt.Errorf("store: FindSignatureByOrderIDTx: orderID must not be empty")
	}
	rows, err := tx.QueryContext(ctx, "SELECT * FROM signatures WHERE order_id = ?", orderID)
	if err != nil {
		return nil, fmt.Errorf("store: find signature by order id (tx): %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []*SignatureRecord
	if err := db.ScanRows(rows, &results); err != nil {
		return nil, fmt.Errorf("store: scan signature (tx): %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

// MarkSignedTx 将 generated 合同 CAS 置为 signed。
// 同一事务内紧随 InsertSignatureTx 执行（CT3：状态迁移与签名插入同事务）。
// signed_at / updated_at 均取调用方传入的签章时刻（应用侧显式写入，GC56 ③）。
func (s *mysqlStore) MarkSignedTx(ctx context.Context, tx *sql.Tx, orderID string, signedAt time.Time) error {
	if orderID == "" {
		return fmt.Errorf("store: MarkSignedTx: orderID must not be empty")
	}
	result, err := tx.ExecContext(ctx,
		`UPDATE contracts
		 SET status = 'signed', signed_at = ?, updated_at = ?
		 WHERE order_id = ? AND status = 'generated'`,
		signedAt, signedAt, orderID,
	)
	if err != nil {
		return fmt.Errorf("store: mark contract signed: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: mark contract signed: rows affected: %w", err)
	}
	if affected == 0 {
		return ErrStatusNotChanged
	}
	return nil
}

// InsertSignatureTx 在事务内插入签名行。
func (s *mysqlStore) InsertSignatureTx(ctx context.Context, tx *sql.Tx, r *SignatureRecord) error {
	if r == nil {
		return fmt.Errorf("store: InsertSignatureTx: record is nil")
	}
	if _, err := db.InsertRow(ctx, tx, "signatures", r); err != nil {
		if IsDuplicateKey(err) {
			return fmt.Errorf("%w: %w", ErrDuplicateKey, err)
		}
		return fmt.Errorf("store: insert signature: %w", err)
	}
	return nil
}
