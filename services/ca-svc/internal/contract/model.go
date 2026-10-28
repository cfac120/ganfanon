package contract

import "time"

// 合同状态常量（CT5）：与 000004 迁移的 ENUM('generated','signed','voided') 逐字一致，
// 防漂移由 store_test.go 的 TestStatusConstants 守护。未导出：仅本包消费（合同模块无包外
// 调用方，order-svc 只走 gRPC 枚举）。proto 侧 ContractStatus 枚举（2/3/4）↔ 本常量的
// 映射见 grpc.go 的 contractStatusToProto（组件三）。
const (
	statusGenerated = "generated"
	statusSigned    = "signed"
	statusVoided    = "voided"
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

// ContractMeta 是 contracts 表的只读投影（不含 content LONGTEXT）。
// 作废（CT6）与状态查询（CT10）只需元数据，取整行会把 ≤2MB 的渲染快照（CT2 闸门）
// 拉进内存并参与扫描；content 仅渲染幂等命中与签章重算哈希两条路径需要，
// 那两处仍用 ContractRecord。
type ContractMeta struct {
	ID           string     `db:"id"`
	OrderID      string     `db:"order_id"`
	CustomerID   string     `db:"customer_id"`
	Status       string     `db:"status"`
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
