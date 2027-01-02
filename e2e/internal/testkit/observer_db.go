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

// TimeGrantKind 是时间 fixture 写账号一条 SHOW GRANTS 的归类（04 授权清单口径）。
type TimeGrantKind int

const (
	TimeGrantOther      TimeGrantKind = iota // 清单外：GRANT OPTION、角色、全局/库级/列级授权、其它库表或任何其它权限
	TimeGrantUsage                           // *.* USAGE 基线
	TimeGrantTableWrite                      // dbName.table 表级的 SELECT、UPDATE
)

// ClassifyTimeWriterGrant 判定时间写账号的一条 SHOW GRANTS：清单内只认 *.* USAGE 与
// dbName.table 的表级 SELECT、UPDATE（两者顺序无关），其余一律归 TimeGrantOther。
// 多条授权的整体判定（USAGE 基线、每表至多一条、清单内/齐全）见 CheckTimeWriterGrants / CheckTimeWriterGrantsComplete。
func ClassifyTimeWriterGrant(g, dbName, table string) TimeGrantKind {
	u := strings.ToUpper(strings.TrimSpace(g))
	if strings.Contains(u, "WITH GRANT OPTION") {
		return TimeGrantOther
	}
	if strings.HasPrefix(u, "GRANT USAGE ON *.* TO ") {
		return TimeGrantUsage
	}
	rest, ok := strings.CutPrefix(u, "GRANT ")
	if !ok {
		return TimeGrantOther
	}
	privList, rest, onOK := strings.Cut(rest, " ON ")
	target, _, toOK := strings.Cut(rest, " TO ")
	if !onOK || !toOK {
		return TimeGrantOther
	}
	privs := strings.ReplaceAll(privList, " ", "")
	if privs != "SELECT,UPDATE" && privs != "UPDATE,SELECT" {
		return TimeGrantOther
	}
	dbPart, tablePart, dotOK := strings.Cut(target, ".")
	if !dotOK || strings.Trim(dbPart, "`") != strings.ToUpper(dbName) || strings.Trim(tablePart, "`") != strings.ToUpper(table) {
		return TimeGrantOther
	}
	return TimeGrantTableWrite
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
	Status             string
	Version            int
	QualityStandard    int
	TotalAmount        string
	CouponAmount       string
	CouponID           *string
	SalesID            *string
	SupplierID         *string
	InspectorID        *string
	CreatedAt          time.Time
	ConfirmedAt        *time.Time
	SourcingAt         *time.Time
	SourcingReviewAt   *time.Time
	SupplierSelectedAt *time.Time
	ProductionAt       *time.Time
	QcPassedAt         *time.Time
	ShippedAt          *time.Time
	CompletedAt        *time.Time
	CancelledAt        *time.Time
	ContractSignedAt   *time.Time
	PreparedAt         *time.Time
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

// OrderNoByID 只读读取订单号（OR18 并发不重号断言用）。行不存在返回错误。
func (o *Observers) OrderNoByID(ctx context.Context, orderID string) (string, error) {
	var no string
	err := o.dbs["order"].QueryRowContext(ctx, "SELECT order_no FROM orders WHERE id = ?", orderID).Scan(&no)
	if err != nil {
		return "", fmt.Errorf("查订单号: %w", err)
	}
	return no, nil
}

// CouponInstanceRow 只读读取券实例状态/有效期快照（PR16/PR19 断言用）。
type CouponInstanceRow struct {
	Status       string
	DiscountRate string
	ValidFrom    time.Time
	ExpiresAt    time.Time
	UsedAt       *time.Time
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

// CouponUsageRow 只读读取核销记录（PR17/PR18/PR19 断言用）。
type CouponUsageRow struct {
	ID               string
	CouponInstanceID string
	OrderID          string
	CustomerID       string
	IdempotencyKey   string
	CouponAmount     string
}

// CouponUsagesByCoupon 按券实例只读查核销记录（used 时恰 1 行；回滚后删除）。
func (o *Observers) CouponUsagesByCoupon(ctx context.Context, couponInstanceID string) ([]CouponUsageRow, error) {
	rows, err := o.dbs["product"].QueryContext(ctx,
		`SELECT id, coupon_instance_id, order_id, customer_id, idempotency_key, coupon_amount FROM coupon_usages WHERE coupon_instance_id = ?`, couponInstanceID)
	if err != nil {
		return nil, fmt.Errorf("查核销记录: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []CouponUsageRow
	for rows.Next() {
		var r CouponUsageRow
		if err := rows.Scan(&r.ID, &r.CouponInstanceID, &r.OrderID, &r.CustomerID, &r.IdempotencyKey, &r.CouponAmount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CouponInstanceCountByTemplate 只读统计某模板已发放实例数（PR14 配额不超发断言用）。
func (o *Observers) CouponInstanceCountByTemplate(ctx context.Context, templateID string) (int, error) {
	var n int
	err := o.dbs["product"].QueryRowContext(ctx, "SELECT COUNT(*) FROM coupon_instances WHERE template_id = ?", templateID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计模板实例: %w", err)
	}
	return n, nil
}

// SourcingRequestRow 只读读取寻源单状态/截止/受邀集合（S1/S2/S4 断言用）。
type SourcingItem struct {
	ProductName string `json:"product_name"`
	Spec        string `json:"spec"`
	Qty         int    `json:"qty"`
}

type SourcingRequestRow struct {
	ID              string
	Status          string
	OrderID         string
	Deadline        time.Time
	QualityStandard int
	Categories      []string
	Items           []SourcingItem
	SupplierID      *string
	QuoteCount      int
}

// SourcingByOrderID 按 order_id 只读查寻源单（订单与寻源 1:1，S2）。行不存在返回 found=false。
func (o *Observers) SourcingByOrderID(ctx context.Context, orderID string) (*SourcingRequestRow, bool, error) {
	db := o.dbs["sourcing"]
	row := db.QueryRowContext(ctx, `SELECT id, status, order_id, deadline, quality_standard, categories, items,
		supplier_id, quote_count FROM sourcing_requests WHERE order_id = ?`, orderID)
	var r SourcingRequestRow
	var catsJSON, itemsJSON string
	err := row.Scan(&r.ID, &r.Status, &r.OrderID, &r.Deadline, &r.QualityStandard, &catsJSON, &itemsJSON, &r.SupplierID, &r.QuoteCount)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("查寻源单: %w", err)
	}
	if err := json.Unmarshal([]byte(catsJSON), &r.Categories); err != nil {
		return nil, false, fmt.Errorf("解码寻源 categories: %w", err)
	}
	if err := json.Unmarshal([]byte(itemsJSON), &r.Items); err != nil {
		return nil, false, fmt.Errorf("解码寻源 items: %w", err)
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

// CaRootCertPEM 只读读取 ca_root 单行表的根证书 PEM（CA1；GC46「证书 PEM 禁入日志」的
// canary 值来源——真实证书材料，仅内存持有用于检索比对，绝不入证据/日志）。
func (o *Observers) CaRootCertPEM(ctx context.Context) (string, error) {
	var certPEM string
	if err := o.dbs["ca"].QueryRowContext(ctx, `SELECT cert_pem FROM ca_root WHERE id = 1`).Scan(&certPEM); err != nil {
		return "", fmt.Errorf("读 ca_root 根证书: %w", err)
	}
	if !strings.Contains(certPEM, "-----BEGIN CERTIFICATE-----") {
		return "", fmt.Errorf("ca_root.cert_pem 非 CERTIFICATE PEM 形态")
	}
	return certPEM, nil
}

// ContractIDByOrderID 只读读取订单合同 ID，供按 contract:{id} 定位 VoidContract 审计。
func (o *Observers) ContractIDByOrderID(ctx context.Context, orderID string) (string, error) {
	var id string
	if err := o.dbs["ca"].QueryRowContext(ctx, `SELECT id FROM contracts WHERE order_id = ?`, orderID).Scan(&id); err != nil {
		return "", fmt.Errorf("读订单合同 ID: %w", err)
	}
	return id, nil
}

// SignatureSignedIP 只读读取某订单签章行的 signed_ip（CT4：明文真实客户端 IP，经 gateway 归一后
// 由 order-svc 传给 ca-svc 落库）。行不存在（尚未签章）返回 found=false；列为 NULL 时返回空串。
// 供「伪造 X-Forwarded-For / X-Real-IP 不得改变客户端 IP」断言对照（GW2 / 安全基线③）。
func (o *Observers) SignatureSignedIP(ctx context.Context, orderID string) (string, bool, error) {
	var signedIP sql.NullString
	err := o.dbs["ca"].QueryRowContext(ctx,
		`SELECT signed_ip FROM signatures WHERE order_id = ?`, orderID).Scan(&signedIP)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("查签章行 signed_ip: %w", err)
	}
	return signedIP.String, true, nil
}

// SignatureCountByOrder 只读统计某订单签章行数（CT8 order_id UNIQUE，重放不新增）。
func (o *Observers) SignatureCountByOrder(ctx context.Context, orderID string) (int, error) {
	var n int
	err := o.dbs["ca"].QueryRowContext(ctx, "SELECT COUNT(*) FROM signatures WHERE order_id = ?", orderID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计签章行: %w", err)
	}
	return n, nil
}

// UserStatusByID 只读读取用户状态（U20 审核终态断言用）。行不存在返回错误。
func (o *Observers) UserStatusByID(ctx context.Context, userID string) (string, error) {
	var status string
	err := o.dbs["user"].QueryRowContext(ctx, "SELECT status FROM users WHERE id = ?", userID).Scan(&status)
	if err != nil {
		return "", fmt.Errorf("查用户状态: %w", err)
	}
	return status, nil
}

// UserCountByEmail 只读统计某邮箱的 users 行数（① email 唯一约束重放不新增断言用）。
func (o *Observers) UserCountByEmail(ctx context.Context, email string) (int, error) {
	var n int
	err := o.dbs["user"].QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE email = ?", email).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计邮箱用户行: %w", err)
	}
	return n, nil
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

func (o *Observers) CertExistsByEmail(ctx context.Context, email string) (bool, error) {
	var n int
	err := o.dbs["ca"].QueryRowContext(ctx, "SELECT COUNT(*) FROM certificates WHERE email = ?", email).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("查证书副作用: %w", err)
	}
	return n > 0, nil
}

func (o *Observers) UserEmailByID(ctx context.Context, userID string) (string, error) {
	var email string
	err := o.dbs["user"].QueryRowContext(ctx, "SELECT email FROM users WHERE id = ?", userID).Scan(&email)
	if err != nil {
		return "", fmt.Errorf("查用户邮箱: %w", err)
	}
	return email, nil
}

func (o *Observers) CouponTemplateCountByName(ctx context.Context, name string) (int, error) {
	var n int
	err := o.dbs["product"].QueryRowContext(ctx, "SELECT COUNT(*) FROM coupon_templates WHERE name = ?", name).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计券模板名称行数: %w", err)
	}
	return n, nil
}

func (o *Observers) CouponTemplateNameByID(ctx context.Context, id string) (string, error) {
	var name string
	err := o.dbs["product"].QueryRowContext(ctx, "SELECT name FROM coupon_templates WHERE id = ?", id).Scan(&name)
	if err != nil {
		return "", fmt.Errorf("读券模板名称: %w", err)
	}
	return name, nil
}

func (o *Observers) ProductCountByPattern(ctx context.Context, pattern string) (int, error) {
	var n int
	err := o.dbs["product"].QueryRowContext(ctx, "SELECT COUNT(*) FROM products WHERE pattern = ?", pattern).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计产品花色行数: %w", err)
	}
	return n, nil
}

type SourcingBidRow struct {
	QuoteAmount   string
	QuoteLeadDays int
}

func (o *Observers) SourcingBidBySupplier(ctx context.Context, sourcingID, supplierID string) (SourcingBidRow, int, error) {
	var row SourcingBidRow
	err := o.dbs["sourcing"].QueryRowContext(ctx,
		"SELECT quote_amount, quote_lead_days FROM bids WHERE sourcing_id = ? AND supplier_id = ?", sourcingID, supplierID).
		Scan(&row.QuoteAmount, &row.QuoteLeadDays)
	if err != nil {
		return SourcingBidRow{}, 0, fmt.Errorf("查供应商报价: %w", err)
	}
	var count int
	if err := o.dbs["sourcing"].QueryRowContext(ctx,
		"SELECT COUNT(*) FROM bids WHERE sourcing_id = ? AND supplier_id = ?", sourcingID, supplierID).Scan(&count); err != nil {
		return SourcingBidRow{}, 0, fmt.Errorf("统计供应商报价行数: %w", err)
	}
	return row, count, nil
}

// TransactionRow 只读读取上游支付单（PAY5 幂等/重开断言用）。
type TransactionRow struct {
	PaymentNo   string
	BizNo       string
	Seq         int
	PaymentType string
	Status      string
}

// TransactionsByOrder 按 order_id 只读查全部上游支付单（seq 升序）。
func (o *Observers) TransactionsByOrder(ctx context.Context, orderID string) ([]TransactionRow, error) {
	rows, err := o.dbs["payment"].QueryContext(ctx,
		`SELECT payment_no, biz_no, seq, payment_type, status FROM transactions WHERE order_id = ? ORDER BY payment_type, seq`, orderID)
	if err != nil {
		return nil, fmt.Errorf("查上游支付单: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []TransactionRow
	for rows.Next() {
		var r TransactionRow
		if err := rows.Scan(&r.PaymentNo, &r.BizNo, &r.Seq, &r.PaymentType, &r.Status); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// OrderPaymentRow 只读读取订单支付台账行（PAY17 重开 seq 断言用）。
type OrderPaymentRow struct {
	PaymentType string
	Seq         int
	BizNo       string
	PaymentNo   *string
	Status      string
}

// OrderPaymentsByOrder 按 order_id 只读查支付台账（seq 升序）。
func (o *Observers) OrderPaymentsByOrder(ctx context.Context, orderID string) ([]OrderPaymentRow, error) {
	rows, err := o.dbs["order"].QueryContext(ctx,
		`SELECT payment_type, seq, biz_no, payment_no, status FROM order_payments WHERE order_id = ? ORDER BY payment_type, seq`, orderID)
	if err != nil {
		return nil, fmt.Errorf("查支付台账: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []OrderPaymentRow
	for rows.Next() {
		var r OrderPaymentRow
		if err := rows.Scan(&r.PaymentType, &r.Seq, &r.BizNo, &r.PaymentNo, &r.Status); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type OrderSideEffects struct {
	Orders              int
	PaymentLedgers      int
	PaymentTransactions int
}

func (o *Observers) PaymentStatusesByNo(ctx context.Context, orderID, paymentNo string) (string, string, error) {
	var upstream, ledger string
	if err := o.dbs["payment"].QueryRowContext(ctx, "SELECT status FROM transactions WHERE payment_no = ?", paymentNo).Scan(&upstream); err != nil {
		return "", "", fmt.Errorf("查上游支付状态: %w", err)
	}
	if err := o.dbs["order"].QueryRowContext(ctx, "SELECT status FROM order_payments WHERE order_id = ? AND payment_no = ?", orderID, paymentNo).Scan(&ledger); err != nil {
		return "", "", fmt.Errorf("查订单支付台账状态: %w", err)
	}
	return upstream, ledger, nil
}

func (o *Observers) OrderSideEffectsByIdempotencyKey(ctx context.Context, key string) (OrderSideEffects, error) {
	var out OrderSideEffects
	if err := o.dbs["order"].QueryRowContext(ctx, "SELECT COUNT(*) FROM orders WHERE idempotency_key = ?", key).Scan(&out.Orders); err != nil {
		return out, fmt.Errorf("查订单副作用: %w", err)
	}
	if err := o.dbs["order"].QueryRowContext(ctx, `SELECT COUNT(*) FROM order_payments op
		JOIN orders o ON o.id = op.order_id WHERE o.idempotency_key = ?`, key).Scan(&out.PaymentLedgers); err != nil {
		return out, fmt.Errorf("查支付台账副作用: %w", err)
	}
	rows, err := o.dbs["order"].QueryContext(ctx, "SELECT id FROM orders WHERE idempotency_key = ?", key)
	if err != nil {
		return out, fmt.Errorf("查副作用订单 ID: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return out, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	for _, id := range ids {
		var n int
		if err := o.dbs["payment"].QueryRowContext(ctx, "SELECT COUNT(*) FROM transactions WHERE order_id = ?", id).Scan(&n); err != nil {
			return out, fmt.Errorf("查上游支付副作用: %w", err)
		}
		out.PaymentTransactions += n
	}
	return out, nil
}

type OrderItemSnapshot struct {
	ProductName string
	Spec        string
	Qty         int
}

func (o *Observers) OrderItemsByOrderID(ctx context.Context, orderID string) ([]OrderItemSnapshot, error) {
	rows, err := o.dbs["order"].QueryContext(ctx, "SELECT product_name, spec, qty FROM order_items WHERE order_id = ? ORDER BY sku_id", orderID)
	if err != nil {
		return nil, fmt.Errorf("查订单明细快照: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []OrderItemSnapshot
	for rows.Next() {
		var it OrderItemSnapshot
		if err := rows.Scan(&it.ProductName, &it.Spec, &it.Qty); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

type OutboxEvent struct {
	ID          string
	EventType   string
	Payload     map[string]any
	PublishedAt *time.Time
}

func (o *Observers) OutboxEventsByType(ctx context.Context, aggregateID, eventType string) ([]OutboxEvent, error) {
	return o.OutboxEventsByTypeIn(ctx, "order", aggregateID, eventType)
}

// OutboxEventsByTypeIn 按指定服务库（order/user/sourcing 三服务持 outbox）查某聚合某类型事件。
func (o *Observers) OutboxEventsByTypeIn(ctx context.Context, dbSvc, aggregateID, eventType string) ([]OutboxEvent, error) {
	rows, err := o.dbs[dbSvc].QueryContext(ctx, `SELECT id, event_type, payload, published_at FROM outbox
		WHERE aggregate_id = ? AND event_type = ? ORDER BY created_at, id`, aggregateID, eventType)
	if err != nil {
		return nil, fmt.Errorf("查 Outbox 事件: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []OutboxEvent
	for rows.Next() {
		var ev OutboxEvent
		var raw []byte
		if err := rows.Scan(&ev.ID, &ev.EventType, &raw, &ev.PublishedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &ev.Payload); err != nil {
			return nil, fmt.Errorf("解码 Outbox payload: %w", err)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

type MediaRow struct {
	ObjectKey          string
	Bucket             string
	Kind               string
	Usable             bool
	JudgedAt           *time.Time
	ThumbnailObjectKey *string
	DetailObjectKey    *string
}

func (o *Observers) ProductCreatedAt(ctx context.Context, productID string) (time.Time, error) {
	var ts time.Time
	err := o.dbs["product"].QueryRowContext(ctx, "SELECT created_at FROM products WHERE id = ?", productID).Scan(&ts)
	if err != nil {
		return time.Time{}, fmt.Errorf("查产品创建时刻: %w", err)
	}
	return ts, nil
}

func (o *Observers) MediaCountByObjectKey(ctx context.Context, objectKey string) (int, error) {
	var n int
	err := o.dbs["product"].QueryRowContext(ctx, "SELECT COUNT(*) FROM media WHERE object_key = ?", objectKey).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计媒体对象键行数: %w", err)
	}
	return n, nil
}

func (o *Observers) MediaByObjectKey(ctx context.Context, objectKey string) (MediaRow, bool, error) {
	rows, err := o.dbs["product"].QueryContext(ctx, `SELECT object_key, bucket, kind, usable, judged_at,
		thumbnail_object_key, detail_object_key FROM media WHERE object_key = ?`, objectKey)
	if err != nil {
		return MediaRow{}, false, fmt.Errorf("查媒体登记行: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		var r MediaRow
		if err := rows.Scan(&r.ObjectKey, &r.Bucket, &r.Kind, &r.Usable, &r.JudgedAt, &r.ThumbnailObjectKey, &r.DetailObjectKey); err != nil {
			return MediaRow{}, false, err
		}
		return r, true, rows.Err()
	}
	return MediaRow{}, false, rows.Err()
}

func (o *Observers) MediaByObjectKeys(ctx context.Context, objectKeys []string) (map[string]MediaRow, error) {
	out := map[string]MediaRow{}
	if len(objectKeys) == 0 {
		return out, nil
	}
	marks := make([]string, len(objectKeys))
	args := make([]any, len(objectKeys))
	for i, k := range objectKeys {
		marks[i] = "?"
		args[i] = k
	}
	query := `SELECT object_key, bucket, kind, usable, judged_at, thumbnail_object_key, detail_object_key FROM media
		WHERE object_key IN (` + strings.Join(marks, ",") + `)`
	rows, err := o.dbs["product"].QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("批量查媒体判定行: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var r MediaRow
		if err := rows.Scan(&r.ObjectKey, &r.Bucket, &r.Kind, &r.Usable, &r.JudgedAt, &r.ThumbnailObjectKey, &r.DetailObjectKey); err != nil {
			return nil, err
		}
		out[r.ObjectKey] = r
	}
	return out, rows.Err()
}
