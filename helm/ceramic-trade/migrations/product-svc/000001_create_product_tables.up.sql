
-- 产品域六表 + 三类种子（PR1 / PR3 / PR13 / PR23）
-- 列清单与索引逐字按 PR1 权威清单落地（products / skus / media 见 PR1，
-- categories 见 PR3，region_coefficients 见 PR13，quality_coefficients 见 PR23）。
-- 主键类型按表区分：业务实体（products / skus / categories）为 VARCHAR(36)
-- 应用层 UUID（GC27，禁自增）；media.object_key 为服务端生成的 object key；
-- 系数表主键为 TINYINT UNSIGNED（PR13 / PR23）。
-- 时间列一律 DATETIME(3)（GC56）；created_at/updated_at 必须显式 DEFAULT
-- （pkg/db.InsertRow 跳过零值 time.Time，无 DEFAULT 则严格模式 INSERT 失败），
-- updated_at 由应用侧显式更新（GC56 ③，不依赖 MySQL 隐式 ON UPDATE）。
--
-- 索引与所服务的查询路径（PR1 / PR22 / PR8）：
--   products idx_category_id          ← 客户端列表按 L1 材质筛选（PR8）
--   products idx_status_featured_ct   ← PR22 首页推荐「先 featured 后 created_at」
--                                        与 PR8 客户端列表谓词 status='on_sale'
--   skus idx_product_id               ← 详情页 SKU 矩阵 / 下单 GetSku 反查
--   media idx_bucket_kind_judged      ← PR22 宣传图按 (bucket,kind,judged_at) 取最近 N 条
--   media idx_product_kind            ← 产品列表取 gallery card、详情取唯一 detail 长图
-- 本表无 UNIQUE 约束（PR2 创建端点天然非幂等，防重由 AD47 人工核对）。
-- categories 仅 L1 材质单层（PR3：parent_id 结构预留多级扩展，种子只种 L1 五值）；
-- name_i18n 语言集 = en + zh，其余语言一律回退 en（PR3 种子口径）。
-- 系数表 MVP 只读、不提供管理端点（PR13 / PR23），种子值以需求条目为唯一权威源。

