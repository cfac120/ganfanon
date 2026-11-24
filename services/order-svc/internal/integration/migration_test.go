//go:build integration

package integration

import (
	"context"
	"database/sql"
	"testing"

	"github.com/cfac120/ganfanon/pkg/db/dbtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMigration_UpDownUp — D14 / DP3b：隔离库 up/down/up 演练 + 13 表结构断言
// （9 业务表 VerifyColumns + 4 框架表）+ saga updated_at 无隐式 ON UPDATE。
func TestMigration_UpDownUp(t *testing.T) {
	SkipIfShort(t)
	database := DB(t)
	ctx := context.Background()

	// 13 表齐全。
	var tables int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()`).Scan(&tables))
	assert.Equal(t, 13, tables)

	// 9 业务表列名与 O1 权威清单逐列一致（VerifyColumns 泛型按 db tag 比对）。
	verify := func(table string, missing, extra []string, err error) {
		t.Helper()
		require.NoError(t, err)
		assert.Empty(t, missing, "%s missing columns", table)
		assert.Empty(t, extra, "%s extra columns", table)
	}
	m, e, err := dbtest.VerifyColumns[ordersRow](database, "orders")
	verify("orders", m, e, err)
	m, e, err = dbtest.VerifyColumns[orderItemsRow](database, "order_items")
	verify("order_items", m, e, err)
	m, e, err = dbtest.VerifyColumns[progressRow](database, "fulfillment_progress")
	verify("fulfillment_progress", m, e, err)
	m, e, err = dbtest.VerifyColumns[qcRow](database, "qc_reports")
	verify("qc_reports", m, e, err)
	m, e, err = dbtest.VerifyColumns[shippingRow](database, "shipping")
	verify("shipping", m, e, err)
	m, e, err = dbtest.VerifyColumns[sagaRow](database, "saga_compensations")
	verify("saga_compensations", m, e, err)
	m, e, err = dbtest.VerifyColumns[seqRow](database, "order_seq")
	verify("order_seq", m, e, err)
	m, e, err = dbtest.VerifyColumns[paymentsRow](database, "order_payments")
	verify("order_payments", m, e, err)
	m, e, err = dbtest.VerifyColumns[mediaRow](database, "order_media")
	verify("order_media", m, e, err)

	// saga_compensations.updated_at 无隐式 ON UPDATE（OR13 / GC56 ③）。
	var extra string
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT EXTRA FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'saga_compensations' AND COLUMN_NAME = 'updated_at'`).Scan(&extra))
	assert.NotContains(t, extra, "on update")

	// 关键索引 / 唯一键。
	assertUniqueIndex(t, database, "orders", "uk_idempotency_key")
	assertUniqueIndex(t, database, "orders", "uk_order_no")
	assertNonUniqueIndex(t, database, "orders", "idx_status_created")
	assertUniqueIndex(t, database, "order_payments", "uk_biz_no")
	assertUniqueIndex(t, database, "saga_compensations", "uk_order_action_biz")
	assertNonUniqueIndex(t, database, "order_media", "idx_cleanup_scan")

	// down → 表清空 → up 恢复（expand-contract 演练）。
	mconn := MigrationConn(t, database)
	RunMigrations(t, mconn, downFiles...)
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()`).Scan(&tables))
	assert.Equal(t, 0, tables)
	RunMigrations(t, mconn, migrationFiles...)
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()`).Scan(&tables))
	assert.Equal(t, 13, tables)
}

// indexNonUnique 读 information_schema 中索引的 NON_UNIQUE（0 = 唯一）。
func indexNonUnique(t *testing.T, database *sql.DB, table, index string) int {
	t.Helper()
	var nonUnique int
	require.NoError(t, database.QueryRowContext(context.Background(),
		`SELECT NON_UNIQUE FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND INDEX_NAME = ? LIMIT 1`,
		table, index).Scan(&nonUnique))
	return nonUnique
}

func assertUniqueIndex(t *testing.T, database *sql.DB, table, index string) {
	t.Helper()
	assert.Equal(t, 0, indexNonUnique(t, database, table, index), "%s should be UNIQUE", index)
}

func assertNonUniqueIndex(t *testing.T, database *sql.DB, table, index string) {
	t.Helper()
	assert.Equal(t, 1, indexNonUnique(t, database, table, index), "%s should be non-unique", index)
}

