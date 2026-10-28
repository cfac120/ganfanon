-- 000001_create_certificates
--
-- certificates 表（列清单与类型以 CA7 为唯一权威源，本文件与之逐列一致）：
-- 时间列一律 DATETIME(3)、无 DEFAULT / ON UPDATE——应用侧显式写入（GC56 ① ③）；
-- not_before / not_after 为 CA3 第 ④ 段与 CA9 as-of 判定的唯一判据（CA2 的
-- 「有效期 1 年、NotBefore 回拨 5 分钟」即由签发路径落此两列）；user_id VARCHAR(36)
-- 与 GC27 的对外 ID 口径同宽（应用层 uuid.NewString 预生成，禁自增主键）。
--
-- 序号登记：原 000003_alter_certificates_as_of 的列变更已并入本文件与 000002
-- （项目未建库、未上线，无历史环境承载 ALTER，故按「建表即终态」合并；
-- 序号 3 空缺封存不复用，同 user-svc 序号 4；golang-migrate 按文件名排序应用，不要求序号连续）。
--
-- 会话前提（与 000002 同）：本地与 helm 的 MySQL 均以 --default-time-zone=+00:00 启动、
-- DSN 固定 loc=UTC（D10）；生产为外部托管库时该前提须由托管侧确认。
CREATE TABLE IF NOT EXISTS certificates (
    cert_id         VARCHAR(41)     PRIMARY KEY,
    user_id         VARCHAR(36)     NOT NULL,
    email           VARCHAR(320)    NOT NULL,
    public_key_pem  TEXT            NOT NULL,
    certificate_pem TEXT            NOT NULL,
    serial_number   VARCHAR(64)     NOT NULL,
    status          ENUM('active','revoked') NOT NULL DEFAULT 'active',
    reason          VARCHAR(512)    NULL,
    issued_at       DATETIME(3)     NOT NULL,
    revoked_at      DATETIME(3)     NULL,
    not_before      DATETIME(3)     NOT NULL,
    not_after       DATETIME(3)     NOT NULL,
    created_at      DATETIME(3)     NOT NULL,
    updated_at      DATETIME(3)     NOT NULL,

    UNIQUE KEY uk_serial_number (serial_number),
    INDEX      idx_user_id (user_id),
    INDEX      idx_status (status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
