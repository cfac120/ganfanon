-- 000002_create_ca_root
--
-- ca_root 表（列清单以 CA1 为唯一权威源，本文件与之逐列一致）：单行表（id TINYINT PK）、
-- 私钥以 AES-256-GCM 加密落库（nonce 与密文同行）；根证书有效期由 X.509 自身承载、不另设时间列（CA1）。
-- 时间列一律 DATETIME(3)、无 DEFAULT / ON UPDATE——应用侧显式写入（GC56 ① ③，与 000001 同口径；
-- 原 000003_alter_certificates_as_of 的同口径整改已并入本文件，序号 3 空缺封存不复用）。
CREATE TABLE IF NOT EXISTS ca_root (
    id              TINYINT         PRIMARY KEY,
    cert_pem        TEXT            NOT NULL,
    private_key_enc TEXT            NOT NULL COMMENT 'AES-256-GCM encrypted private key (nonce stored inline with ciphertext)',
    created_at      DATETIME(3)     NOT NULL,
    updated_at      DATETIME(3)     NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
