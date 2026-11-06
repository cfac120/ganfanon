-- 000001_create_payment_tables（down）
--
-- 回滚顺序：先删退款表 refunds，再删支付表 transactions（IF EXISTS 保证可重入）。
DROP TABLE IF EXISTS refunds;
DROP TABLE IF EXISTS transactions;
