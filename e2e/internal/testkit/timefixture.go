package testkit

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	mysql "github.com/go-sql-driver/mysql"
)

// 时间 fixture（04 阶段 11 操作 1 / 纪律 1）：只回拨**本轮 RunID 创建的行**的时间戳，
// 更新前校验业务 ID 与 RunID 归属证据；**禁止 INSERT 任何业务行**；每次回拨记录
// 表名/主键/原值/新值/SQL/RunID/执行时间到证据目录。用最小授权的时间写账号
// （仅清单内各表 SELECT+UPDATE），仅 ./timetravel 与 ./disruptive 可用。
// 数据回拨只动 DB 行时间戳、不动进程时钟（覆盖台账 D.3）。

// TimeFixtureTables 是时间写账号授权表清单（04 阶段 11 操作 7 的唯一授权依据，代码为操作权威源）：
// 服务 → 允许回拨的表 → 允许回拨的时间戳列。由覆盖台账 D 段全部「需回拨」项（含 ./disruptive
// 内的回拨项）汇总；清单外的表/列一律不授权、不回拨。ca_db 无回拨目标，故无 ca 账号。
var TimeFixtureTables = map[string]map[string][]string{
	"user": {
		"outbox": {"published_at"}, // OB2/OB9 已发布行 7 天清理
	},
	"order": {
		"orders":           {"created_at", "sourcing_at", "sourcing_review_at", "shipped_at"}, // EV8①②③④ / OR20③
		"order_media":      {"created_at", "cleanup_claimed_at"},                              // 24h 未回流清理 + 崩溃 5min 重认
		"outbox":           {"published_at"},                                                  // OB2/OB9
		"processed_events": {"processed_at"},                                                  // OB7①（./disruptive 长等待尾巴）
	},
	"sourcing": {
		// quote_deadline_notified_at 仅复原用：既有 timetravel 用例恢复 deadline 原值时按原值写回；
		// D 段无「需回拨」项回拨它，不得借它重置 #8 已提醒标记来重触发（纪律 1：不手工改状态）。
		"sourcing_requests": {"deadline", "quote_deadline_notified_at"}, // 寻源截止 / #8 提醒 / GC32-46 / N21N39
		"outbox":            {"published_at"},                           // OB2/OB9
		"processed_events":  {"processed_at"},                           // OB7①
	},
	"product": {
		"media":            {"created_at", "cleanup_claimed_at"}, // 24h 未回流清理 + 崩溃 5min 重认
		"coupon_instances": {"expires_at"},                       // PR10 到期提醒/翻转（./disruptive）
		"processed_events": {"processed_at"},                     // OB7①
	},
	"payment": {
		"transactions": {"expire_at"}, // PAY11 惰性关单
	},
}

// TimeDSNKeys 是时间 fixture 写 DSN 的环境键（服务名 → env key），e2e-bootstrap 以同名键导出。
// 沿用既有 E2E_TIME_DSN_SOURCING 命名（阶段 7 提前落位的 timetravel 用例已用）。
var TimeDSNKeys = map[string]string{
	"user":     "E2E_TIME_DSN_USER",
	"product":  "E2E_TIME_DSN_PRODUCT",
	"order":    "E2E_TIME_DSN_ORDER",
	"sourcing": "E2E_TIME_DSN_SOURCING",
	"payment":  "E2E_TIME_DSN_PAYMENT",
}

// timeWriterAccountPrefix 是时间写账号名前缀（禁 root/迁移/服务账号）。
const timeWriterAccountPrefix = "e2e_time_"

// identifierRe 校验拼接进 SQL 的主键列名为安全标识符（表/列已经白名单校验，主键列名另防注入）。
var identifierRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// allowedColumnsFor 把某服务的授权表清单转成 表→列集合（回拨校验用）。
func allowedColumnsFor(svc string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for table, cols := range TimeFixtureTables[svc] {
		m := map[string]bool{}
		for _, c := range cols {
			m[c] = true
		}
		out[table] = m
	}
	return out
}

