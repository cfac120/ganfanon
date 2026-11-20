-- order 业务九表（列清单 / 类型 / 非空 / 默认 / 索引以需求 O1「完整列清单（权威源）」为准）
--
-- 关键口径：
--   orders 恰 32 列；无 coordinator_id、无 price_adjustments 表、无草稿态（OR1 十态）。
--   quality_standard 是订单级单值（0–5，缺省 1=SGS），不做逐行质量（O1 / CR2）。
--   idempotency_key UNIQUE 是下单幂等权威判据（OR16，刻意不用 Redis）；
--   order_no UNIQUE 是重号最后一道防线（OR18）。
--   prepared_at 是就绪标记不是状态（OR17）；contract_signed_at 是 PENDING→CONFIRMED
--   本地判据；cancel_requested_at 是内部取消声明（OR7 / OR14），不进 OR11 响应。
--   customer_name / sales_name / delivery_address 与 sales_id 为下单一次性快照，
--   改名 / 换绑不回写（EV3 / GC18）；supplier_id / inspector_id 是当前负责人、可更新。
--   created_at / updated_at 一律应用侧显式写入（注入 Clock 的 UTC 毫秒，GC56 ③④），
--   故不设 DEFAULT / ON UPDATE——O1 权威列清单未登记默认值；
--   saga_compensations.updated_at 禁隐式 ON UPDATE（Saga 状态写以注入 Clock 显式更新）。
--   业务表间与跨库均不建 FK（O1 未登记；跨服务引用靠冗余字段 + Kafka / gRPC，GC20）。
--
-- 索引与所服务的查询路径（O1「orders 索引汇总」为唯一落点）：
--   uk_order_no            ← OR18 重号兜底
--   uk_idempotency_key     ← OR16 下单幂等命中
--   idx_customer_id        ← OR11 客户归属过滤 / GC18 target_user_ids 取值源
--   idx_region_id          ← OR10 GetOrderStats.by_region 聚合
--   idx_sales_id / idx_inspector_id / idx_supplier_id ← OR11 三负责人归属过滤
--   idx_status_created     ← EV8 卡单扫描（PENDING 48h 等）/ OR11 状态筛选
--   saga uk_order_action_biz ← 每订单每 action 唯一（退款类按 biz_no 区分多笔）+ order_id 检索
--   saga idx_status_retry  ← OR13 leader 扫描 status='RETRYING' AND next_retry_at 到期
--   payments PK(order_id,payment_type,seq) ← OR16 续跑复用台账行；uk_biz_no ← 幂等定位
--   media idx_order_id     ← 下载二次校验按订单定位登记行
--   media idx_cleanup_scan ← FF8 24h 未回流清理（usable,judged_at,created_at）

