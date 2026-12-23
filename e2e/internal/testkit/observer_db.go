package testkit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	mysql "github.com/go-sql-driver/mysql"
)

// observerAccountPrefix 是只读观察账号名前缀：断言一律禁用 root/迁移/服务账号（§5.4），
// 仅接受 e2e-bootstrap 创建的 e2e_ro_* 只读账号。
const observerAccountPrefix = "e2e_ro_"

// Observers 是 6 库只读观察账号连接池（仅 SELECT；不得用来造数或推进状态，总述 §4.2）。
type Observers struct {
	kit *Kit
	dbs map[string]*sql.DB
}

// OpenObservers 打开全部 6 个只读观察账号（journey/resilience 必需，缺失即返回错误由调用方 Fatal）。
// 拒绝 root/迁移/服务账号（仅接受 e2e_ro_* 前缀），并 Ping 验证连通。
func OpenObservers(kit *Kit) (*Observers, error) {
	ctx := context.Background()
	dbs := map[string]*sql.DB{}
	closeAll := func() {
		for _, db := range dbs {
			_ = db.Close()
		}
	}
	for _, svc := range ObserverServices {
		dsn := kit.Cfg.ObserverDSNs[svc]
		if dsn == "" {
			closeAll()
			return nil, fmt.Errorf("缺只读观察 DSN %s（journey 必需；先跑 e2e-bootstrap 并导出 DSN）", ObserverDSNKeys[svc])
		}
		cfg, err := mysql.ParseDSN(dsn)
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("观察 DSN %s 解析失败: %w", ObserverDSNKeys[svc], err)
		}
		if !strings.HasPrefix(cfg.User, observerAccountPrefix) {
			closeAll()
			return nil, fmt.Errorf("观察账号须为 %s* 只读账号，禁 root/迁移/服务账号（got 账号前缀不符）", observerAccountPrefix)
		}
		db, err := sql.Open("mysql", dsn)
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("打开观察库 %s: %w", svc, err)
		}
		db.SetMaxOpenConns(2)
		db.SetConnMaxLifetime(5 * time.Minute)
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = db.PingContext(pctx)
		cancel()
		if err != nil {
			_ = db.Close()
			closeAll()
			return nil, fmt.Errorf("观察库 %s 连通失败: %w", svc, err)
		}
		dbs[svc] = db
	}
	return &Observers{kit: kit, dbs: dbs}, nil
}

// Close 关闭全部观察连接。
func (o *Observers) Close() {
	for _, db := range o.dbs {
		_ = db.Close()
	}
}

// CheckReadOnly 对每个观察账号执行 SHOW GRANTS，断言仅含 USAGE（无权限基线）与 SELECT，
// 无任何写权限（普通 fixture 全程无业务表写即证，§5.4 完成判据）。
func (o *Observers) CheckReadOnly(ctx context.Context) error {
	for _, svc := range ObserverServices {
		grants, err := o.showGrants(ctx, o.dbs[svc])
		if err != nil {
			return fmt.Errorf("观察账号 %s SHOW GRANTS: %w", svc, err)
		}
		if len(grants) != 2 {
			return fmt.Errorf("观察账号 %s 授权条数 = %d, want 2（USAGE + 本库 SELECT）", svc, len(grants))
		}
		for _, g := range grants {
			if !IsReadOnlyGrantForDB(g, svc+"_db") {
				return fmt.Errorf("观察账号 %s 含非本库 SELECT 授权（须仅只读）: %s", svc, g)
			}
		}
	}
	return nil
}

// IsReadOnlyGrant 判定一条 SHOW GRANTS 语句是否仅只读：USAGE（无权限基线）或特定库级 SELECT。
// GRANT OPTION、全局 SELECT 与其他任何权限一律拒绝。
func IsReadOnlyGrant(g string) bool {
	return IsReadOnlyGrantForDB(g, "")
}

// IsReadOnlyGrantForDB 在 IsReadOnlyGrant 基础上要求 SELECT 仅授予 dbName 对应数据库。
func IsReadOnlyGrantForDB(g, dbName string) bool {
	upper := strings.ToUpper(g)
	if strings.Contains(upper, "WITH GRANT OPTION") {
		return false
	}
	if strings.Contains(upper, "GRANT USAGE ON *.*") {
		return true
	}
	if !strings.HasPrefix(upper, "GRANT SELECT ON ") {
		return false
	}
	if strings.HasPrefix(upper, "GRANT SELECT ON *.*") {
		return false
	}
	if dbName != "" {
		db := strings.ToUpper(dbName)
		return strings.HasPrefix(upper, "GRANT SELECT ON `"+db+"`.*") ||
			strings.HasPrefix(upper, "GRANT SELECT ON "+db+".*")
	}
	return strings.HasPrefix(upper, "GRANT SELECT ON `") && strings.Contains(upper, "`.*") ||
		strings.Contains(upper, ".*")
}

