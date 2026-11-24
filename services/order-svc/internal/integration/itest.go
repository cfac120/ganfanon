//go:build integration

// Package integration 收敛 order-svc 集成测试（组件⑧，D14 / CI2 / GC32）：
// testcontainers 官方 mysql:8.4 / redis:8.4-alpine / apache/kafka:4.2.0（禁 bitnami；
// 镜像 tag 与 docker-compose.infra.yml 一致，INF1）——容器机制照 payment-svc 同款
// （本服务不 import 其 internal 包，只复制所需机制）。
// 每测试独立临时库、真实迁移执行器；仅 -tags=integration 编译。
package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// SkipIfShort 集成测试统一 skip 入口（make test 默认 -short）。
func SkipIfShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test skipped in short mode; run with -tags=integration")
	}
}

// countRows 单表计数（断言辅助）。
func countRows(t *testing.T, database *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, database.QueryRowContext(context.Background(), query, args...).Scan(&n))
	return n
}

// mustJSON 领域对象 → JSON 字符串（事件 payload 构造辅助）。
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}

// seedOrder 在临时库播种一笔 PENDING 订单 + 明细（供取消 / 履约 / 统计场景）。
func seedOrder(t *testing.T, database *sql.DB, id, orderNo, status string, total string, createdAt time.Time) {
	t.Helper()
	_, err := database.ExecContext(context.Background(),
		`INSERT INTO orders (id, order_no, status, quality_standard, version, customer_name, sales_name, delivery_address, idempotency_key, customer_id, region_id, currency_code, total_amount, coupon_amount, sales_id, created_at)
		 VALUES (?, ?, ?, 1, 0, '客户', '销售', '地址', ?, 'u1', 1, 'USD', ?, '0.00', 's1', ?)`,
		id, orderNo, status, "key-"+id, total, createdAt)
	require.NoError(t, err)
	_, err = database.ExecContext(context.Background(),
		`INSERT INTO order_items (id, order_id, sku_id, product_id, product_name, spec, category, pattern, qty, original_price, created_at)
		 VALUES (?, ?, 'sku1', 'p1', '产品', '规格', 'porcelain', '花色', 10, '10.00', ?)`,
		"item-"+id, id, createdAt)
	require.NoError(t, err)
}
