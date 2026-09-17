ALTER TABLE users
    DROP INDEX idx_cert_status_issued,
    DROP INDEX idx_role_created_at,
    DROP INDEX idx_role_status,
    DROP INDEX idx_cert_id;