// CheckTimeWriterGrants 按库白名单校验时间写账号的 SHOW GRANTS：恰一条 *.* USAGE 基线，
// 其余每条须为清单内该库某表的表级 SELECT,UPDATE（顺序无关），每表至多一条；
// 拒 INSERT/DELETE/其它权限、清单外表/库、库级/列级授权、GRANT OPTION、角色。
// 这是「仅含清单内各表的 SELECT/UPDATE、无 INSERT/DELETE、无清单外表」判据的机械核验。
// 允许只授清单的一个子集（一次运行可能只用其中几表）：缺的表会在首次读写时以 1142 失败，不会静默；
// 建号后要求齐全的核验用 CheckTimeWriterGrantsComplete。
func CheckTimeWriterGrants(grants []string, svc string) error {
	return checkTimeWriterGrants(grants, svc, false)
}

// CheckTimeWriterGrantsComplete 在 CheckTimeWriterGrants 之上要求清单内该库**每一张表**都有授权，
// 供 e2e-bootstrap 建号后自验（判据「按授权表清单建出的账号」须齐全，否则 GRANT 漏发不会被发现）。
func CheckTimeWriterGrantsComplete(grants []string, svc string) error {
	return checkTimeWriterGrants(grants, svc, true)
}

func checkTimeWriterGrants(grants []string, svc string, requireAll bool) error {
	tables := TimeFixtureTables[svc]
	if len(tables) == 0 {
		return fmt.Errorf("服务 %s 无回拨授权表清单", svc)
	}
	dbName := svc + "_db"
	usage := 0
	seen := map[string]bool{}
	for i, g := range grants {
		if ClassifyTimeWriterGrant(g, dbName, "") == TimeGrantUsage {
			usage++
			continue
		}
		matched := ""
		for table := range tables {
			if ClassifyTimeWriterGrant(g, dbName, table) == TimeGrantTableWrite {
				matched = table
				break
			}
		}
		if matched == "" {
			// 不回显授权原文（可能含账号/权限细节）；只指明第几条在白名单外。
			return fmt.Errorf("时间写账号 %s 第 %d/%d 条授权在白名单外（仅允许 *.* USAGE 与清单内 %s 各表的 SELECT,UPDATE）", svc, i+1, len(grants), dbName)
		}
		if seen[matched] {
			return fmt.Errorf("时间写账号 %s 表 %s 授权重复", svc, matched)
		}
		seen[matched] = true
	}
	if usage != 1 {
		return fmt.Errorf("时间写账号 %s USAGE 基线条数 = %d, want 1", svc, usage)
	}
	if requireAll && len(seen) != len(tables) {
		return fmt.Errorf("时间写账号 %s 授权表数 = %d, want %d（清单内 %s 各表须齐全）", svc, len(seen), len(tables), dbName)
	}
	return nil
}

// timeDB 是时间 fixture 的最小持久化依赖（便于不触网单测）：读单值字符串（可空）、读单时间戳（可空）、
// 受守卫的 UPDATE。
type timeDB interface {
	// QueryString 读单值；列值为 NULL 时 valid=false。
	QueryString(ctx context.Context, query string, args ...any) (val string, valid bool, err error)
	// QueryTime 读单时间戳列；列值为 NULL 时返回 NullTime.Valid=false。
	QueryTime(ctx context.Context, query string, args ...any) (sql.NullTime, error)
	ExecUpdate(ctx context.Context, query string, args ...any) (int64, error)
}

// sqlTimeDB 是 timeDB 的真实 MySQL 实现。ExecUpdate 经 guardUpdate 拒绝任何非 UPDATE 语句。
type sqlTimeDB struct{ db *sql.DB }

func (s sqlTimeDB) QueryString(ctx context.Context, query string, args ...any) (string, bool, error) {
	var v sql.NullString
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&v); err != nil {
		return "", false, err
	}
	return v.String, v.Valid, nil
}

// QueryTime 依赖 DSN parseTime=true（OpenTimeWriterDB 强制）：驱动已把 DATETIME/TIMESTAMP 转成 time.Time，
// 这里按 sql.NullTime 接收，NULL 与非 NULL 都能表达。
func (s sqlTimeDB) QueryTime(ctx context.Context, query string, args ...any) (sql.NullTime, error) {
	var v sql.NullTime
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&v); err != nil {
		return sql.NullTime{}, err
	}
	return v, nil
}

