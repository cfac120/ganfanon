package testkit

import (
	"context"
	"database/sql"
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
