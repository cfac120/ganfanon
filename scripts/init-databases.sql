-- init-databases.sql — MySQL 容器首次启动时自动创建 6 个服务独立数据库 + 每服务独立账号
-- 口径：GC20（每服务独立 Database，禁止跨库 JOIN）+ GC40（字符集/排序规则统一 utf8mb4 + utf8mb4_0900_ai_ci，禁止混用）
--      + GC41（MySQL 每服务独立账号、仅授权自身库；
--      root 仅用于初始化与迁移）。账号名 = 服务名下划线形式（user_svc / product_svc / ...）。
-- 密码：dev 统一值 ceramic-dev（与各服务 .env.example 的 MYSQL_PASSWORD 一致）；
--      生产由 K8s 每服务专属 Secret 注入（GC43；见 helm templates/secrets.yaml 的 $svcKeys）。
-- 执行时机：MySQL 官方镜像 entrypoint 仅在"空数据卷首次启动"时执行；改本文件对既有卷无效，
--          需 docker compose down -v 重建（INF6）。

CREATE DATABASE IF NOT EXISTS user_db     CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
CREATE DATABASE IF NOT EXISTS product_db  CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
CREATE DATABASE IF NOT EXISTS order_db    CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
CREATE DATABASE IF NOT EXISTS sourcing_db CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
CREATE DATABASE IF NOT EXISTS payment_db  CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;
CREATE DATABASE IF NOT EXISTS ca_db       CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci;

-- 每服务独立账号（GC41）：仅授权自身库，禁止跨库
CREATE USER IF NOT EXISTS 'user_svc'@'%'     IDENTIFIED BY 'ceramic-dev';
CREATE USER IF NOT EXISTS 'product_svc'@'%'  IDENTIFIED BY 'ceramic-dev';
CREATE USER IF NOT EXISTS 'order_svc'@'%'    IDENTIFIED BY 'ceramic-dev';
CREATE USER IF NOT EXISTS 'sourcing_svc'@'%' IDENTIFIED BY 'ceramic-dev';
CREATE USER IF NOT EXISTS 'payment_svc'@'%'  IDENTIFIED BY 'ceramic-dev';
CREATE USER IF NOT EXISTS 'ca_svc'@'%'       IDENTIFIED BY 'ceramic-dev';

GRANT ALL PRIVILEGES ON user_db.*     TO 'user_svc'@'%';
GRANT ALL PRIVILEGES ON product_db.*  TO 'product_svc'@'%';
GRANT ALL PRIVILEGES ON order_db.*    TO 'order_svc'@'%';
GRANT ALL PRIVILEGES ON sourcing_db.* TO 'sourcing_svc'@'%';
GRANT ALL PRIVILEGES ON payment_db.*  TO 'payment_svc'@'%';
GRANT ALL PRIVILEGES ON ca_db.*       TO 'ca_svc'@'%';

FLUSH PRIVILEGES;
