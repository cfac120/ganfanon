-- 按依赖反向删除（先删消费方，后删被引用表）；业务表间无 FK（S1 未登记）。
DROP TABLE IF EXISTS cancelled_orders;
DROP TABLE IF EXISTS sourcing_invitations;
DROP TABLE IF EXISTS supplier_tags;
DROP TABLE IF EXISTS suppliers;
DROP TABLE IF EXISTS bids;
DROP TABLE IF EXISTS sourcing_requests;
