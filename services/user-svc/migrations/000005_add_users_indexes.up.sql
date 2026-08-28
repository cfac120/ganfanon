-- 000005: users 表补充查询索引（审查 M2/M3/M4）。
-- 000001 仅有 uk_email/uk_employee_no/idx_sales_id，以下热路径此前全表扫描：
--   M2: GetUserByCertID（U13 每次吊销定位 users 行的唯一路径）→ idx_cert_id
--   M3: ListActiveSales（每次客户注册自动分配）/ GetUserIDsByRoles（每次供应商
--       注册 #31 事件 target 解析）/ ListStaff 等 role 过滤 + created_at 倒序列表
--       → idx_role_status 与 idx_role_created_at
--   M4: ListCertificates ORDER BY cert_issued_at DESC 翻页 filesort
--       → idx_cert_status_issued（cert_status 在前服务可选状态筛选）
ALTER TABLE users
    ADD INDEX idx_cert_id (cert_id),
    ADD INDEX idx_role_status (role, status),
    ADD INDEX idx_role_created_at (role, created_at),
    ADD INDEX idx_cert_status_issued (cert_status, cert_issued_at);
