-- 反向删除业务九表（与 up 创建顺序相反；无 FK，直接 DROP）
DROP TABLE IF EXISTS order_media;
DROP TABLE IF EXISTS order_payments;
DROP TABLE IF EXISTS order_seq;
DROP TABLE IF EXISTS saga_compensations;
DROP TABLE IF EXISTS shipping;
DROP TABLE IF EXISTS qc_reports;
DROP TABLE IF EXISTS fulfillment_progress;
DROP TABLE IF EXISTS order_items;
DROP TABLE IF EXISTS orders;
