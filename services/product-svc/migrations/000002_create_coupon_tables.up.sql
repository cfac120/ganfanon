
-- 优惠券三表（PR1 券三表列级定义，逐字落地）
-- coupon_templates = 发放规则载体（PR12），coupon_instances = 发放时快照实例
-- （PR1/PR12/PR16 同口径：模板后续编辑不回写已发实例），
-- coupon_usages = 核销记录（PR17/PR18/PR19）。
-- 主键一律 VARCHAR(36) 应用层 UUID（GC27）；时间列一律 DATETIME(3)（GC56）；
-- created_at/used_at/issued_at 显式 DEFAULT（pkg/db.InsertRow 跳过零值 time.Time）；
-- updated 类由应用侧显式更新，不依赖 MySQL 隐式 ON UPDATE。
-- 金额一律 DECIMAL（GC26 禁浮点）；currency_code CHAR(3) DEFAULT 'USD'（GC26 统一币种列）。
--
-- 索引与所服务的查询路径（PR1 / PR12 / PR14 / PR16）：
--   coupon_templates uk_name                        ← PR12 重名 409 的唯一约束（含软删行）
--   coupon_templates idx_enabled_trigger            ← PR14 ② 行为触发按 enabled=true AND trigger_type='order_completed' 匹配
--   coupon_templates idx_enabled_schedule_schedule  ← PR14 ① 定时发放 leader 每 60s 扫描到期模板
--   coupon_instances idx_template_id                ← 配额校验按 template_id 计数（PR14）
--   coupon_instances idx_customer_id                ← PR16/§9.2 可用券按 customer_id 过滤
--   coupon_instances idx_status_expires             ← PR10 每日 00:30 扫 status='unused' 且 3 天窗口 + 过期翻转
--   coupon_instances uk_template_schedule_customer  ← PR14 ① 定时发放幂等键
--     （schedule_date 为 NULL 的行为/手动实例不受唯一约束限制，MySQL UNIQUE 允许多 NULL）
--   coupon_usages idx_coupon_instance_id            ← PR17 按实例查既有核销（他单占用判定）
--   coupon_usages idx_order_id                      ← PR18/PR19 按订单幂等查询 / 回滚删除
--   coupon_usages uk_idempotency_key                ← 核销幂等权威判据（PR17/PR18，Redis 仅加速）

CREATE TABLE coupon_templates (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成（GC27）',
    name VARCHAR(128) NOT NULL COMMENT '模板名（UNIQUE，PR12 防重；唯一范围含软删行）',
    discount_rate DECIMAL(4,3) NOT NULL COMMENT '单价折扣率 0 < rate < 1（0.05 = 95 折，PR12）',
    category_scope JSON NULL COMMENT '适用品类：L1 材质 code 数组（NULL=不限，空数组=无命中，PR16）',
    pattern VARCHAR(64) NULL COMMENT '限定花色（与 products.pattern 同口径；NULL=不限）',
    min_order_qty INT UNSIGNED NULL COMMENT '最小订单数量：命中行 qty 合计 >= N（PR16；NULL=不限）',
    customer_scope JSON NULL COMMENT 'customer_scope（target_scope=customers 的定向清单）',
    region_scope JSON NULL COMMENT '区域限定（region_id 数组）',
    valid_from DATETIME(3) NOT NULL COMMENT '有效期起（发放时快照到实例）',
    valid_to DATETIME(3) NOT NULL COMMENT '有效期止（实例 expires_at 取此值，PR1/PR10）',
    quota INT UNSIGNED NULL COMMENT '发放配额（NULL=不限，PR14 事务内 FOR UPDATE 校验）',
    schedule_type VARCHAR(16) NOT NULL DEFAULT 'none' COMMENT 'none/once/yearly（PR12）',
    schedule_at VARCHAR(32) NULL COMMENT 'once=ISO 8601 时刻串；yearly=MM-DD（PR12 单列双格式）',
    trigger_type VARCHAR(32) NOT NULL DEFAULT 'none' COMMENT 'none/order_completed（PR12）',
    target_scope VARCHAR(32) NOT NULL DEFAULT 'all_customer' COMMENT 'all_customer/region/customers（PR12）',
    enabled TINYINT(1) NOT NULL DEFAULT 1 COMMENT '软删标记：enabled=0 不可再发放，已发实例仍可核验核销（PR12）',
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    UNIQUE INDEX uk_name (name),
    INDEX idx_enabled_trigger (enabled, trigger_type),
    INDEX idx_enabled_schedule_schedule (enabled, schedule_type, schedule_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE coupon_instances (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成（GC27）',
    template_id VARCHAR(36) NOT NULL COMMENT '来源模板（配额统计与审计的数据源）',
    customer_id VARCHAR(36) NOT NULL COMMENT '持券客户 user_id',
    coupon_name VARCHAR(128) NOT NULL COMMENT '发放时模板名快照',
    discount_rate DECIMAL(4,3) NOT NULL COMMENT '发放时折扣率快照（核销/核验不回读模板当前值）',
    category_scope JSON NULL COMMENT '发放时快照',
    pattern VARCHAR(64) NULL COMMENT '发放时快照',
    min_order_qty INT UNSIGNED NULL COMMENT '发放时快照',
    customer_scope JSON NULL COMMENT '发放时快照',
    region_scope JSON NULL COMMENT '发放时快照',
    valid_from DATETIME(3) NOT NULL COMMENT '发放时快照（模板 valid_from）',
    status ENUM('unused','used','expired') NOT NULL DEFAULT 'unused' COMMENT 'PR16/PR17 判定数据源',
    issued_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '发放时间',
    expires_at DATETIME(3) NOT NULL COMMENT '发放时取模板 valid_to（PR1/PR10/PR16 同基准）',
    expiry_event_id VARCHAR(36) NULL COMMENT '#25 首次发布前持久化的稳定 event_id，补发复用（PR10）',
    expiry_notified_at DATETIME(3) NULL COMMENT '#25 成功回写；回滚时清空使后续窗口可重新提醒（PR10/PR19）',
    used_at DATETIME(3) NULL COMMENT '核销时间；回滚置 NULL（PR19）',
    schedule_date VARCHAR(32) NULL COMMENT 'PR14 ① 计划发放日 YYYY-MM-DD（幂等键组成；行为/手动为 NULL）',
    INDEX idx_template_id (template_id),
    INDEX idx_customer_id (customer_id),
    INDEX idx_status_expires (status, expires_at),
    UNIQUE INDEX uk_template_schedule_customer (template_id, schedule_date, customer_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE coupon_usages (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成（GC27）',
    coupon_instance_id VARCHAR(36) NOT NULL COMMENT '核销的券实例',
    order_id VARCHAR(36) NOT NULL COMMENT '使用该券的订单',
    customer_id VARCHAR(36) NOT NULL COMMENT '持券客户 user_id（核销归属核对数据源，PR17）',
    idempotency_key VARCHAR(64) NOT NULL COMMENT '核销幂等权威判据，取值 = order_id（PR17/PR18）',
    coupon_amount DECIMAL(12,2) NOT NULL COMMENT '抵扣金额（GC26，取 RedeemCoupon 请求原值）',
    currency_code CHAR(3) NOT NULL DEFAULT 'USD' COMMENT '币种（GC26；取值 = 请求 coupon_amount.currency_code）',
    used_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '核销时间',
    UNIQUE INDEX uk_idempotency_key (idempotency_key),
    INDEX idx_coupon_instance_id (coupon_instance_id),
    INDEX idx_order_id (order_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
