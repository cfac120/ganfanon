-- users
-- U1: users 表 18 列。name/language/region_id/country/role 五列 NOT NULL 无默认值，
-- 由服务层固定常量校验兜底（注册/员工创建必填）；created_at/updated_at 必须显式
-- DEFAULT（pkg/db.InsertRow 跳过零值 time.Time，无 DEFAULT 则严格模式 INSERT 失败）。
-- 角色为单角色模型（每用户恒一角色，多角色 MVP 不支持）：users.role 直存角色名，
-- 与 JWT claims、gateway X-User-Role header、GW3b 限流角色名、AD2 权限矩阵同值；
-- 不设 roles/user_roles 表（固定 7 角色由 model.Role* 常量承载，应用层白名单校验）。

CREATE TABLE users (
    id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成',
    email VARCHAR(320) NOT NULL COMMENT '登录邮箱',
    name VARCHAR(128) NOT NULL COMMENT '姓名，订单/合同抬头必需',
    password_hash VARCHAR(72) NOT NULL COMMENT 'bcrypt 哈希（60 字符预留）',
    region_id TINYINT NOT NULL COMMENT '固定 9 区域 ID（1-9），服务端常量校验',
    country CHAR(2) NOT NULL COMMENT 'ISO 3166-1 alpha-2 国家码，服务端白名单校验',
    language VARCHAR(8) NOT NULL COMMENT '语言（U8 销售匹配必要条件）',
    role VARCHAR(32) NOT NULL COMMENT '角色名（customer/sales/order_tracker/inspector/admin/senior_admin/supplier），服务端常量白名单校验',
    status ENUM('pending_review','active','disabled') NOT NULL DEFAULT 'active' COMMENT 'pending_review=供应商待审核',
    sales_id VARCHAR(36) NULL COMMENT '绑定销售 user_id，NULL=未分配',
    employee_no VARCHAR(32) NULL COMMENT '员工工号，仅员工角色持有；客户/供应商恒 NULL',
    cert_id VARCHAR(41) NULL COMMENT 'ca-svc 证书 ID（CERT-UUID），NULL=未签发',
    cert_status ENUM('active','revoked') NULL COMMENT '证书状态，NULL=未签发',
    cert_issued_at TIMESTAMP NULL COMMENT '证书签发时间，NULL=未签发',
    must_change_password TINYINT(1) NOT NULL DEFAULT 0 COMMENT '首登强制改密标记，仅员工账号适用',
    disabled_at TIMESTAMP NULL COMMENT '禁用时间，NULL=未禁用',
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
    UNIQUE KEY uk_email (email),
    UNIQUE KEY uk_employee_no (employee_no),
    INDEX idx_sales_id (sales_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
