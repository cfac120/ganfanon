package timetravel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
	mysql "github.com/go-sql-driver/mysql"
)

// openDeadlineTimeWriter 打开时间 fixture 写连接并执行启动保护（总述 §5.4：不满足即失败，不 Skip）：
// E2E_ALLOW_TIME_FIXTURES 显式打开、数据环境显式确认可丢弃、写 DSN 指向 loopback 的 sourcing_db、
// 账号为 e2e_time_ 前缀，且 SHOW GRANTS 恰为两条白名单授权（*.* USAGE 与 sourcing_requests 的
// SELECT、UPDATE）。
func openDeadlineTimeWriter(t *testing.T) *sql.DB {
	t.Helper()
	if os.Getenv("E2E_ALLOW_TIME_FIXTURES") != "true" {
		t.Fatalf("时间回拨需要 E2E_ALLOW_TIME_FIXTURES=true（不 Skip）")
	}
	if os.Getenv("E2E_ENV_DISPOSABLE") != "true" {
		t.Fatalf("时间回拨直接改本轮行时间戳，只允许在可丢弃环境运行：须显式 E2E_ENV_DISPOSABLE=true（不 Skip）")
	}
	dsn := os.Getenv("E2E_TIME_DSN_SOURCING")
	if dsn == "" {
		t.Fatalf("缺时间 fixture 写 DSN 环境键 E2E_TIME_DSN_SOURCING（需 e2e_time_ 前缀、仅 sourcing_requests SELECT+UPDATE 权限）")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("时间写 DSN 解析失败")
	}
	host := cfg.Addr
	if h, _, err := net.SplitHostPort(cfg.Addr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if cfg.Net != "tcp" || (!strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback())) {
		t.Fatalf("时间写 DSN 必须指向 loopback tcp")
	}
	if !strings.HasPrefix(cfg.User, "e2e_time_") {
		t.Fatalf("时间写账号必须以 e2e_time_ 为前缀")
	}
	if cfg.DBName != "sourcing_db" {
		t.Fatalf("时间写 DSN 的默认库须为 sourcing_db（回拨语句使用不带库名的 sourcing_requests）")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("打开时间写连接失败: %v", err)
	}
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		t.Fatalf("时间写连接 Ping 失败")
	}
	rows, err := db.QueryContext(ctx, "SHOW GRANTS")
	if err != nil {
		_ = db.Close()
		t.Fatalf("SHOW GRANTS 失败")
	}
	defer func() { _ = rows.Close() }()
	var grants []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			_ = db.Close()
			t.Fatalf("读取授权失败")
		}
		grants = append(grants, g)
	}
	if err := rows.Err(); err != nil || len(grants) == 0 {
		_ = db.Close()
		t.Fatalf("SHOW GRANTS 为空或读取失败")
	}
	usage, table := 0, 0
	for i, g := range grants {
		switch testkit.ClassifyTimeWriterGrant(g, "sourcing_db", "sourcing_requests") {
		case testkit.TimeGrantUsage:
			usage++
		case testkit.TimeGrantTableWrite:
			table++
		default:
			_ = db.Close()
			// 不回显授权原文；白名单外的任何授权（含 GRANT OPTION、角色、库级/列级/其它表）一律拒绝。
			t.Fatalf("时间写账号第 %d/%d 条授权在白名单外：仅允许 *.* USAGE 与 sourcing_db.sourcing_requests 的 SELECT、UPDATE", i+1, len(grants))
		}
	}
	if usage != 1 || table != 1 {
		_ = db.Close()
		t.Fatalf("时间写账号授权条数 = %d, want 2（USAGE + sourcing_requests 的 SELECT、UPDATE）", len(grants))
	}
	return db
}

func formatSQLTime(t time.Time) string {
	return "'" + t.UTC().Format("2006-01-02 15:04:05.000") + "'"
}

func nullableTimeLiteral(t *time.Time) string {
	if t == nil {
		return "NULL"
	}
	return formatSQLTime(*t)
}

// utcTimePtr 把可空时间归一到 UTC（纪律 4：证据里的时间一律 UTC）。
func utcTimePtr(ts *time.Time) *time.Time {
	if ts == nil {
		return nil
	}
	u := ts.UTC()
	return &u
}

// readDeadline 经时间写连接读回寻源行 deadline / quote_deadline_notified_at 的当前值。
func readDeadline(t *testing.T, db *sql.DB, sourcingID, orderID string) (time.Time, *time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var deadline time.Time
	var notifiedAt *time.Time
	err := db.QueryRowContext(ctx,
		`SELECT deadline, quote_deadline_notified_at FROM sourcing_requests WHERE id = ? AND order_id = ?`,
		sourcingID, orderID).Scan(&deadline, &notifiedAt)
	if err != nil {
		t.Fatalf("读取回拨前原值失败: %v", err)
	}
	return deadline.UTC(), utcTimePtr(notifiedAt)
}

