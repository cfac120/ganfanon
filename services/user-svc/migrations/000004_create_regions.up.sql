-- U1: regions 表——区域定义（ID↔名称）权威源落在 user-svc（requirements.md U1/PR13）。
-- 固定 9 区域，种子与 model.regionNames 常量映射一致（同源同步：改区域须同时改
-- 本迁移种子与 model 常量）；users.region_id 引用 regions.id，服务端仍走 model
-- 常量校验（O(1)，表供展示/查询）。product-svc 不建 regions 表，region_prices
-- 仅作 region→价格系数映射（PR4/PR13）。

CREATE TABLE regions (
    id TINYINT UNSIGNED NOT NULL PRIMARY KEY COMMENT '区域 ID（1-9），users.region_id 引用',
    name VARCHAR(64) NOT NULL COMMENT '区域名称（英文）'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

INSERT INTO regions (id, name) VALUES
    (1, 'East Asia'),
    (2, 'Southeast Asia'),
    (3, 'Middle East'),
    (4, 'Western Europe'),
    (5, 'Central Eastern Europe'),
    (6, 'North America'),
    (7, 'South America'),
    (8, 'Africa'),
    (9, 'Oceania');