func (o *Observers) showGrants(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SHOW GRANTS")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// SourcingReplica 只读查 sourcing 副本中某供应商的 status 与标签行（§5.3 同步判据）。
// 行不存在返回 status=""（尚未同步），不报错。
func (o *Observers) SourcingReplica(ctx context.Context, supplierID string) (string, []Tag, error) {
	db := o.dbs["sourcing"]
	var status string
	err := db.QueryRowContext(ctx, "SELECT status FROM suppliers WHERE supplier_id = ?", supplierID).Scan(&status)
	if err == sql.ErrNoRows {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("查 sourcing 供应商副本: %w", err)
	}
	rows, err := db.QueryContext(ctx, "SELECT category, quality_standard FROM supplier_tags WHERE supplier_id = ?", supplierID)
	if err != nil {
		return "", nil, fmt.Errorf("查 sourcing 标签副本: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var tags []Tag
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.Category, &t.QualityStandard); err != nil {
			return "", nil, err
		}
		tags = append(tags, t)
	}
	return status, tags, rows.Err()
}

// WaitSupplierReplicaSync 有界等待供应商副本与标签同步到 sourcing（status=active 且标签集合与本轮写入一致）。
// 只读 DSN 查表，不经 REST 名录（GET /sourcing/suppliers 不含标签，不能充当标签同步判据，§9.4）。
func WaitSupplierReplicaSync(ctx context.Context, kit *Kit, obs *Observers, supplierID string, wantTags []Tag, budget time.Duration) error {
	want := map[string]int{}
	for _, t := range wantTags {
		want[t.Category] = t.QualityStandard
	}
	return kit.Eventually(ctx, "供应商副本+标签同步到 sourcing", supplierID, budget, func() (bool, string, error) {
		status, tags, err := obs.SourcingReplica(ctx, supplierID)
		if err != nil {
			return false, "", err
		}
		if status != "active" {
			return false, fmt.Sprintf("status=%q", status), nil
		}
		got := map[string]int{}
		for _, t := range tags {
			got[t.Category] = t.QualityStandard
		}
		if !tagSetEqual(want, got) {
			return false, fmt.Sprintf("status=active tags=%v want=%v", got, want), nil
		}
		return true, "status=active tags match", nil
	})
}

func tagSetEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// ProductCoefficients 只读读取 product_db 的区域/质量系数种子（PR13/PR23），供展示价独立计算比对。
// 返回 region_id→coefficient 与 quality_standard→coefficient 的十进制字符串映射。
func (o *Observers) ProductCoefficients(ctx context.Context) (region map[int]string, quality map[int]string, err error) {
	db := o.dbs["product"]
	region = map[int]string{}
	quality = map[int]string{}
	rrows, err := db.QueryContext(ctx, "SELECT region_id, coefficient FROM region_coefficients")
	if err != nil {
		return nil, nil, fmt.Errorf("读区域系数种子: %w", err)
	}
	defer func() { _ = rrows.Close() }()
	for rrows.Next() {
		var id int
		var coeff string
		if err := rrows.Scan(&id, &coeff); err != nil {
			return nil, nil, err
		}
		region[id] = coeff
	}
	if err := rrows.Err(); err != nil {
		return nil, nil, err
	}
	qrows, err := db.QueryContext(ctx, "SELECT quality_standard, coefficient FROM quality_coefficients")
	if err != nil {
		return nil, nil, fmt.Errorf("读质量系数种子: %w", err)
	}
	defer func() { _ = qrows.Close() }()
	for qrows.Next() {
		var id int
		var coeff string
		if err := qrows.Scan(&id, &coeff); err != nil {
			return nil, nil, err
		}
		quality[id] = coeff
	}
	return region, quality, qrows.Err()
}

// OrderRow 只读读取本轮订单一行的状态/版本/时间戳/金额（状态机与横向断言用，O1/OR11）。
// 行不存在返回 found=false。仅 SELECT，不推进状态。
type OrderRow struct {
	Status         string
	Version        int
	QualityStandard int
	TotalAmount    string
	CouponAmount   string
	CouponID       *string
	SalesID        *string
	SupplierID     *string
	InspectorID    *string
	CreatedAt      time.Time
	ConfirmedAt    *time.Time
	SourcingAt     *time.Time
	SourcingReviewAt *time.Time
	SupplierSelectedAt *time.Time
	ProductionAt   *time.Time
	QcPassedAt     *time.Time
	ShippedAt      *time.Time
	CompletedAt    *time.Time
	CancelledAt    *time.Time
	ContractSignedAt *time.Time
	PreparedAt     *time.Time
}

// OrderByID 按 order_id 只读查订单行（journey 状态机断言的权威落库值）。
func (o *Observers) OrderByID(ctx context.Context, orderID string) (*OrderRow, bool, error) {
	db := o.dbs["order"]
	row := db.QueryRowContext(ctx, `SELECT status, version, quality_standard, total_amount, coupon_amount,
		coupon_id, sales_id, supplier_id, inspector_id, created_at, confirmed_at, sourcing_at,
		sourcing_review_at, supplier_selected_at, production_at, qc_passed_at, shipped_at, completed_at,
		cancelled_at, contract_signed_at, prepared_at FROM orders WHERE id = ?`, orderID)
	var r OrderRow
	err := row.Scan(&r.Status, &r.Version, &r.QualityStandard, &r.TotalAmount, &r.CouponAmount,
		&r.CouponID, &r.SalesID, &r.SupplierID, &r.InspectorID, &r.CreatedAt, &r.ConfirmedAt, &r.SourcingAt,
		&r.SourcingReviewAt, &r.SupplierSelectedAt, &r.ProductionAt, &r.QcPassedAt, &r.ShippedAt, &r.CompletedAt,
		&r.CancelledAt, &r.ContractSignedAt, &r.PreparedAt)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("查订单行: %w", err)
	}
	return &r, true, nil
}

