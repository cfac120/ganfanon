-- init-databases.sql — MySQL 容器首次启动时自动创建 9 个服务独立数据库 + 授权
-- 匹配架构 §一 (1.3)：每服务独立 Database，禁止跨库 JOIN
-- 9 个数据库对应 9 个使用 MySQL 的服务（notify-svc 使用 MongoDB，不在此列）

CREATE DATABASE IF NOT EXISTS user_db     CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE DATABASE IF NOT EXISTS product_db  CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE DATABASE IF NOT EXISTS order_db    CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE DATABASE IF NOT EXISTS sourcing_db CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE DATABASE IF NOT EXISTS payment_db  CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE DATABASE IF NOT EXISTS coupon_db   CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE DATABASE IF NOT EXISTS review_db   CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE DATABASE IF NOT EXISTS contract_db CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
CREATE DATABASE IF NOT EXISTS ca_db      CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;

GRANT ALL PRIVILEGES ON user_db.*     TO 'ceramic'@'%';
GRANT ALL PRIVILEGES ON product_db.*  TO 'ceramic'@'%';
GRANT ALL PRIVILEGES ON order_db.*    TO 'ceramic'@'%';
GRANT ALL PRIVILEGES ON sourcing_db.* TO 'ceramic'@'%';
GRANT ALL PRIVILEGES ON payment_db.*  TO 'ceramic'@'%';
GRANT ALL PRIVILEGES ON coupon_db.*   TO 'ceramic'@'%';
GRANT ALL PRIVILEGES ON review_db.*   TO 'ceramic'@'%';
GRANT ALL PRIVILEGES ON contract_db.* TO 'ceramic'@'%';
GRANT ALL PRIVILEGES ON ca_db.*       TO 'ceramic'@'%';

FLUSH PRIVILEGES;
