-- 逆序回滚：先删种子表依赖方，再删业务表（expand-contract 删除类变更隔一发布周期，DP3b）
DROP TABLE quality_coefficients;
DROP TABLE region_coefficients;
DROP TABLE media;
DROP TABLE categories;
DROP TABLE skus;
DROP TABLE products;