CREATE TABLE orders (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID v4，应用层预生成（GC27）',
    order_no VARCHAR(20) NOT NULL COMMENT '业务单号 ORD-{yyyymmdd}-{seq}（OR18，Asia/Shanghai 日界）',
    status VARCHAR(32) NOT NULL DEFAULT 'PENDING' COMMENT '十态取值以 OR1 为单一事实源；非法迁移 409',
    quality_standard TINYINT UNSIGNED NOT NULL DEFAULT 1 COMMENT '订单级质量要求单值（0–5，缺省 1=SGS；O1 / CR2）',
    version INT NOT NULL DEFAULT 0 COMMENT '乐观锁（OR14，所有状态推进与关键更新 WHERE version=?）',
    customer_name VARCHAR(128) NOT NULL COMMENT '下单一次性快照（CT2 / GC18，改名不回写 EV3）',
    sales_name VARCHAR(128) NOT NULL COMMENT '下单一次性快照（CT2 / GC18，改名不回写 EV3）',
    delivery_address VARCHAR(255) NOT NULL COMMENT '收货地址快照（CT2 合同渲染，≤255 字符）',
    idempotency_key VARCHAR(36) NOT NULL COMMENT '客户端 Idempotency-Key（OR16 权威判据，不用 Redis）',
    prepared_at DATETIME(3) NULL COMMENT '合同与定金支付单就绪时间戳（OR17 就绪标记，不是状态）',
    contract_signed_at DATETIME(3) NULL COMMENT '合同签章时间戳（PENDING→CONFIRMED 本地判据；作废后清空）',
    cancel_requested_at DATETIME(3) NULL COMMENT '内部取消声明（OR7 / OR14；非第 11 态、不进 OR11 响应）',
    customer_id VARCHAR(36) NOT NULL COMMENT '下单者 user_id（JWT 取值，CR3 写入；GC18 解析源）',
    region_id TINYINT UNSIGNED NOT NULL COMMENT '客户权威区域一次性快照（CR2 ① GetUser.region_id；LO1 值域）',
    currency_code CHAR(3) NOT NULL COMMENT 'MVP 单币种 USD（GC26 / PAY18）',
    total_amount DECIMAL(12,2) NOT NULL COMMENT '= Σ(original_price×qty) − coupon_amount（PR20 / CR3，禁浮点）',
    coupon_id VARCHAR(36) NULL COMMENT '所选券实例（无券 NULL；核销 / 回滚定位源，PR17 / PR19）',
    coupon_amount DECIMAL(12,2) NOT NULL DEFAULT 0.00 COMMENT '逐行累计减免额（PR20；OR11 供应商视角裁剪字段）',
    sales_id VARCHAR(36) NULL COMMENT '下单时销售路由快照（不随 U17 换绑回写；GC18 / N18 解析源）',
    supplier_id VARCHAR(36) NULL COMMENT '当前中标供应商（EV2 写入；已取消订单仅补历史不覆盖）',
    inspector_id VARCHAR(36) NULL COMMENT '当前驻场监造（OR15 指派 / 改派覆盖；GC18 解析源）',
    supplier_lead_days SMALLINT UNSIGNED NULL COMMENT '中标报价交期（EV2 ← quote_lead_days；manual 无报价为 NULL）',
    created_at DATETIME(3) NOT NULL COMMENT 'PENDING 入口时刻（CR3 INSERT 应用侧写入；卡单①计时起点）',
    confirmed_at DATETIME(3) NULL COMMENT 'CONFIRMED 推进时刻（OR6 同事务写入）',
    sourcing_at DATETIME(3) NULL COMMENT 'SOURCING 推进时刻（卡单②计时起点）',
    sourcing_review_at DATETIME(3) NULL COMMENT 'SOURCING_REVIEW 推进时刻（EV1；卡单③计时起点）',
    supplier_selected_at DATETIME(3) NULL COMMENT 'SUPPLIER_SELECTED 时刻（EV2 取事件 selected_at 原值）',
    production_at DATETIME(3) NULL COMMENT 'IN_PRODUCTION 推进时刻（OR15 本人确认生产）',
    qc_passed_at DATETIME(3) NULL COMMENT 'QC_PASSED 推进时刻（FF5 passed 才写入）',
    shipped_at DATETIME(3) NULL COMMENT 'SHIPPED 推进时刻（FF8 提单落库；卡单④计时起点）',
    completed_at DATETIME(3) NULL COMMENT 'COMPLETED 时刻（尾款成功或 OR20 ③ 人工完结）',
    cancelled_at DATETIME(3) NULL COMMENT 'CANCELLED 时刻（OR7 / OR8 最终 CAS 同事务写入）',
    UNIQUE INDEX uk_order_no (order_no),
    UNIQUE INDEX uk_idempotency_key (idempotency_key),
    INDEX idx_customer_id (customer_id),
    INDEX idx_region_id (region_id),
    INDEX idx_sales_id (sales_id),
    INDEX idx_inspector_id (inspector_id),
    INDEX idx_supplier_id (supplier_id),
    INDEX idx_status_created (status, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE order_items (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID v4，应用层生成（GC27）',
    order_id VARCHAR(36) NOT NULL COMMENT '所属订单',
    sku_id VARCHAR(36) NOT NULL COMMENT 'SKU（器型×尺寸）下单最小单位（CR2 / PR9）',
    product_id VARCHAR(36) NOT NULL COMMENT '所属 SPU（GetSku 冗余落库；order.completed.product_ids 唯一源 FF9）',
    product_name VARCHAR(255) NOT NULL COMMENT '品名快照（GetSku；改名不回写 EV3）',
    spec VARCHAR(255) NOT NULL COMMENT '规格摘要快照（GetSku / PR9；order.confirmed.items[] 数据源）',
    category VARCHAR(64) NOT NULL COMMENT 'L1 材质 code 快照（寻源匹配 / order.confirmed.categories 去重聚合源）',
    pattern VARCHAR(64) NOT NULL COMMENT 'SPU 花色快照（GetSku / PR9；order.completed.items[] 发券校验 FF9）',
    qty INT UNSIGNED NOT NULL COMMENT '数量（1..2147483647，CR2）',
    original_price DECIMAL(12,2) NOT NULL COMMENT '服务端实时单价快照（GC26；落库即冻结，CR3）',
    created_at DATETIME(3) NOT NULL COMMENT '应用侧显式写入（GC56 ③④）',
    INDEX idx_order_id (order_id),
    INDEX idx_sku_id (sku_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE fulfillment_progress (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID v4，应用层生成（GC27）',
    order_id VARCHAR(36) NOT NULL COMMENT '所属订单',
    stage_name VARCHAR(64) NOT NULL COMMENT '工序名称（FF3）',
    percent TINYINT UNSIGNED NOT NULL COMMENT '完成百分比 0–100（FF3）',
    remark VARCHAR(512) NULL COMMENT '备注（≤512 rune）',
    created_at DATETIME(3) NOT NULL COMMENT '追加时刻（AD27 按 created_at 倒序；每次追加各发一条 #12）',
    INDEX idx_order_id (order_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE qc_reports (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID v4，应用层生成（GC27）',
    order_id VARCHAR(36) NOT NULL COMMENT '所属订单',
    result ENUM('passed','failed') NOT NULL COMMENT '质检结论（FF5；passed 才推进 QC_PASSED）',
    rework_reason VARCHAR(512) NULL COMMENT 'failed 必填（FF5；归一化后参与去重指纹）',
    report_object_keys JSON NOT NULL COMMENT '报告对象键数组（AD30 至少一份可多份；禁逗号拼接字符串）',
    created_at DATETIME(3) NOT NULL COMMENT '录入时刻（多次追加、无唯一约束 FF6；指纹去重在事务内判）',
    INDEX idx_order_id (order_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE shipping (
    order_id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT '每订单至多一行（PK 兜底防并发重写，FF7）',
    vessel_name VARCHAR(128) NOT NULL COMMENT '船名（订舱必填，FF7）',
    voyage_no VARCHAR(64) NOT NULL COMMENT '航次（订舱必填，FF7）',
    container_no VARCHAR(64) NOT NULL COMMENT '柜号（订舱必填，FF7）',
    etd DATETIME(3) NOT NULL COMMENT '预计离港（存储 UTC、展示按 FE11）',
    remark VARCHAR(512) NULL COMMENT '备注',
    bl_object_key VARCHAR(255) NULL COMMENT '提单 PDF 对象键（FF8 回流复核后落库；#16 与 purpose=bl 下载唯一取值源）',
    created_at DATETIME(3) NOT NULL COMMENT '订舱时刻（应用侧显式写入）'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE saga_compensations (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID v4（OR20 replay {id} 取值源；同订单可多条不同 action）',
    order_id VARCHAR(36) NOT NULL COMMENT '所属订单（uk 前导列承担检索）',
    action VARCHAR(64) NOT NULL COMMENT 'cancel_pending / cancel_before_production / cancel_in_production / refund_after_cancel / refund_after_completed（OR13 五类）',
    payment_biz_no VARCHAR(64) NOT NULL DEFAULT '' COMMENT '取消类固定空串；退款类取对应支付 biz_no（多笔迟到支付各自补偿）',
    reason VARCHAR(512) NULL COMMENT '最近一次失败原因',
    attempts INT UNSIGNED NOT NULL DEFAULT 0 COMMENT '重试次数（上限 10，OR13）',
    status VARCHAR(16) NOT NULL DEFAULT 'RETRYING' COMMENT 'RETRYING / FAILED / SUCCEEDED（OR13 置位判据）',
    next_retry_at DATETIME(3) NULL COMMENT '下次重试时刻（DB 侧时钟 DATE_ADD(NOW(3),退避)，OR13）',
    created_at DATETIME(3) NOT NULL COMMENT '应用侧显式写入（注入 Clock UTC）',
    updated_at DATETIME(3) NOT NULL COMMENT '应用侧显式更新（注入 Clock UTC；禁隐式 ON UPDATE，AD75 / OR13）',
    UNIQUE INDEX uk_order_action_biz (order_id, action, payment_biz_no),
    INDEX idx_status_retry (status, next_retry_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE order_seq (
    `date` CHAR(8) NOT NULL PRIMARY KEY COMMENT 'yyyymmdd（Asia/Shanghai 日界，OR18）',
    seq INT UNSIGNED NOT NULL COMMENT 'Redis 故障时的 DB 降级序号（OR18；LAST_INSERT_ID 同连接续取）'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE order_payments (
    order_id VARCHAR(36) NOT NULL COMMENT '所属订单',
    payment_type ENUM('DEPOSIT','BALANCE') NOT NULL COMMENT '与 payment-svc transactions.payment_type 同枚举（PAY1）',
    seq TINYINT UNSIGNED NOT NULL COMMENT '重开序号（PAY17 由 order-svc 递增，累计上限 5；独立传 CreatePayment）',
    biz_no VARCHAR(64) NOT NULL COMMENT '{order_id}-{DEPOSIT|BALANCE}-{seq}（幂等权威判据在 payment-svc UNIQUE）',
    payment_no VARCHAR(32) NULL COMMENT 'CreatePayment 受理后回填（空号行按 biz_no 查询并回填，OR4）',
    status VARCHAR(16) NOT NULL DEFAULT 'INIT' COMMENT '最近已知状态（PAY16 五态；权威仍是 payment-svc，三处更新点见 O1）',
    created_at DATETIME(3) NOT NULL COMMENT '预插时刻（先写台账再建单；应用侧显式写入）',
    PRIMARY KEY (order_id, payment_type, seq),
    UNIQUE INDEX uk_biz_no (biz_no)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE order_media (
    order_id VARCHAR(36) NOT NULL COMMENT '所属订单（下载归属校验依据）',
    object_key VARCHAR(255) NOT NULL PRIMARY KEY COMMENT '服务端预生成 order-media/{order_id}/{uuid}.{ext}（GC39；禁客户端拼名）',
    purpose VARCHAR(16) NOT NULL COMMENT 'qc_report / bl（purpose 唯一落库点；下载二次校验依据，禁路径猜测）',
    uploaded_by VARCHAR(36) NOT NULL COMMENT '预签发行人（GC29a DECR 键归属固定取本列，不取回流提交人）',
    usable TINYINT(1) NOT NULL DEFAULT 0 COMMENT '预签登记先置 0；HeadObject 复核通过置 1',
    judged_at DATETIME(3) NULL COMMENT '首次回流判定时刻（通过或拒绝；GC29a 仅首次 DECR，重复回流不再扣减）',
    cleanup_claimed_at DATETIME(3) NULL COMMENT '24h 清理 CAS 认领时刻（认领后回流拒绝；超 5min 可重认，FF8）',
    created_at DATETIME(3) NOT NULL COMMENT '预签名签发时写入（应用侧显式写入）',
    INDEX idx_order_id (order_id),
    INDEX idx_cleanup_scan (usable, judged_at, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
