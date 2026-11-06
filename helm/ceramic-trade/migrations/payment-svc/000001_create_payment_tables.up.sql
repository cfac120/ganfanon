-- 000001_create_payment_tables
--
-- transactions / refunds 两表（列清单与类型以 PAY1 为唯一权威源，本文件与之逐列一致）：
--   - 幂等权威判据 = transactions.biz_no / refunds.refund_no 的 UNIQUE（PAY5）；
--     (order_id, payment_type, seq) 组合 UNIQUE 防并发重开歧义（PAY17 的 Aborted 分支）；
--   - refunds 无 status / currency_code / updated_at——行存在即退款已落库（终态，PAY1 / PAY19 ①），
--     idempotency_key 仅审计留存、不建 UNIQUE（非幂等判据，PAY5）；
--   - 时间列一律 DATETIME(3)、无 DEFAULT / ON UPDATE——应用侧显式写入 UTC 毫秒值（GC56 ① ③）；
--   - 仅建两张业务表，不建 outbox / processed_events / consumer_dead_letter（PAY13 直接发布，不入 Outbox）。
--
-- 会话前提：MySQL 以 --default-time-zone=+00:00 启动、DSN 固定 loc=UTC（D10 / GC56 ④）。
CREATE TABLE IF NOT EXISTS transactions (
    id             BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
    biz_no         VARCHAR(64)   NOT NULL,
    seq            TINYINT UNSIGNED NOT NULL,
    payment_no     VARCHAR(32)   NOT NULL,
    trade_no       VARCHAR(64)   NULL,
    order_id       VARCHAR(36)   NOT NULL,
    amount         DECIMAL(12,2) NOT NULL,
    currency_code  CHAR(3)       NOT NULL,
    payment_type   ENUM('DEPOSIT','BALANCE') NOT NULL,
    payment_method ENUM('PAYPAL','ALIPAY','T_T') NOT NULL,
    status         ENUM('INIT','SUCCESS','FAILED','CLOSED','REFUNDED') NOT NULL DEFAULT 'INIT',
    expire_at      DATETIME(3)   NOT NULL,
    created_at     DATETIME(3)   NOT NULL,
    UNIQUE KEY uk_transactions_biz_no (biz_no),
    UNIQUE KEY uk_transactions_payment_no (payment_no),
    UNIQUE KEY uk_transactions_order_type_seq (order_id, payment_type, seq)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS refunds (
    id              BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
    refund_no       VARCHAR(64)   NOT NULL,
    biz_no          VARCHAR(64)   NOT NULL,
    amount          DECIMAL(12,2) NOT NULL,
    reason          VARCHAR(512)  NULL,
    idempotency_key VARCHAR(64)   NULL,
    created_at      DATETIME(3)   NOT NULL,
    UNIQUE KEY uk_refunds_refund_no (refund_no),
    KEY idx_refunds_biz_no (biz_no)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
