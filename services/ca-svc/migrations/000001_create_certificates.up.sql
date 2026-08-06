CREATE TABLE IF NOT EXISTS certificates (
    cert_id         VARCHAR(41)     PRIMARY KEY,
    user_id         VARCHAR(255)    NOT NULL,
    email           VARCHAR(320)    NOT NULL,
    public_key_pem  TEXT            NOT NULL,
    certificate_pem TEXT            NOT NULL,
    serial_number   VARCHAR(64)     NOT NULL,
    status          ENUM('active','revoked') NOT NULL DEFAULT 'active',
    reason          VARCHAR(512)    NULL,
    issued_at       TIMESTAMP       NOT NULL DEFAULT CURRENT_TIMESTAMP,
    revoked_at      TIMESTAMP       NULL,
    created_at      TIMESTAMP       NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      TIMESTAMP       NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,

    UNIQUE KEY uk_serial_number (serial_number),
    INDEX      idx_user_id (user_id),
    INDEX      idx_status (status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
