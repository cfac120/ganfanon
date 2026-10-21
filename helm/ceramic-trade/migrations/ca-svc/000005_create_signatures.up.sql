-- 000005_create_signatures
--
-- signatures 表（CT1 列清单为权威源）：不可变行（CT4 签署后冻结、无任何 UPDATE 路径），
-- 不设 created_at / updated_at——signed_at 即落库时刻（CT1 2026-10-17 登记）。
-- order_id UNIQUE 是 CT8 签章幂等的数据库层权威判据（1062 → 幂等返回既有签名）。
-- signature 以 base64 标准编码存储、无换行（CT1 登记口径）；signed_ip 存明文真实 IP（CT4）。
CREATE TABLE IF NOT EXISTS signatures (
    id            VARCHAR(36)  PRIMARY KEY,
    order_id      VARCHAR(36)  NOT NULL,
    cert_id       VARCHAR(41)  NOT NULL,
    document_hash CHAR(64)     NOT NULL,
    signature     TEXT         NOT NULL,
    signed_ip     VARCHAR(45)  NULL,
    signed_at     DATETIME(3)  NOT NULL,

    UNIQUE KEY uk_signatures_order_id (order_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
