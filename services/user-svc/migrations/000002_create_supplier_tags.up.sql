-- supplier_tags：供应商能力标签，user-svc 为权威数据源
-- U1/U9 权威列清单（4 列）：supplier_id / category / quality_standard / updated_at。
-- 自然键 PK (supplier_id, category)：每供应商每品类一行，upsert 语义（U9）——
-- 无代理主键 id、无 created_at；PK 左前缀即 supplier_id，WHERE supplier_id = ?
-- 与按 category 聚合均走主键，不另建 idx_supplier_id。
-- quality_standard 为可比较大小的 6 值枚举（0 NONE < 1 SGS < 2 ISO9001 < 3 CE
-- < 4 FDA < 5 LFGB），必填（NOT NULL 无默认值）——NONE=0 是合法值，由服务层
-- 常量校验写入，不依赖列 DEFAULT 兜底。
-- updated_at 一律应用侧显式更新（GC56 ③），不依赖 MySQL 隐式 ON UPDATE。

CREATE TABLE supplier_tags (
    supplier_id VARCHAR(36) NOT NULL COMMENT '供应商 user_id',
    category VARCHAR(64) NOT NULL COMMENT '品类 = product-svc 品类树 L1 材质 code，固定 5 值（bone-china/porcelain/stoneware/earthenware/glass），与 categories 种子同步（U9/PR3）',
    quality_standard TINYINT UNSIGNED NOT NULL COMMENT '质量等级枚举 0-5（U9），服务端常量校验',
    updated_at DATETIME(3) NOT NULL COMMENT '应用侧显式更新（GC56 ③）',
    PRIMARY KEY (supplier_id, category)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
