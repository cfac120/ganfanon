-- 000004_create_contracts
--
-- contracts 表（CT1 列清单为权威源）：订单 1:1 合同渲染快照（content = canonical_text 逐字节原文，
-- CT2 渲染落库、signed 后冻结）。status 三次状态写入（generated → signed → voided），
-- 时间列一律 DATETIME(3)、无 DEFAULT——应用侧显式写入（GC56 ① ③）。
CREATE TABLE IF NOT EXISTS contracts (
    id            VARCHAR(36)  PRIMARY KEY,
    order_id      VARCHAR(36)  NOT NULL,
    customer_id   VARCHAR(36)  NOT NULL,
    status        ENUM('generated','signed','voided') NOT NULL,
    content       LONGTEXT     NOT NULL,
    document_hash CHAR(64)     NOT NULL,
    created_at    DATETIME(3)  NOT NULL,
    signed_at     DATETIME(3)  NULL,
    voided_at     DATETIME(3)  NULL,
    updated_at    DATETIME(3)  NOT NULL,

    UNIQUE KEY uk_contracts_order_id (order_id),
    INDEX      idx_contracts_customer_id (customer_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
