package model

import "time"

// Supplier 供应商主数据副本行（suppliers 表，S1 / S22 逐供应商 upsert；
// 不物理删除，失效由 disabled 状态表达）。
type Supplier struct {
	SupplierID string    `json:"supplier_id"`
	Name       string    `json:"supplier_name"`
	Status     string    `json:"status"`
	UpdatedAt  time.Time `json:"-"`
}

// SupplierTag 能力标签副本行（supplier_tags 表，S5 单行增量 / S22 快照替换，S1）。
type SupplierTag struct {
	SupplierID      string
	Category        string
	QualityStandard int
	UpdatedAt       time.Time
}

// SupplierCapability 匹配候选：active 供应商 + 其全部标签（S4 判据①②③的输入）。
type SupplierCapability struct {
	SupplierID string
	Tags       []SupplierTag
}

// SupplierChangedEvent user.supplier.changed（方案 SE9 / S22）消费入站结构。
// full_snapshot=true 时以 Tags 替换该供应商全部标签（含空数组）；
// false 时不动标签副本，主数据仍一律 upsert。
type SupplierChangedEvent struct {
	EventID      string         `json:"event_id"`
	SupplierID   string         `json:"supplier_id"`
	Name         string         `json:"name"`
	Status       string         `json:"status"`
	Tags         *[]SnapshotTag `json:"tags"`
	FullSnapshot bool           `json:"full_snapshot"`
}

// SnapshotTag full_snapshot 的标签元素。QualityStandard 用指针区分缺失（= 非法事件）
// 与显式 0（NONE）。
type SnapshotTag struct {
	Category        string `json:"category"`
	QualityStandard *int   `json:"quality_standard"`
}

// SupplierTagChangedEvent user.supplier_tag.changed（方案 SE6 / S5）消费入站结构。
// QualityStandard 为 nil 表示删除该 (supplier_id, category) 行（单行删除语义）。
type SupplierTagChangedEvent struct {
	EventID         string `json:"event_id"`
	SupplierID      string `json:"supplier_id"`
	Category        string `json:"category"`
	QualityStandard *int   `json:"quality_standard"`
}