// CouponInstanceRow 只读读取券实例状态/有效期快照（PR16/PR19 断言用）。
type CouponInstanceRow struct {
	Status      string
	DiscountRate string
	ValidFrom   time.Time
	ExpiresAt   time.Time
	UsedAt      *time.Time
}

// CouponInstanceByID 按实例 ID 只读查券行（product_db）。
func (o *Observers) CouponInstanceByID(ctx context.Context, couponID string) (*CouponInstanceRow, bool, error) {
	db := o.dbs["product"]
	row := db.QueryRowContext(ctx, `SELECT status, discount_rate, valid_from, expires_at, used_at
		FROM coupon_instances WHERE id = ?`, couponID)
	var r CouponInstanceRow
	err := row.Scan(&r.Status, &r.DiscountRate, &r.ValidFrom, &r.ExpiresAt, &r.UsedAt)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("查券实例: %w", err)
	}
	return &r, true, nil
}

// SourcingRequestRow 只读读取寻源单状态/截止/受邀集合（S1/S2/S4 断言用）。
type SourcingRequestRow struct {
	ID              string
	Status          string
	OrderID         string
	Deadline        time.Time
	QualityStandard int
	Categories      []string
	SupplierID      *string
	QuoteCount      int
}

// SourcingByOrderID 按 order_id 只读查寻源单（订单与寻源 1:1，S2）。行不存在返回 found=false。
func (o *Observers) SourcingByOrderID(ctx context.Context, orderID string) (*SourcingRequestRow, bool, error) {
	db := o.dbs["sourcing"]
	row := db.QueryRowContext(ctx, `SELECT id, status, order_id, deadline, quality_standard, categories,
		supplier_id, quote_count FROM sourcing_requests WHERE order_id = ?`, orderID)
	var r SourcingRequestRow
	var catsJSON string
	err := row.Scan(&r.ID, &r.Status, &r.OrderID, &r.Deadline, &r.QualityStandard, &catsJSON, &r.SupplierID, &r.QuoteCount)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("查寻源单: %w", err)
	}
	if err := json.Unmarshal([]byte(catsJSON), &r.Categories); err != nil {
		return nil, false, fmt.Errorf("解码寻源 categories: %w", err)
	}
	return &r, true, nil
}

// CertRow 只读读取 ca_db 证书行的状态/有效期/吊销时刻（CA2/CA7/CA9 as-of 断言用）。
type CertRow struct {
	Status    string
	Reason    *string
	NotBefore time.Time
	NotAfter  time.Time
	RevokedAt *time.Time
}

// CertByID 按 cert_id 只读查证书行。行不存在返回 found=false。
func (o *Observers) CertByID(ctx context.Context, certID string) (*CertRow, bool, error) {
	db := o.dbs["ca"]
	row := db.QueryRowContext(ctx, `SELECT status, reason, not_before, not_after, revoked_at
		FROM certificates WHERE cert_id = ?`, certID)
	var r CertRow
	err := row.Scan(&r.Status, &r.Reason, &r.NotBefore, &r.NotAfter, &r.RevokedAt)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("查证书行: %w", err)
	}
	return &r, true, nil
}

// UserExistsByEmail 只读判断 user_db 是否存在该邮箱的 users 行（PoP 负向「不落 users 行」断言）。
func (o *Observers) UserExistsByEmail(ctx context.Context, email string) (bool, error) {
	db := o.dbs["user"]
	var n int
	err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE email = ?", email).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("查 users 行: %w", err)
	}
	return n > 0, nil
}

// SourcingInvitedSuppliers 只读读取某寻源单的邀约快照供应商集合（sourcing_invitations，S1）。
func (o *Observers) SourcingInvitedSuppliers(ctx context.Context, sourcingID string) ([]string, error) {
	db := o.dbs["sourcing"]
	rows, err := db.QueryContext(ctx, "SELECT supplier_id FROM sourcing_invitations WHERE sourcing_id = ?", sourcingID)
	if err != nil {
		return nil, fmt.Errorf("查邀约快照: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