CREATE TABLE products (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成（GC27）',
    category_id VARCHAR(36) NOT NULL COMMENT 'L1 材质分类节点 ID（PR3）',
    name VARCHAR(255) NOT NULL COMMENT '花色系列名（PR8 搜索范围为名称 + 描述）',
    description TEXT NULL COMMENT '系列图文描述',
    pattern VARCHAR(64) NOT NULL COMMENT '花色（券模板限定条件的校验数据源，PR12 / PR16）',
    status ENUM('on_sale','draft','off_shelf') NOT NULL DEFAULT 'draft' COMMENT 'SPU 状态，枚举字面值以 PR1 为唯一源',
    featured TINYINT(1) NOT NULL DEFAULT 0 COMMENT '人工置顶（PR22，先 featured 后 created_at）',
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    INDEX idx_category_id (category_id),
    INDEX idx_status_featured_ct (status, featured, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE skus (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成（GC27）',
    product_id VARCHAR(36) NOT NULL COMMENT '所属 SPU（删除 SPU 时级联删除；订单侧为一次性快照，不受影响）',
    shape_code VARCHAR(32) NOT NULL COMMENT '器型 slug：plates/bowls/cups-mugs/serving/set（PR1 白名单）',
    size_label VARCHAR(64) NOT NULL COMMENT '尺寸展示串，如 10.5" / 850ml；套装写 16头 / 20头',
    specs JSON NULL COMMENT '直径/容量/高/重/装箱量等；套装以 composition 字段描述组成，仅展示',
    base_price DECIMAL(12,2) NOT NULL COMMENT 'SKU 基础价（GC26 十进制；>0 由 binding 校验）',
    moq INT UNSIGNED NOT NULL COMMENT '最小起订量（CR2 ② 逐行 qty >= moq 判据）',
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    INDEX idx_product_id (product_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE categories (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成（GC27）',
    code VARCHAR(64) NOT NULL COMMENT '稳定英文 slug（bone-china/porcelain/stoneware/earthenware/glass），客户端与服务端以 code 为材质标识',
    name_i18n JSON NOT NULL COMMENT '展示名多语言（en + zh，PR3 种子口径）',
    parent_id VARCHAR(36) NULL COMMENT 'NULL = L1；当前仅单层，结构预留多级扩展',
    UNIQUE INDEX uk_code (code)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE media (
    object_key VARCHAR(255) NOT NULL PRIMARY KEY COMMENT '服务端生成的 object key（GC39），非 UUID',
    bucket VARCHAR(32) NOT NULL COMMENT 'product-media / promotion-media（GC29）',
    product_id VARCHAR(36) NULL COMMENT '关联 SPU 的系列图（图片只挂 SPU 级）；宣传位图为 NULL',
    kind ENUM('gallery','detail') NOT NULL DEFAULT 'gallery' COMMENT 'gallery 可多张；detail 每 SPU 至多一条 usable=1 当前展示行',
    presigned_by VARCHAR(36) NULL COMMENT '预签发人 user_id（GC29a：upload:presign_pend:{user_id} 的记账方，回流首次判定后 DECR 须同一键）',
    thumbnail_object_key VARCHAR(255) NULL COMMENT '仅 gallery：card 列表卡图 WebP（<=800x600）；detail 行恒 NULL',
    detail_object_key VARCHAR(255) NULL COMMENT '仅 detail：详情长图 WebP（1200x3000）；gallery/promotion 恒 NULL',
    usable TINYINT(1) NOT NULL DEFAULT 0 COMMENT '预签名登记行先置 0；回流复核通过置 1，失败保持 0 不进展示',
    judged_at DATETIME(3) NULL COMMENT '首次回流判定（通过或失败）时刻；GC29a 仅对 judged_at IS NULL 的首次判定 DECR',
    cleanup_claimed_at DATETIME(3) NULL COMMENT '24h 未回流清理的 CAS 认领时刻；认领后禁止回流，超 5min 可重认（§9.2 / PR5 任务 C）',
    created_at DATETIME(3) NOT NULL COMMENT '预签名签发时写入（应用侧显式写入，不依赖 MySQL DEFAULT；GC56 ③，与 order_media 同口径）',
    INDEX idx_bucket_kind_judged (bucket, kind, judged_at),
    INDEX idx_product_kind (product_id, kind),
    INDEX idx_media_cleanup_scan (usable, judged_at, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 区域价格系数全局表（PR13）：region_id 取值域 1–9 与 pkg/locale（LO1）对齐，
-- DB 不存区域名称（名称映射唯一权威源 = pkg/locale）；系数值以 PR13 为唯一权威源。
CREATE TABLE region_coefficients (
    region_id TINYINT UNSIGNED NOT NULL PRIMARY KEY COMMENT '固定 9 区域 ID（1–9，pkg/locale LO1）',
    coefficient DECIMAL(5,2) NOT NULL COMMENT '区域价格系数（PR13 九值）'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 质量等级系数全局表（PR23）：0–5 六值与供应商质量枚举（U9 同款）一一对应，
-- coefficient = 0.95 + 0.05 × level，SGS(1) 为基准 1.00。
CREATE TABLE quality_coefficients (
    quality_standard TINYINT UNSIGNED NOT NULL PRIMARY KEY COMMENT '0 NONE / 1 SGS / 2 ISO9001 / 3 CE / 4 FDA / 5 LFGB',
    coefficient DECIMAL(5,2) NOT NULL COMMENT '质量系数（PR23：0.95 + 0.05 × level）'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 种子：categories 5 行（PR3 L1 材质五类，en + zh 两语言）。
-- id 为预生成并冻结的合法 UUID v4（GC27）；客户端与服务端以 code 为材质标识（PR3）。
INSERT INTO categories (id, code, name_i18n, parent_id) VALUES
    ('10000000-0000-4000-8000-000000000001', 'bone-china', JSON_OBJECT('en', 'Bone China', 'zh', '骨瓷'), NULL),
    ('10000000-0000-4000-8000-000000000002', 'porcelain', JSON_OBJECT('en', 'Porcelain', 'zh', '瓷'), NULL),
    ('10000000-0000-4000-8000-000000000003', 'stoneware', JSON_OBJECT('en', 'Stoneware', 'zh', '炻器'), NULL),
    ('10000000-0000-4000-8000-000000000004', 'earthenware', JSON_OBJECT('en', 'Earthenware', 'zh', '陶'), NULL),
    ('10000000-0000-4000-8000-000000000005', 'glass', JSON_OBJECT('en', 'Glass', 'zh', '玻璃'), NULL);

-- 种子：region_coefficients 9 行（PR13 九值，本表只落 ID 不落名称）。
INSERT INTO region_coefficients (region_id, coefficient) VALUES
    (1, 1.00), (2, 1.05), (3, 1.10), (4, 1.15), (5, 1.08),
    (6, 1.20), (7, 1.18), (8, 1.25), (9, 1.22);

-- 种子：quality_coefficients 6 行（PR23：0.95 + 0.05 × level）。
INSERT INTO quality_coefficients (quality_standard, coefficient) VALUES
    (0, 0.95), (1, 1.00), (2, 1.05), (3, 1.10), (4, 1.15), (5, 1.20);