// writeDeadline 回拨寻源行的截止与已提醒标记。纪律 1：UPDATE 前先读当前值，证据同时落
// 表名·主键·原值·新值·SQL·RunID·执行时间；恢复同样经本函数，两次变更各留一条证据。
func writeDeadline(t *testing.T, kit *testkit.Kit, db *sql.DB, sourcingID, orderID string, deadline time.Time, notifiedAt *time.Time) {
	t.Helper()
	oldDeadline, oldNotifiedAt := readDeadline(t, db, sourcingID, orderID)
	sqlText := fmt.Sprintf("UPDATE sourcing_requests SET deadline=%s, quote_deadline_notified_at=%s WHERE id='%s' AND order_id='%s'",
		formatSQLTime(deadline), nullableTimeLiteral(notifiedAt), sourcingID, orderID)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := db.ExecContext(ctx, "UPDATE sourcing_requests SET deadline = ?, quote_deadline_notified_at = ? WHERE id = ? AND order_id = ?",
		deadline, notifiedAt, sourcingID, orderID)
	if err != nil {
		t.Fatalf("时间回拨执行失败: %v", err)
	}
	affected, err := res.RowsAffected()
	if err != nil || affected != 1 {
		t.Fatalf("时间回拨影响行数=%d err=%v, want 1", affected, err)
	}
	if err := kit.SaveState(testkit.StateCurrent, "time_fixture_rollback", sourcingID, map[string]any{
		"table": "sourcing_requests", "primary_key": sourcingID, "order_id": orderID,
		"old_deadline": oldDeadline, "old_quote_deadline_notified_at": oldNotifiedAt,
		"new_deadline": deadline.UTC(), "new_quote_deadline_notified_at": utcTimePtr(notifiedAt),
		"run_id": kit.RunID, "sql": sqlText, "executed_at": time.Now().UTC(),
	}); err != nil {
		t.Fatalf("写时间回拨证据失败: %v", err)
	}
}

