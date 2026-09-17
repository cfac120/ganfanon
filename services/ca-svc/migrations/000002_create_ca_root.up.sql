CREATE TABLE IF NOT EXISTS ca_root (
    id              TINYINT         PRIMARY KEY,
    cert_pem        TEXT            NOT NULL,
    private_key_enc TEXT            NOT NULL COMMENT 'AES-256-GCM encrypted private key (nonce stored inline with ciphertext)',
    created_at      TIMESTAMP       NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      TIMESTAMP       NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
