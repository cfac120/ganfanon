
-- users
-- U1: users 表 19 列（权威清单见需求 U1）。name/language/region_id/country/role
-- 五列 NOT NULL 无默认值，由服务层固定常量校验兜底（注册/员工创建必填）；
-- created_at/updated_at 必须显式 DEFAULT（pkg/db.InsertRow 跳过零值 time.Time，
-- 无 DEFAULT 则严格模式 INSERT 失败），updated_at 由应用侧显式更新（GC56 ③，
-- 不依赖 MySQL 隐式 ON UPDATE）。
-- 角色为单角色模型（每用户恒一角色，多角色 MVP 不支持）：users.role 直存角色名，
-- 与 JWT claims、gateway X-User-Role header、GW3b 限流角色名、AD2 权限矩阵同值；
-- 不设 roles/user_roles 表（固定 6 角色由 model.Role* 常量承载，应用层白名单校验）。
-- 不建 regions 表：区域取值域与 ID↔名称映射的唯一权威源为 pkg/locale（LO1），
-- users.region_id 不建外键参照、合法性由 model.ValidRegionID* 判定。
--
-- 索引与所服务的查询路径（U1 / U21 ① / U19 / U18）：
--   uk_email            ← 登录按邮箱取用户 / U21 ① 邮箱搜索前缀
--   uk_employee_no      ← U3 显式销售绑定按工号定位（唯一约束本身）
--   idx_sales_id        ← U16 客户列表按 sales_id 过滤 / U8 业绩因子聚合
--   idx_cert_id         ← U13/U21 ① 证书列表与吊销定位（cert_id IS NOT NULL）
--   idx_cert_status     ← U21 ① 证书列表按 cert_status 筛选
--   idx_status_role     ← U19 供应商列表按 status（含 pending_review）与 U18 员工列表筛选

CREATE TABLE users (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成',
    email VARCHAR(320) NOT NULL COMMENT '登录邮箱',
    name VARCHAR(128) NOT NULL COMMENT '姓名，订单/合同抬头必需',
    password_hash VARCHAR(97) NOT NULL COMMENT 'argon2id PHC 串（U25：memory 64MB / iterations 3 / parallelism 2 / salt 16B / hash 32B）',
    region_id TINYINT UNSIGNED NOT NULL COMMENT '固定 9 区域 ID（1-9），服务端常量校验（pkg/locale，LO1）',
    country CHAR(2) NOT NULL COMMENT 'ISO 3166-1 alpha-2 国家码，服务端白名单校验',
    language VARCHAR(8) NOT NULL COMMENT '语言（U8 销售匹配必要条件）',
    role VARCHAR(32) NOT NULL COMMENT '角色名（customer/sales/inspector/admin/senior_admin/supplier），服务端常量白名单校验',
    status ENUM('pending_review','active','disabled') NOT NULL DEFAULT 'active' COMMENT 'pending_review=供应商待审核',
    sales_id VARCHAR(36) NULL COMMENT '绑定销售 user_id，NULL=未分配',
    sales_bound_at DATETIME(3) NULL COMMENT '销售绑定时间（U3/U17 写入；U8 业绩因子 90 天窗口聚合依据）',
    employee_no VARCHAR(32) NULL COMMENT '员工工号，仅员工角色持有；客户/供应商恒 NULL',
    cert_id VARCHAR(41) NULL COMMENT 'ca-svc 证书 ID（CERT-UUID），NULL=未签发',
    cert_status ENUM('active','revoked') NULL COMMENT '证书状态，NULL=未签发',
    cert_issued_at DATETIME(3) NULL COMMENT '证书签发时间，NULL=未签发',
    must_change_password TINYINT(1) NOT NULL DEFAULT 0 COMMENT '首登强制改密标记，仅员工账号适用',
    disabled_at DATETIME(3) NULL COMMENT '禁用时间，NULL=未禁用',
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    UNIQUE KEY uk_email (email),
    UNIQUE KEY uk_employee_no (employee_no),
    INDEX idx_sales_id (sales_id),
    INDEX idx_cert_id (cert_id),
    INDEX idx_cert_status (cert_status),
    INDEX idx_status_role (status, role),
    -- 证书三字段必须同 NULL（未签发）或同非 NULL（已签发）；禁止半写状态，
    -- 否则证书列表的非指针扫描会把异常行放大为整页失败。
    CONSTRAINT chk_users_cert_fields CHECK (
        (cert_id IS NULL AND cert_status IS NULL AND cert_issued_at IS NULL)
        OR (cert_id IS NOT NULL AND cert_status IS NOT NULL AND cert_issued_at IS NOT NULL)
    )
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