// 本地校验行结构（db tag 与 O1 权威清单一致；D14 列名漂移门禁）。
type ordersRow struct {
	ID                 string  `db:"id"`
	OrderNo            string  `db:"order_no"`
	Status             string  `db:"status"`
	QualityStandard    int     `db:"quality_standard"`
	Version            int     `db:"version"`
	CustomerName       string  `db:"customer_name"`
	SalesName          string  `db:"sales_name"`
	DeliveryAddress    string  `db:"delivery_address"`
	IdempotencyKey     string  `db:"idempotency_key"`
	PreparedAt         *string `db:"prepared_at"`
	ContractSignedAt   *string `db:"contract_signed_at"`
	CancelRequestedAt  *string `db:"cancel_requested_at"`
	CustomerID         string  `db:"customer_id"`
	RegionID           int     `db:"region_id"`
	CurrencyCode       string  `db:"currency_code"`
	TotalAmount        string  `db:"total_amount"`
	CouponID           *string `db:"coupon_id"`
	CouponAmount       string  `db:"coupon_amount"`
	SalesID            *string `db:"sales_id"`
	SupplierID         *string `db:"supplier_id"`
	InspectorID        *string `db:"inspector_id"`
	SupplierLeadDays   *int    `db:"supplier_lead_days"`
	CreatedAt          string  `db:"created_at"`
	ConfirmedAt        *string `db:"confirmed_at"`
	SourcingAt         *string `db:"sourcing_at"`
	SourcingReviewAt   *string `db:"sourcing_review_at"`
	SupplierSelectedAt *string `db:"supplier_selected_at"`
	ProductionAt       *string `db:"production_at"`
	QcPassedAt         *string `db:"qc_passed_at"`
	ShippedAt          *string `db:"shipped_at"`
	CompletedAt        *string `db:"completed_at"`
	CancelledAt        *string `db:"cancelled_at"`
}

type orderItemsRow struct {
	ID            string `db:"id"`
	OrderID       string `db:"order_id"`
	SkuID         string `db:"sku_id"`
	ProductID     string `db:"product_id"`
	ProductName   string `db:"product_name"`
	Spec          string `db:"spec"`
	Category      string `db:"category"`
	Pattern       string `db:"pattern"`
	Qty           int    `db:"qty"`
	OriginalPrice string `db:"original_price"`
	CreatedAt     string `db:"created_at"`
}

type progressRow struct {
	ID        string  `db:"id"`
	OrderID   string  `db:"order_id"`
	StageName string  `db:"stage_name"`
	Percent   int     `db:"percent"`
	Remark    *string `db:"remark"`
	CreatedAt string  `db:"created_at"`
}

type qcRow struct {
	ID               string  `db:"id"`
	OrderID          string  `db:"order_id"`
	Result           string  `db:"result"`
	ReworkReason     *string `db:"rework_reason"`
	ReportObjectKeys string  `db:"report_object_keys"`
	CreatedAt        string  `db:"created_at"`
}

type shippingRow struct {
	OrderID     string  `db:"order_id"`
	VesselName  string  `db:"vessel_name"`
	VoyageNo    string  `db:"voyage_no"`
	ContainerNo string  `db:"container_no"`
	Etd         string  `db:"etd"`
	Remark      *string `db:"remark"`
	BlObjectKey *string `db:"bl_object_key"`
	CreatedAt   string  `db:"created_at"`
}

type sagaRow struct {
	ID           string  `db:"id"`
	OrderID      string  `db:"order_id"`
	Action       string  `db:"action"`
	PaymentBizNo string  `db:"payment_biz_no"`
	Reason       *string `db:"reason"`
	Attempts     int     `db:"attempts"`
	Status       string  `db:"status"`
	NextRetryAt  *string `db:"next_retry_at"`
	CreatedAt    string  `db:"created_at"`
	UpdatedAt    string  `db:"updated_at"`
}

type seqRow struct {
	Date string `db:"date"`
	Seq  int    `db:"seq"`
}

type paymentsRow struct {
	OrderID     string  `db:"order_id"`
	PaymentType string  `db:"payment_type"`
	Seq         int     `db:"seq"`
	BizNo       string  `db:"biz_no"`
	PaymentNo   *string `db:"payment_no"`
	Status      string  `db:"status"`
	CreatedAt   string  `db:"created_at"`
}

type mediaRow struct {
	OrderID          string  `db:"order_id"`
	ObjectKey        string  `db:"object_key"`
	Purpose          string  `db:"purpose"`
	UploadedBy       string  `db:"uploaded_by"`
	Usable           bool    `db:"usable"`
	JudgedAt         *string `db:"judged_at"`
	CleanupClaimedAt *string `db:"cleanup_claimed_at"`
	CreatedAt        string  `db:"created_at"`
}
