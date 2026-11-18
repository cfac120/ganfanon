-- sourcing 业务六表（列清单 / 类型 / 非空 / 默认 / 索引以需求 S1「完整列清单（权威源）」为准）
--
-- 关键口径：
--   sourcing_requests 恰 17 列；不设人类可读单号列（AD42「竞价单号」即 id 整串）、
--   不设 on_time_rate / quality_pass_rate 质量统计列（S10，不留空壳列）。
--   categories / items / top3 用 JSON 列（单供应商约束下不另建关联表，S1）；
--   created_at / updated_at 一律应用侧或 SQL NOW(3) 显式写入（S2 取注入 Clock 的同一
--   UTC 毫秒值；报价/选定/取消等业务时间戳由 SQL NOW(3) 写入后回读，GC56 ③④），
--   故不设 DEFAULT / ON UPDATE——S1 权威列清单未登记默认值，应用写入路径全覆盖。
--   业务表间不建 FK（S1 未登记、组件①固定口径「不在业务表间增加需求外 FK」），
--   订单↔寻源单 1:1 由 uk_order_id 兜底（S2）。
--
-- 索引与所服务的查询路径（S1）：
--   uk_order_id            ← S2 生成幂等兜底 / S17 order.cancelled 按 order_id 定位寻源单
--   idx_status_deadline    ← S7 截止判定（status='OPEN' AND deadline 窗口）
--   idx_supplier_id_status ← §9.4 当前中标者可见性 / SP5 中标计数过滤
--   bids.uk_sourcing_supplier ← S6 同供应商重复报价 upsert（业务幂等）
--   bids.idx_supplier_id       ← S23 我的历史报价按 bids.supplier_id 过滤
--   invitations.idx_supplier_id ← §9.4 SUP 列表的受邀者过滤（复合主键前导列为 sourcing_id 不服务该谓词，S1）

CREATE TABLE sourcing_requests (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID v4，应用层生成（GC27）',
    order_id VARCHAR(36) NOT NULL COMMENT '订单 ID（order.confirmed payload 写入；S17 订单→寻源单映射唯一来源）',
    status VARCHAR(32) NOT NULL DEFAULT 'OPEN' COMMENT '竞价状态（OPEN/UNDER_REVIEW/SUPPLIER_SELECTED/CANCELLED，S14）',
    deadline DATETIME(3) NOT NULL COMMENT '报价截止时间（created_at + SOURCING_QUOTE_WINDOW_HOURS，S2/S7）',
    quote_deadline_notified_at DATETIME(3) NULL COMMENT '#8 已发标记（S7 幂等去重载体，CAS 回写）',
    sales_id VARCHAR(36) NULL COMMENT '绑定销售 user_id（order.confirmed payload 写入；NULL=无绑定销售，S16 防御口径）',
    categories JSON NOT NULL COMMENT '目标材质集合（订单涉及的全部 L1 材质 code 数组、去重，S2/S4）',
    items JSON NOT NULL COMMENT '订单明细快照 [{product_name,spec,qty}]（S2；SP9/AD34 数量/规格唯一数据源）',
    quality_standard TINYINT UNSIGNED NOT NULL COMMENT '质量要求（0 NONE–5 LFGB，取自 payload，S4 ③ 匹配门槛；不设默认——缺失即事件非法）',
    supplier_id VARCHAR(36) NULL COMMENT '中标供应商（S11 选定写入；CANCELLED 保留不清除，S14/S17）',
    selection_source VARCHAR(16) NULL COMMENT '选定来源（top3/manual，S11–S12 写入）',
    quote_count SMALLINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '有效报价数（S9 口径，截止时写入；S12/S13/S15 同款口径读本表）',
    top3 JSON NULL COMMENT '截止时写入 [{supplier_id,quote_amount,quote_lead_days,score}]；不足 3 家为空数组（S8/S9）',
    selected_at DATETIME(3) NULL COMMENT '选定时间（S11 写入，SP14 唯一数据源）',
    cancelled_at DATETIME(3) NULL COMMENT '中止时间（S17 写入，AD42 唯一数据源）',
    created_at DATETIME(3) NOT NULL COMMENT '生成时间（S2 注入 Clock 的 UTC 毫秒值；S20 时间窗筛选依据）',
    updated_at DATETIME(3) NOT NULL COMMENT '应用侧显式更新（GC56 ③）',
    UNIQUE INDEX uk_order_id (order_id),
    INDEX idx_status_deadline (status, deadline),
    INDEX idx_supplier_id_status (supplier_id, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE bids (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID v4，应用层生成（GC27）',
    sourcing_id VARCHAR(36) NOT NULL COMMENT '寻源单 ID',
    supplier_id VARCHAR(36) NOT NULL COMMENT '报价供应商 user_id（S23 按此过滤本人报价）',
    quote_amount DECIMAL(12,2) NOT NULL COMMENT '报价金额（GC26 十进制，禁浮点；OR11 供应商视角裁剪字段）',
    quote_lead_days SMALLINT UNSIGNED NOT NULL COMMENT '交期天数（[1,65535]，S6 入参上界来自本列类型）',
    updated_at DATETIME(3) NULL COMMENT '最近一次修改时刻（首次报价为 NULL，S6/S23 COALESCE 排序依据）',
    created_at DATETIME(3) NOT NULL COMMENT '首次落库时刻（SQL NOW(3) 写入后回读，S6）',
    UNIQUE INDEX uk_sourcing_supplier (sourcing_id, supplier_id),
    INDEX idx_supplier_id (supplier_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 供应商主数据副本（S22 逐供应商 upsert；不物理删除，失效由 disabled 状态表达）
CREATE TABLE suppliers (
    supplier_id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'user-svc 供应商 user_id',
    name VARCHAR(128) NOT NULL COMMENT '供应商名称（S21/§9.4 supplier_name 映射来源）',
    status VARCHAR(32) NOT NULL COMMENT '账号状态（active/disabled/...；S4/S11 匹配与名录强制 status=active）',
    updated_at DATETIME(3) NOT NULL COMMENT '应用侧写入（GC56 ③）'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 能力标签副本（S5 单行增量；full_snapshot 由 S22 同事务替换，S1）
CREATE TABLE supplier_tags (
    supplier_id VARCHAR(36) NOT NULL COMMENT '供应商 user_id',
    category VARCHAR(64) NOT NULL COMMENT 'L1 材质 code（值域同 PR3 五类）',
    quality_standard TINYINT UNSIGNED NOT NULL COMMENT '该材质能力质量等级（0–5，S4 ③）',
    updated_at DATETIME(3) NOT NULL COMMENT '应用侧写入（GC56 ③）',
    PRIMARY KEY (supplier_id, category)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 邀约快照（S2 生成时一次性写入、此后不可变——#7/#8/#10 收件人与 SUP 可见性唯一依据，S1/S3）
CREATE TABLE sourcing_invitations (
    sourcing_id VARCHAR(36) NOT NULL,
    supplier_id VARCHAR(36) NOT NULL,
    invited_at DATETIME(3) NOT NULL COMMENT '邀约写入时刻（与寻源单同事务，S2）',
    PRIMARY KEY (sourcing_id, supplier_id),
    INDEX idx_supplier_id (supplier_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 订单取消永久墓碑（S2 生成前命中即不建单；无 TTL、永不清理，S1/S17）
CREATE TABLE cancelled_orders (
    order_id VARCHAR(36) NOT NULL PRIMARY KEY,
    cancelled_at DATETIME(3) NOT NULL COMMENT 'sourcing 观测并持久化取消事实的时刻（不作订单取消时间展示，S1）'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
