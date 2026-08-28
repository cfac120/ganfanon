-- supplier_tags：供应商能力标签，user-svc 为权威数据源
-- 自然键 (supplier_id, category)：每供应商每品类一行，upsert 语义（U9）。
-- quality_standard 可比较大小的 6 值枚举（0 NONE < 1 SGS < 2 ISO9001 < 3 CE < 4 FDA < 5 LFGB），
-- DEFAULT 0 与 pkg/db.InsertRow 零值跳过交互：NONE=0 被跳过时由默认值填充，语义一致。

CREATE TABLE supplier_tags (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成',
    supplier_id VARCHAR(36) NOT NULL,
    category VARCHAR(64) NOT NULL COMMENT '品类 = product-svc 品类树 L1 材质 code，固定 5 值（bone-china/porcelain/stoneware/earthenware/glass），与 categories 种子同步（U9/PR3）',
    quality_standard TINYINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '质量等级枚举，服务端常量校验',
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    UNIQUE KEY uk_supplier_category (supplier_id, category),
    INDEX idx_supplier_id (supplier_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