func TestTimetravel_SourcingReminder8(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	writer := openDeadlineTimeWriter(t)
	defer func() { _ = writer.Close() }()

	obs, err := testkit.OpenObservers(kit)
	if err != nil {
		t.Fatalf("打开只读观察者: %v", err)
	}
	defer obs.Close()
	if err := obs.CheckReadOnly(ctx); err != nil {
		t.Fatalf("只读账号权限自检: %v", err)
	}
	fx, err := testkit.BuildIdentityFixture(kit)
	if err != nil {
		t.Fatalf("构建身份 fixture: %v", err)
	}
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierE, fx.SupplierF} {
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, obs, sup.UserID, fx.SupplierTags[sup.UserID], testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("供应商副本同步: %v", err)
		}
	}
	region, quality, err := obs.ProductCoefficients(ctx)
	if err != nil {
		t.Fatalf("读系数种子: %v", err)
	}
	pf, err := testkit.CreateProductFlow(ctx, kit, fx.Admin, mustFactoryTimetravel(t, kit), testkit.ProductSpec{
		Category: "bone-china", Pattern: "tt8-" + kit.RunID,
		Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "100.00", Moq: 1}},
	})
	if err != nil {
		t.Fatalf("创建产品: %v", err)
	}
	if err := testkit.SetProductStatus(ctx, kit, fx.Admin, pf.ProductID, "on_sale"); err != nil {
		t.Fatalf("上架产品: %v", err)
	}
	cust := fx.CustomerA
	price, err := testkit.RoundPrice2(pf.Skus[0].BasePrice, region[cust.RegionID], quality[1])
	if err != nil {
		t.Fatalf("计算 snapshot_price: %v", err)
	}
	items := []testkit.OrderItemInput{{SkuID: pf.Skus[0].SKUID, Qty: 1, SnapshotPrice: price}}
	f, err := testkit.NewFactory(kit.RunID)
	if err != nil {
		t.Fatalf("构造工厂: %v", err)
	}
	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "timetravel reminder "+kit.RunID, f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	signResp, err := of.SignContract(ctx, cust.CertID, cv.DocumentHash)
	if err != nil {
		t.Fatalf("签章: %v", err)
	}
	testkit.ExpectStatus(t, signResp, http.StatusOK)
	if _, err := of.PayDepositUntilSuccess(ctx, 20); err != nil {
		t.Fatalf("定金: %v", err)
	}
	if _, err := testkit.WaitOrderStatus(ctx, kit, obs, of.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("订单未到 SOURCING: %v", err)
	}
	var sr *testkit.SourcingRequestRow
	if err := kit.Eventually(ctx, "本轮寻源单生成", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		row, found, err := obs.SourcingByOrderID(ctx, of.OrderID)
		if found {
			sr = row
		}
		return found, "", err
	}); err != nil || sr == nil {
		t.Fatalf("本轮寻源行未生成: %v", err)
	}
	email, err := obs.UserEmailByID(ctx, cust.UserID)
	if err != nil || !strings.Contains(strings.ToLower(email), strings.ToLower(kit.RunID)) || sr.OrderID != of.OrderID {
		t.Fatalf("回拨前本轮归属校验失败: order_id=%s email_match=%v", sr.OrderID, strings.Contains(strings.ToLower(email), strings.ToLower(kit.RunID)))
	}
	if !strings.Contains(email, "@") {
		t.Fatalf("回拨前用户邮箱状态异常")
	}
	supWS, err := fx.SupplierD.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("供应商 D WS: %v", err)
	}

	// 回拨前经时间写连接读回原值供恢复；writeDeadline 每次都会在 UPDATE 前再读一次并落原值/新值证据。
	origDeadline, origNotifiedAt := readDeadline(t, writer, sr.ID, of.OrderID)
	reminderDeadline := time.Now().UTC().Add(time.Hour).Truncate(time.Millisecond)
	writeDeadline(t, kit, writer, sr.ID, of.OrderID, reminderDeadline, origNotifiedAt)
	defer func() {
		writeDeadline(t, kit, writer, sr.ID, of.OrderID, origDeadline, origNotifiedAt)
	}()

	if _, err := testkit.WaitInbox(ctx, kit, fx.SupplierD, "#8", sr.ID, 1, testkit.LeaderCronBudget); err != nil {
		t.Fatalf("#8 inbox 未在 leader/cron 预算内到达: %v", err)
	}
	readCtx, cancel := context.WithTimeout(ctx, testkit.LeaderCronBudget)
	defer cancel()
	var notifPayload map[string]any
	var unread testkit.UnreadCountFrame
	gotNotif, gotUnread, sawCatchup := false, false, false
	for !gotNotif || !gotUnread {
		frame, err := supWS.ReadFrame(readCtx)
		if err != nil {
			t.Fatalf("读取 #8 帧失败: %v", err)
		}
		switch frame.Type {
		case testkit.FrameNotification:
			var nf testkit.NotificationFrame
			if err := frame.DecodeAs(testkit.FrameNotification, &nf); err != nil {
				t.Fatalf("解析 notification: %v", err)
			}
			if nf.Type == "#8" && nf.RefID != nil && *nf.RefID == sr.ID {
				m := map[string]any{}
				if err := json.Unmarshal(frame.Payload, &m); err != nil {
					t.Fatalf("notification payload 非 JSON 对象: %v", err)
				}
				notifPayload = m
				gotNotif = true
			}
		case testkit.FrameUnreadCount:
			if err := frame.DecodeAs(testkit.FrameUnreadCount, &unread); err != nil {
				t.Fatalf("解析 unread_count: %v", err)
			}
			um := map[string]any{}
			if err := json.Unmarshal(frame.Payload, &um); err != nil {
				t.Fatalf("unread_count payload 非 JSON 对象: %v", err)
			}
			if _, ok := um["seq"]; ok {
				t.Fatalf("unread_count payload 不应含 seq")
			}
			gotUnread = true
		case testkit.FrameCatchupMessages:
			sawCatchup = true
		}
	}
	if notifPayload["ref_type"] != "sourcing" || notifPayload["ref_id"] != sr.ID {
		t.Fatalf("#8 ref_type/ref_id 不符")
	}
	if _, ok := notifPayload["seq"]; ok {
		t.Fatalf("notification payload 不应含 seq")
	}
	if sawCatchup {
		t.Fatalf("notification/unread_count 后不应触发 catchup_messages")
	}
	restUnread, err := testkit.NotificationUnreadCount(ctx, fx.SupplierD)
	if err != nil || restUnread != unread.UnreadCount {
		t.Fatalf("unread_count 帧与 REST 不一致: frame=%d rest=%d err=%v", unread.UnreadCount, restUnread, err)
	}
}

func mustFactoryTimetravel(t *testing.T, kit *testkit.Kit) *testkit.Factory {
	t.Helper()
	f, err := testkit.NewFactoryForKit(kit)
	if err != nil {
		t.Fatalf("构造工厂: %v", err)
	}
	return f
}
