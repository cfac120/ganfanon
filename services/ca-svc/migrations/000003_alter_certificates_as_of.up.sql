-- 000003_alter_certificates_as_of
--
-- certificates 增 not_before / not_after（CA3 第 ④ 段与 CA9 as-of 判定唯一判据，列清单以 CA7 为权威源）；
-- 时间列按 GC56 ① ③ 由 TIMESTAMP + ON UPDATE CURRENT_TIMESTAMP 整改为 DATETIME(3)、应用侧显式更新；
-- user_id 由 VARCHAR(255) 收窄为 VARCHAR(36)；ca_root（000002）时间列同口径整改。
--
-- 执行前置（CT1 迁移登记块）：
--   ① 会话 time_zone 必须为 UTC——TIMESTAMP→DATETIME(3) 的转换按会话时区平移字面值；
--      本地与 helm 的 MySQL 均以 --default-time-zone=+00:00 启动、DSN 固定 loc=UTC（D10），
--      生产为外部托管库时该前提须由托管侧确认。
--   ② 前置人工复核：SELECT COUNT(*) FROM certificates WHERE CHAR_LENGTH(user_id) > 36;
--      必须为 0（收窄在 strict mode 下对超长存量直接报错拦截）。
--   ③ 回填口径：not_before = issued_at − 5 分钟、not_after = issued_at + 1 年（CA2 登记规则）；
--      不解析 certificate_pem——golang-migrate 纯 SQL、MySQL 无 X.509 解析能力。
--      不可重构行不得填零值（零值会令 CA3 ④ / CA9 误判为「尚未生效 / 已过期」），
--      由后续 NOT NULL MODIFY 在 strict mode 下 fail-fast 拦截，CA9 显式 verify_at 分支
--      以 FailedPrecondition（"certificate validity not recorded"）兜底。

-- ② 先可空新增，回填完成后才收紧 NOT NULL
ALTER TABLE certificates
    ADD COLUMN not_before DATETIME(3) NULL,
    ADD COLUMN not_after DATETIME(3) NULL;

-- ③ 存量回填（issued_at NOT NULL 且由应用写入，全量可重构）
UPDATE certificates
SET not_before = issued_at - INTERVAL 5 MINUTE,
    not_after  = issued_at + INTERVAL 1 YEAR;

-- ④ MODIFY 序列：收窄 + 去 DEFAULT / ON UPDATE（应用侧显式写入）
ALTER TABLE certificates
    MODIFY user_id    VARCHAR(36) NOT NULL,
    MODIFY issued_at  DATETIME(3) NOT NULL,
    MODIFY revoked_at DATETIME(3) NULL,
    MODIFY created_at DATETIME(3) NOT NULL,
    MODIFY updated_at DATETIME(3) NOT NULL,
    MODIFY not_before DATETIME(3) NOT NULL,
    MODIFY not_after  DATETIME(3) NOT NULL;

-- ⑤ ca_root 时间列同口径整改
ALTER TABLE ca_root
    MODIFY created_at DATETIME(3) NOT NULL,
    MODIFY updated_at DATETIME(3) NOT NULL;
