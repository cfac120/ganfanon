package contract

import "time"

// 合同状态常量（CT5）：与 000004 迁移的 ENUM('generated','signed','voided') 逐字一致，
// 防漂移由 store_test.go 的 TestStatusConstants 守护。proto 侧 ContractStatus 枚举
// （2/3/4）↔ 本常量的映射见 grpc.go 的 contractStatusToProto（组件三）。
const (
	StatusGenerated = "generated"
	StatusSigned    = "signed"
	StatusVoided    = "voided"
)

// ContractRecord 对应 contracts 表（CT1 列清单为权威源）。
// SignedAt / VoidedAt 为指针类型以支持 NULL 值（pkg/db.ScanRows 原生支持指针扫描，
// 与证书模块 CertRecord.Reason / RevokedAt 同范式）。
type ContractRecord struct {
	ID           string     `db:"id"`
	OrderID      string     `db:"order_id"`
	CustomerID   string     `db:"customer_id"`
	Status       string     `db:"status"`
	Content      string     `db:"content"`
	DocumentHash string     `db:"document_hash"`
	CreatedAt    time.Time  `db:"created_at"`
	SignedAt     *time.Time `db:"signed_at"`
	VoidedAt     *time.Time `db:"voided_at"`
	UpdatedAt    time.Time  `db:"updated_at"`
}

// SignatureRecord 对应 signatures 表（CT1 列清单为权威源）。
// 不可变行：无 created_at / updated_at 列——signed_at 即落库时刻（CT1 2026-10-17 登记）。
type SignatureRecord struct {
	ID           string    `db:"id"`
	OrderID      string    `db:"order_id"`
	CertID       string    `db:"cert_id"`
	DocumentHash string    `db:"document_hash"`
	Signature    string    `db:"signature"`
	SignedIP     string    `db:"signed_ip"`
	SignedAt     time.Time `db:"signed_at"`
}
