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

func openDeadlineTimeWriter(t *testing.T) *sql.DB {
	t.Helper()
	if os.Getenv("E2E_ALLOW_TIME_FIXTURES") != "true" {
		t.Fatalf("时间回拨需要 E2E_ALLOW_TIME_FIXTURES=true（不 Skip）")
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
	grants := 0
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			_ = db.Close()
			t.Fatalf("读取授权失败")
		}
		grants++
		u := strings.ToUpper(g)
		if strings.Contains(u, "WITH GRANT OPTION") {
			_ = db.Close()
			t.Fatalf("时间写账号不得含 GRANT OPTION")
		}
		if strings.HasPrefix(u, "GRANT USAGE ON *.*") {
			continue
		}
		if strings.Contains(u, "INSERT") || strings.Contains(u, "DELETE") || strings.Contains(u, "ALL PRIVILEGES") || !strings.Contains(u, "SELECT") || !strings.Contains(u, "UPDATE") || !strings.Contains(u, "SOURCING_REQUESTS") {
			_ = db.Close()
			t.Fatalf("时间写账号权限超出 sourcing_requests 的 SELECT+UPDATE")
		}
	}
	if err := rows.Err(); err != nil || grants == 0 {
		_ = db.Close()
		t.Fatalf("SHOW GRANTS 为空或读取失败")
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

func writeDeadline(t *testing.T, kit *testkit.Kit, db *sql.DB, sourcingID, orderID string, deadline time.Time, notifiedAt *time.Time) {
	t.Helper()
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
	pf, err := testkit.CreateProductFlow(ctx, kit, fx.Admin, mustFactoryTimetravel(t, kit.RunID), testkit.ProductSpec{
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

	origDeadline := sr.Deadline
	var origNotifiedAt *time.Time
	if err := writer.QueryRowContext(ctx, `SELECT quote_deadline_notified_at FROM sourcing_requests WHERE id = ? AND order_id = ?`, sr.ID, of.OrderID).Scan(&origNotifiedAt); err != nil {
		t.Fatalf("读取原提醒标记失败: %v", err)
	}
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

func mustFactoryTimetravel(t *testing.T, runID string) *testkit.Factory {
	t.Helper()
	f, err := testkit.NewFactory(runID)
	if err != nil {
		t.Fatalf("构造工厂: %v", err)
	}
	return f
}