func (s sqlTimeDB) ExecUpdate(ctx context.Context, query string, args ...any) (int64, error) {
	if err := guardUpdate(query); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// guardUpdate 是写路径守卫：仅放行单条 UPDATE，拒绝多语句及 INSERT/DELETE/DDL 等任何其它语句
// （纪律 1「禁止 INSERT 任何业务行」的机械保证，叠加账号无 INSERT 授权）。
func guardUpdate(stmt string) error {
	if strings.Contains(stmt, ";") {
		return fmt.Errorf("时间 fixture 写路径仅允许单条 UPDATE，拒绝分号")
	}
	u := strings.ToUpper(strings.TrimSpace(stmt))
	if !strings.HasPrefix(u, "UPDATE ") {
		return fmt.Errorf("时间 fixture 写路径仅允许 UPDATE，拒绝该语句")
	}
	return nil
}

// RollbackSpec 描述一次时间戳回拨。Table/Column 须在授权清单内；PKColumn/PKValue 定位本轮业务行
// （Rollback 另以 COUNT(*)==1 守卫主键谓词唯一，拒非唯一主键扩及他轮行）。
//
// 归属校验为双因子（纪律 1「更新前校验业务 ID 与 RunID 证据」），缺一不可：
//   - OwnerColumn / OwnerValue：目标行上的归属列及其期望值（如 orders.customer_id = 本轮客户 user_id、
//     sourcing_requests.order_id = 本轮订单号）。Rollback 在 UPDATE 前从**目标行本身**读回该列并要求
//     相等，把 UPDATE 绑定到「经核对确属本轮主体的那一行」，而不是只凭调用方声明。
//   - RunIDProof：本轮主体含 RunID 的归属证据（如该客户经只读通道取回的邮箱）。最小授权写账号无跨库
//     SELECT，proof 与 OwnerValue 的对应关系由调用方经只读通道保证（沿用 timetravel writeDeadline 契约）；
//     不得传入与 OwnerValue 无关的含 RunID 串。
type RollbackSpec struct {
	Table       string
	PKColumn    string
	PKValue     string
	Column      string
	OwnerColumn string
	OwnerValue  string
	NewValue    time.Time
	RunIDProof  string
}

// TimeFixture 是某服务库的时间回拨句柄（守卫写路径 + 证据）。
type TimeFixture struct {
	kit     *Kit
	svc     string
	db      timeDB
	closer  *sql.DB
	allowed map[string]map[string]bool
}

// OpenTimeWriterDB 执行时间写账号启动保护并返回原始连接（供既有 timetravel 用例的 bespoke 读写）：
// E2E_ALLOW_TIME_FIXTURES=true、E2E_ENV_DISPOSABLE=true、DSN loopback tcp、e2e_time_ 前缀、
// 默认库为 <svc>_db、parseTime=true、禁用 multiStatements、SHOW GRANTS 按库白名单。任一不满足返回错误（调用方 Fatal，不 Skip）。
func OpenTimeWriterDB(svc string) (*sql.DB, error) {
	if os.Getenv("E2E_ALLOW_TIME_FIXTURES") != "true" {
		return nil, fmt.Errorf("时间回拨需要 E2E_ALLOW_TIME_FIXTURES=true（不 Skip）")
	}
	if os.Getenv("E2E_ENV_DISPOSABLE") != "true" {
		return nil, fmt.Errorf("时间回拨直接改本轮行时间戳，只允许在可丢弃环境运行：须显式 E2E_ENV_DISPOSABLE=true（不 Skip）")
	}
	if _, ok := TimeFixtureTables[svc]; !ok {
		return nil, fmt.Errorf("服务 %s 无回拨授权表清单", svc)
	}
	key := TimeDSNKeys[svc]
	dsn := os.Getenv(key)
	if dsn == "" {
		return nil, fmt.Errorf("缺时间 fixture 写 DSN 环境键 %s（需 e2e_time_ 前缀、仅清单内各表 SELECT+UPDATE）", key)
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("时间写 DSN 解析失败")
	}
	host := cfg.Addr
	if h, _, err := net.SplitHostPort(cfg.Addr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if cfg.Net != "tcp" || (!strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback())) {
		return nil, fmt.Errorf("时间写 DSN 必须指向 loopback tcp")
	}
	if !strings.HasPrefix(cfg.User, timeWriterAccountPrefix) {
		return nil, fmt.Errorf("时间写账号必须以 %s 为前缀", timeWriterAccountPrefix)
	}
	if cfg.DBName != svc+"_db" {
		return nil, fmt.Errorf("时间写 DSN 的默认库须为 %s_db", svc)
	}
	if cfg.MultiStatements {
		return nil, fmt.Errorf("时间写 DSN 禁止 multiStatements=true（仅允许单条 UPDATE）")
	}
	// 回拨原值按 time.Time 读取并统一 UTC 落证据，须驱动解析时间；缺 parseTime 时 DATETIME 以字符串返回。
	if !cfg.ParseTime {
		return nil, fmt.Errorf("时间写 DSN 须含 parseTime=true（回拨原值按时间读取，UTC 落证据）")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开时间写连接失败: %w", err)
	}
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("时间写连接 Ping 失败")
	}
	grants, err := showGrantsOf(ctx, db)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("时间写账号 SHOW GRANTS 失败")
	}
	if err := CheckTimeWriterGrants(grants, svc); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func showGrantsOf(ctx context.Context, db *sql.DB) ([]string, error) {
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

// OpenTimeFixture 打开某服务库的守卫时间回拨句柄（启动保护同 OpenTimeWriterDB）。
func OpenTimeFixture(kit *Kit, svc string) (*TimeFixture, error) {
	db, err := OpenTimeWriterDB(svc)
	if err != nil {
		return nil, err
	}
	return &TimeFixture{kit: kit, svc: svc, db: sqlTimeDB{db: db}, closer: db, allowed: allowedColumnsFor(svc)}, nil
}

// Close 关闭时间写连接。
func (tf *TimeFixture) Close() error {
	if tf.closer != nil {
		return tf.closer.Close()
	}
	return nil
}

// Rollback 回拨本轮某行的一个时间戳列：先校验表/列在授权清单内、Kit RunID 与归属证据、主键谓词恰匹配 1 行、
// 目标行归属列等于本轮主体、原值非 NULL，再发参数化 UPDATE（影响行数须恰 1），最后落回拨证据。
// 校验阶段任何失败都不发 UPDATE；凡尝试过 UPDATE 必落证据（含 affected 与执行错误）。
func (tf *TimeFixture) Rollback(ctx context.Context, spec RollbackSpec) error {
	cols, ok := tf.allowed[spec.Table]
	if !ok {
		return fmt.Errorf("表 %s 不在 %s 回拨授权清单内", spec.Table, tf.svc)
	}
	if !cols[spec.Column] {
		return fmt.Errorf("列 %s.%s 不是登记的回拨时间戳列", spec.Table, spec.Column)
	}
	if spec.PKColumn == "" || spec.PKValue == "" {
		return fmt.Errorf("回拨须指定业务主键列与值")
	}
	if !identifierRe.MatchString(spec.PKColumn) {
		return fmt.Errorf("主键列名非法（须安全标识符，防 SQL 拼接注入）")
	}
	// 空 RunID 会让下方的 Contains 恒真，归属守卫形同虚设：显式拒绝。
	if tf.kit == nil || tf.kit.RunID == "" {
		return fmt.Errorf("Kit 未设 RunID，无法校验回拨归属（纪律 1）")
	}
	if !strings.Contains(strings.ToLower(spec.RunIDProof), strings.ToLower(tf.kit.RunID)) {
		return fmt.Errorf("回拨归属证据不含本轮 RunID，拒绝回拨非本轮行（纪律 1）")
	}
	if spec.OwnerColumn == "" || spec.OwnerValue == "" {
		return fmt.Errorf("回拨须指定目标行的归属列与本轮主体值（OwnerColumn/OwnerValue）")
	}
	if !identifierRe.MatchString(spec.OwnerColumn) {
		return fmt.Errorf("归属列名非法（须安全标识符，防 SQL 拼接注入）")
	}
	// 业务 ID 唯一性校验：UPDATE 前确认主键谓词恰匹配 1 行——拒 0（业务 ID 不存在）与 >1
	//（非唯一主键列会把回拨扩及他轮行，违纪律 1）。表/列/主键列均已白名单/标识符校验，可安全拼接；值参数化。
	countStr, _, err := tf.db.QueryString(ctx,
		fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s = ?", spec.Table, spec.PKColumn), spec.PKValue)
	if err != nil {
		return fmt.Errorf("回拨前唯一性校验失败: %w", err)
	}
	count, err := strconv.Atoi(strings.TrimSpace(countStr))
	if err != nil {
		return fmt.Errorf("回拨前唯一性计数非整数: %w", err)
	}
	if count != 1 {
		return fmt.Errorf("回拨主键谓词匹配行数=%d, want 恰 1（0=业务 ID 不存在；>1=非唯一主键，防改及他轮行）", count)
	}
	// 归属绑定：从目标行本身读回归属列，须等于本轮主体值——proof 串只证明「调用方手里有本轮证据」，
	// 这一步才证明「将被改的那一行属于本轮主体」。不回显读回值。
	owner, ownerValid, err := tf.db.QueryString(ctx,
		fmt.Sprintf("SELECT %s FROM %s WHERE %s = ?", spec.OwnerColumn, spec.Table, spec.PKColumn), spec.PKValue)
	if err != nil {
		return fmt.Errorf("回拨前读目标行归属列失败: %w", err)
	}
	if !ownerValid || owner != spec.OwnerValue {
		return fmt.Errorf("目标行 %s 与本轮主体不符，拒绝回拨非本轮行（纪律 1）", spec.OwnerColumn)
	}
	// 读原值（证据用）。NULL 不是「回拨」：把从未写过的时间戳凭空写成过去属造状态，拒绝。
	old, err := tf.db.QueryTime(ctx,
		fmt.Sprintf("SELECT %s FROM %s WHERE %s = ?", spec.Column, spec.Table, spec.PKColumn), spec.PKValue)
	if err != nil {
		return fmt.Errorf("回拨前读原值失败: %w", err)
	}
	if !old.Valid {
		return fmt.Errorf("目标列 %s.%s 原值为 NULL，不是回拨（禁止凭空造时间戳；纪律 1）", spec.Table, spec.Column)
	}
	newVal := spec.NewValue.UTC()
	stmt := fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s = ?", spec.Table, spec.Column, spec.PKColumn)
	affected, execErr := tf.db.ExecUpdate(ctx, stmt, newVal, spec.PKValue)
	// 凡尝试了 UPDATE 必落证据（含 affected 与执行错误），即使 affected!=1（并发竞态）或执行失败也不得零证据。
	// 时间一律 UTC RFC3339Nano（纪律 4），sql 字段为 MySQL 字面量渲染、仅作复核参考；实际执行为参数化语句。
	ev := map[string]any{
		"table":        spec.Table,
		"primary_key":  spec.PKValue,
		"owner_column": spec.OwnerColumn,
		"owner_value":  spec.OwnerValue,
		"old_value":    old.Time.UTC().Format(time.RFC3339Nano),
		"new_value":    newVal.Format(time.RFC3339Nano),
		"sql":          fmt.Sprintf("UPDATE %s SET %s='%s' WHERE %s='%s'", spec.Table, spec.Column, newVal.Format("2006-01-02 15:04:05.000"), spec.PKColumn, spec.PKValue),
		"run_id":       tf.kit.RunID,
		"executed_at":  time.Now().UTC().Format(time.RFC3339Nano),
		"affected":     affected,
	}
	if execErr != nil {
		ev["error"] = execErr.Error()
	}
	evErr := tf.kit.SaveState(StateCurrent, "time_fixture_rollback", spec.PKValue, ev)
	if execErr != nil {
		return fmt.Errorf("时间回拨执行失败: %w", execErr)
	}
	if evErr != nil {
		return evErr
	}
	if affected != 1 {
		return fmt.Errorf("时间回拨影响行数=%d, want 1（COUNT=1 后并发竞态）", affected)
	}
	return nil
}
