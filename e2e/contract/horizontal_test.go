package contract

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 §8.4 横向规则覆盖（coverage.Bind 绑不到的跨端点规则）。
// 每行有用例 ID、证据来源与结论；PR 线不可达的行标 BLOCKED 并写明依赖与落位 profile。

// TestContract_HorizontalNotifications C.1 通知矩阵：PR 线 9 条（#1/#4/#6/#7/#26/#30/#31/#32/#33）
// 逐条真实触发 + recipient/type/ref_id 断言 + 通道分层（WS / inbox / 邮件）与「仅 inbox 不推 WS」负向。
func TestContract_HorizontalNotifications(t *testing.T) {
	s := setupContract(t)
	s.ensureSourcing(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	sid := s.res.sourcingID
	oid := s.res.sourcingOf.OrderID

	// #4 定金支付成功 → 绑定销售仅 inbox；#6 合同签章 → 绑定销售仅 inbox。
	t.Run("n4_n6_inbox_only", func(t *testing.T) {
		for _, typ := range []string{"#4", "#6"} {
			if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, typ, oid, 1, testkit.AsyncConvergeBudget); err != nil {
				t.Fatalf("%s 未到绑定销售 inbox: %v", typ, err)
			}
		}
	})

	// #7 匹配后发布采购需求 → 受邀供应商 inbox + 邮件。
	t.Run("n7_inbox_and_email", func(t *testing.T) {
		// 配置事实（N14）：#7 路由只含 inbox+email，无 chanWS——邮件条目不推 notification 帧。
		assertNotifyRouteNoWS(t, kit, "EventSourcingPublished")
		var lastItems []testkit.InboxItem
		for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC} {
			items, err := testkit.WaitInbox(ctx, kit, sup, "#7", sid, 1, testkit.AsyncConvergeBudget)
			if err != nil {
				t.Fatalf("#7 未到受邀供应商 inbox: %v", err)
			}
			lastItems = items
			// 邮件通道经 ES notify_deliver 审计核对（Mailpit 容量例外见 02 §7.6 追记）。
			if _, err := kit.WaitAuditLog(ctx, "#7 邮件通道", sup.UserID, map[string]string{
				"service": "notify-svc", "action": "notify_deliver", "result": "success",
				"type.keyword": "#7", "channel.keyword": "email", "target_user_id.keyword": sup.UserID,
			}, time.Now().Add(-10*time.Minute), 1, testkit.AsyncConvergeBudget); err != nil {
				t.Fatalf("#7 邮件通道审计未命中: %v", err)
			}
		}
		// 运行时负向：连接仍在服务时不得推送 notification 帧（#7 触发点在 setup 阶段，
		// 连接只能建在投递后——配置事实已证明该路由不含 chanWS，此处再证连接侧无迟到帧）。
		ws, err := fx.SupplierA.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("供应商 WS: %v", err)
		}
		defer func() { _ = ws.Close() }()
		assertNoNotificationFrame(t, ctx, ws, lastItems, "#7")
	})

	// #26 发券 → 获券客户 inbox + 邮件（Mailpit 核对收件人/主题/与 inbox 一致的正文）。
	t.Run("n26_inbox_and_email", func(t *testing.T) {
		assertNotifyRouteNoWS(t, kit, "EventCouponIssued")
		custWS, err := fx.CustomerA.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("客户 WS: %v", err)
		}
		defer func() { _ = custWS.Close() }()
		mail := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
		baseline, err := mail.SnapshotMessageIDs(ctx)
		if err != nil {
			t.Fatalf("Mailpit 基线快照: %v", err)
		}
		tpl := s.createCouponTemplate(t, "ct-n26-"+s.f.ClientMsgID())
		cid := s.issueCoupon(t, tpl, fx.CustomerA.UserID)
		items, err := testkit.WaitInbox(ctx, kit, fx.CustomerA, "#26", cid, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("#26 未到获券客户 inbox: %v", err)
		}
		s.expectNotificationEmail(t, baseline, fx.CustomerA, items[0])
		assertNoNotificationFrame(t, ctx, custWS, items, "#26")
	})

	// #31 供应商自助注册 → 事件发生时全部 active admin/SA 仅 inbox；#32 → 供应商本人。
	t.Run("n31_n32_inbox_only", func(t *testing.T) {
		supID := fx.SupplierA.UserID
		// 夹具注册 SupplierA 时的事件：#31 接收方 = 当时已存在的 active admin/SA
		// （dispEmployee 在 buildResources 才创建，晚于该事件，不在此列）。
		for _, recipient := range []*testkit.Actor{fx.Bootstrap, fx.SeniorAdmin, fx.DestructiveSA, fx.Admin} {
			if _, err := testkit.WaitInbox(ctx, kit, recipient, "#31", supID, 1, testkit.AsyncConvergeBudget); err != nil {
				t.Fatalf("#31 未到 %s inbox: %v", recipient.Role, err)
			}
		}
		// 新触发一次供应商自助注册：此时本轮一次性 active admin dispEmployee 已存在，
		// 接收方须为全部 active admin / senior_admin（含 dispEmployee），均仅 inbox。
		pending := s.registerPendingSupplier(t)
		for _, recipient := range []*testkit.Actor{fx.Bootstrap, fx.SeniorAdmin, fx.DestructiveSA, fx.Admin, s.res.dispEmployee} {
			if _, err := testkit.WaitInbox(ctx, kit, recipient, "#31", pending.userID, 1, testkit.AsyncConvergeBudget); err != nil {
				t.Fatalf("#31 未到 %s inbox: %v", recipient.Role, err)
			}
		}
		// 负向：非 admin/SA 角色（sales）不得收到 #31（本轮新注册事件）。
		salesItems, err := listAllNotifications(ctx, fx.SalesA, "#31")
		if err != nil {
			t.Fatalf("查 sales #31: %v", err)
		}
		for _, item := range salesItems {
			if item.RefID != nil && *item.RefID == pending.userID {
				t.Fatal("#31 不得投递给非 admin/SA 角色")
			}
		}
		if _, err := testkit.WaitInbox(ctx, kit, fx.SupplierA, "#32", supID, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("#32 未到供应商本人 inbox: %v", err)
		}
	})

	// #1 客户发消息 → 会话对方 chat_message 帧且不进 inbox。
	t.Run("n1_chat_message_no_inbox", func(t *testing.T) {
		salesWS, err := fx.SalesA.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("销售 WS: %v", err)
		}
		defer func() { _ = salesWS.Close() }()
		custWS, err := fx.CustomerA.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("客户 WS: %v", err)
		}
		defer func() { _ = custWS.Close() }()
		msgID := s.f.ClientMsgID()
		text := "horizontal n1 " + kit.RunID
		if err := custWS.Send(ctx, "send_message", map[string]any{
			"client_msg_id": msgID, "kind": "text", "payload": text,
		}); err != nil {
			t.Fatalf("发消息: %v", err)
		}
		var chat testkit.ChatMessageFrame
		if err := salesWS.ReadType(ctx, "chat_message", &chat); err != nil {
			t.Fatalf("销售侧 chat_message: %v", err)
		}
		if chat.ClientMsgID != msgID {
			t.Fatalf("chat_message client_msg_id 不符: %+v", chat)
		}
		// 会话消息不进 inbox（N26）：有界负向观察窗内轮询，不以单次首页扫描代替。
		assertNoInboxType(t, ctx, fx.SalesA, "#1", 3*time.Second)
	})

	// #30 订单取消（单一投递）+ #33 寻源取消（OPEN 段全部已报价供应商，inbox + notification 帧）。
	t.Run("n30_n33_cancel", func(t *testing.T) {
		assertNotifyRouteNoWS(t, kit, "EventOrderCancelledNotified")
		quoted := []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC}
		supWS := map[string]*testkit.WSClient{}
		for _, sup := range quoted {
			ws, err := sup.DialWS(t, ctx, kit.Cfg.WSURL, true)
			if err != nil {
				t.Fatalf("供应商 %s WS: %v", sup.UserID, err)
			}
			defer func() { _ = ws.Close() }()
			supWS[sup.UserID] = ws
		}
		// #30 的接收者（客户 + 绑定销售）建连在取消前：事件触发后做「不推 notification 帧」负向。
		custWS, err := fx.CustomerA.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("客户 WS: %v", err)
		}
		defer func() { _ = custWS.Close() }()
		salesWS, err := fx.SalesA.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("销售 WS: %v", err)
		}
		defer func() { _ = salesWS.Close() }()
		mail := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
		baseline, err := mail.SnapshotMessageIDs(ctx)
		if err != nil {
			t.Fatalf("Mailpit 基线快照: %v", err)
		}

		resp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+oid+"/cancel", nil, oid)
		testkit.ExpectStatus(t, resp, http.StatusOK)

		// #30 → 客户 + 绑定销售（supplier_id 为空，不含供应商）；每个接收者精确一条。
		for _, a := range []struct {
			actor *testkit.Actor
			ws    *testkit.WSClient
		}{{fx.CustomerA, custWS}, {fx.SalesA, salesWS}} {
			items, err := waitInboxExact(ctx, kit, a.actor, "#30", oid, 1, testkit.AsyncConvergeBudget)
			if err != nil {
				t.Fatalf("#30 未精确投递一条到 %s inbox: %v", a.actor.Role, err)
			}
			s.expectNotificationEmail(t, baseline, a.actor, items[0])
			assertNoNotificationFrame(t, ctx, a.ws, items, "#30")
		}
		// #33 → 全部已报价供应商各一条 inbox + notification 帧。
		for _, sup := range quoted {
			if _, err := waitInboxExact(ctx, kit, sup, "#33", sid, 1, testkit.AsyncConvergeBudget); err != nil {
				t.Fatalf("#33 未精确投递一条到已报价供应商 %s: %v", sup.UserID, err)
			}
			var nf testkit.NotificationFrame
			if err := supWS[sup.UserID].ReadType(ctx, "notification", &nf); err != nil {
				t.Fatalf("#33 notification 帧（供应商 %s）: %v", sup.UserID, err)
			}
			if nf.Type != "#33" || nf.RefID == nil || *nf.RefID != sid {
				t.Fatalf("#33 帧字段不符: type=%q ref_match=%t", nf.Type, nf.RefID != nil && *nf.RefID == sid)
			}
		}
		// 受邀未报价者 D 与绑定销售均不得收 #33；A/B/C 的 inbox+帧已提供正向前提。
		for _, a := range []*testkit.Actor{fx.SupplierD, fx.SalesA} {
			items, err := listAllNotifications(ctx, a, "#33")
			if err != nil {
				t.Fatalf("查 %s 的 #33: %v", a.Role, err)
			}
			for _, item := range items {
				if item.RefID != nil && *item.RefID == sid {
					t.Fatalf("#33 不得投递给 %s", a.Role)
				}
			}
		}
	})

	// 负向：#33 只推给已报价供应商——受邀未报价的 D 在同一事件中不得收到 notification 帧。
	// 正向标记 = A 的连接确已收到本事件的 #33 帧；D 的连接以「被拒 send_message 回 error 帧」证明仍在
	// 被服务端处理；再做一次有界负向等待（期间读到的任何帧进缓冲）——不是「连接死了所以没帧」的假负向。
	t.Run("sourcing_cancel_no_frame_for_unquoted_supplier", func(t *testing.T) {
		s.ensureSourcing2(t)
		oid2 := s.res.sourcingOf2.OrderID
		sid2 := s.res.sourcingID2
		wsA, err := fx.SupplierA.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("已报价供应商 WS: %v", err)
		}
		defer func() { _ = wsA.Close() }()
		wsD, err := fx.SupplierD.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("未报价供应商 WS: %v", err)
		}
		defer func() { _ = wsD.Close() }()
		resp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+oid2+"/cancel", nil, oid2)
		testkit.ExpectStatus(t, resp, http.StatusOK)

		var marker testkit.NotificationFrame
		if err := wsA.ReadType(ctx, "notification", &marker); err != nil {
			t.Fatalf("正向标记 #33 帧未到达已报价供应商 A（负向断言无意义）: %v", err)
		}
		if marker.Type != "#33" || marker.RefID == nil || *marker.RefID != sid2 {
			t.Fatalf("正向标记帧不符: type=%q ref_match=%t", marker.Type, marker.RefID != nil && *marker.RefID == sid2)
		}
		if err := wsD.Send(ctx, "send_message", map[string]any{
			"conversation_id": "00000000-0000-4000-8000-000000000000",
			"client_msg_id":   "liveness-n33-" + strconv.FormatInt(time.Now().UnixNano(), 36),
			"kind":            "text", "payload": "liveness probe",
		}); err != nil {
			t.Fatalf("D 活标记 send_message: %v", err)
		}
		var ef testkit.ErrorFrame
		if err := wsD.ReadType(ctx, "error", &ef); err != nil {
			t.Fatalf("D 活标记 error 帧未到达（连接不活，负向断言无意义）: %v", err)
		}
		negCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		var leaked testkit.NotificationFrame
		if err := wsD.ReadType(negCtx, "notification", &leaked); err == nil {
			t.Fatalf("受邀未报价供应商不应收到 #33 帧: type=%q", leaked.Type)
		} else if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("D 负向等待异常结束: %v", err)
		}
		cancel()
		for _, ft := range wsD.BufferedTypes() {
			if ft == "notification" {
				t.Fatal("D 连接在活标记与负向等待期间缓冲了 notification 帧")
			}
		}
		// inbox 侧同样不得有本事件的 #33。
		items, err := listAllNotifications(ctx, fx.SupplierD, "#33")
		if err != nil {
			t.Fatalf("查 D 的 #33: %v", err)
		}
		for _, item := range items {
			if item.RefID != nil && *item.RefID == sid2 {
				t.Fatal("#33 不得投递给受邀未报价供应商 D 的 inbox")
			}
		}
	})

	// 仅 inbox 不推 WS 的负向（PR 线可达的 #4/#6/#31/#32），各带连接活标记。
	t.Run("inbox_only_no_frame_per_type", func(t *testing.T) {
		// #4/#6：销售连接。有界负向读超时会使 gorilla 连接不可再用，故每种类型各用一条
		// 在事件触发前建好的连接（一次 assertNoNotificationFrame 只用一条连接）。
		wsByType := map[string]*testkit.WSClient{}
		for _, typ := range []string{"#4", "#6"} {
			ws, err := fx.SalesA.DialWS(t, ctx, kit.Cfg.WSURL, true)
			if err != nil {
				t.Fatalf("销售 WS(%s): %v", typ, err)
			}
			wsByType[typ] = ws
		}
		t.Cleanup(func() {
			for _, ws := range wsByType {
				_ = ws.Close()
			}
		})
		// 新建一张订单并签章+定金，触发两条仅 inbox 通知。
		of := s.newOrder(t, fx.CustomerA, s.res.product)
		cv, err := of.GetContract(ctx)
		if err != nil {
			t.Fatalf("取合同: %v", err)
		}
		signResp, err := of.SignContract(ctx, fx.CustomerA.CertID, cv.DocumentHash)
		if err != nil {
			t.Fatalf("签章: %v", err)
		}
		testkit.ExpectStatus(t, signResp, http.StatusOK)
		if _, err := of.PayDepositUntilSuccess(ctx, 20); err != nil {
			t.Fatalf("定金: %v", err)
		}
		for _, typ := range []string{"#4", "#6"} {
			items, err := testkit.WaitInbox(ctx, kit, fx.SalesA, typ, of.OrderID, 1, testkit.AsyncConvergeBudget)
			if err != nil {
				t.Fatalf("%s 未到销售 inbox: %v", typ, err)
			}
			assertNoNotificationFrame(t, ctx, wsByType[typ], items, typ)
		}

		// #31：供应商自助注册 → 全部 active admin/SA 仅 inbox。用 SA 连接。
		saWS, err := fx.SeniorAdmin.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("SA WS: %v", err)
		}
		defer func() { _ = saWS.Close() }()
		pending := s.registerPendingSupplier(t)
		items31, err := testkit.WaitInbox(ctx, kit, fx.SeniorAdmin, "#31", pending.userID, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("#31 未到 SA inbox: %v", err)
		}
		assertNoNotificationFrame(t, ctx, saWS, items31, "#31")

		// #32：approve 后先建连，再 disable→enable 触发第二条 #32。
		// 在线连接不因 disable 被 notify 主动关闭；enable 时若错误推帧，该连接能够实际收到。
		approveResp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/suppliers/"+pending.userID+"/approve", nil, pending.userID)
		testkit.ExpectStatus(t, approveResp, http.StatusNoContent)
		loginResp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
			map[string]string{"email": pending.email, "password": pending.password}, "")
		testkit.ExpectStatus(t, loginResp, http.StatusOK)
		access, _, err := testkit.DecodeTokens(loginResp)
		if err != nil {
			t.Fatalf("解码 token: %v", err)
		}
		supActor := testkit.NewActorStub(kit, pending.userID, pending.email, roleSupplier)
		if err := supActor.SetAccessToken(access); err != nil {
			t.Fatalf("装配 token: %v", err)
		}
		newSupWS, err := supActor.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("新供应商 WS: %v", err)
		}
		defer func() { _ = newSupWS.Close() }()
		for _, status := range []string{"disabled", "active"} {
			resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/suppliers/"+pending.userID+"/status",
				map[string]string{"status": status}, pending.userID)
			testkit.ExpectStatus(t, resp, http.StatusNoContent)
			testkit.ExpectNoBody(t, resp)
		}
		ready := false
		for attempt := 0; attempt < 4 && !ready; attempt++ {
			// R7：RevokeAll 与新 token iat 均为秒粒度，含同秒的 fail-closed 会拒同秒重登。
			testkit.WaitNextSecond()
			loginResp = s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
				map[string]string{"email": pending.email, "password": pending.password}, "")
			if loginResp.Status == http.StatusUnauthorized {
				continue
			}
			testkit.ExpectStatus(t, loginResp, http.StatusOK)
			access, _, err = testkit.DecodeTokens(loginResp)
			if err != nil {
				t.Fatalf("解码启用后 token: %v", err)
			}
			if err := supActor.SetAccessToken(access); err != nil {
				t.Fatalf("装配启用后 token: %v", err)
			}
			meResp, err := supActor.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me"})
			if err != nil {
				t.Fatalf("启用后 users/me: %v", err)
			}
			if meResp.Status == http.StatusOK {
				ready = true
			} else if meResp.Status != http.StatusUnauthorized {
				testkit.ExpectStatus(t, meResp, http.StatusOK)
			}
		}
		if !ready {
			t.Fatal("启用后跨秒重登持续失败")
		}
		items32, err := testkit.WaitInbox(ctx, kit, supActor, "#32", pending.userID, 2, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("#32（approve+enable）未到供应商本人 inbox: %v", err)
		}
		assertNoNotificationFrame(t, ctx, newSupWS, items32, "#32")
	})

	// 封闭集：本轮观察到的通知 type 全部落在 19 条登记集合内。
	t.Run("notification_type_closed_set", func(t *testing.T) {
		registered := map[string]bool{
			"#1": true, "#4": true, "#6": true, "#7": true, "#8": true, "#10": true, "#11": true,
			"#12": true, "#13": true, "#16": true, "#17": true, "#19": true, "#22": true,
			"#25": true, "#26": true, "#30": true, "#31": true, "#32": true, "#33": true,
		}
		check := func(actor *testkit.Actor, items []testkit.InboxItem) {
			for _, it := range items {
				if !registered[it.Type] {
					t.Fatalf("出现未登记通知类型 %q（封闭集，身份 %s）", it.Type, actor.Role)
				}
			}
		}
		// 本轮身份全量翻页（本轮新建身份的历史容量可控），跨轮共享的 Bootstrap 取最新首页 100 条。
		roundActors := []*testkit.Actor{
			fx.SeniorAdmin, fx.DestructiveSA, fx.Admin, fx.SalesA, fx.SalesB, fx.Inspector,
			fx.CustomerA, fx.CustomerB, fx.CustomerC, fx.CustomerD,
			fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierE, fx.SupplierF,
			s.res.dispCustomer, s.res.dispCustomer2, s.res.dispEmployee, s.res.dispSupplier,
		}
		for _, a := range roundActors {
			items, err := listAllNotifications(ctx, a, "")
			if err != nil {
				t.Fatalf("查 %s inbox: %v", a.Role, err)
			}
			check(a, items)
		}
		bootItems, _, err := testkit.ListNotifications(ctx, fx.Bootstrap, "", "", 100)
		if err != nil {
			t.Fatalf("查 bootstrap inbox: %v", err)
		}
		check(fx.Bootstrap, bootItems)
	})

	// ./timetravel 9 条与 ./disruptive #25：PR 线不可达，逐条 BLOCKED。
	t.Run("other_profile_blocked", func(t *testing.T) {
		tt := []string{"#8", "#10", "#11", "#12", "#13", "#16", "#17", "#19", "#22"}
		for _, n := range tt {
			if err := kit.BindBlocked("E2E-CT-H-N"+strings.TrimPrefix(n, "#"), http.MethodGet, "/api/v1/notifications",
				"./timetravel", "通知 "+n+" 须寻源截止后链路（阶段 12 回拨 deadline）"); err != nil {
				t.Fatalf("BindBlocked: %v", err)
			}
		}
		if err := kit.BindBlocked("E2E-CT-H-N25", http.MethodGet, "/api/v1/notifications", "./disruptive",
			"通知 #25 须 PR10 每日快速路径（上海时间 ≥00:30 重启 product-svc，阶段 12）"); err != nil {
			t.Fatalf("BindBlocked: %v", err)
		}
		// #33 的 SUPPLIER_SELECTED 段（中标方 + 释放原供应商、保留 supplier_id，S17）须截止后取消。
		if err := kit.BindBlocked("E2E-CT-H-N33-SELECTED", http.MethodGet, "/api/v1/notifications",
			"./timetravel", "通知 #33 的 SUPPLIER_SELECTED 段（中标方 + 释放供应商、保留 supplier_id，S17）须寻源截止后选定再取消（阶段 12）"); err != nil {
			t.Fatalf("BindBlocked: %v", err)
		}
	})
}

// TestContract_HorizontalKafkaTopology C.2：5 topic × 消费组。正向走真实事件链路；
// 「notify-svc 不订阅 payment-events」取配置事实为证（不以「支付后无通知」证伪）。
func TestContract_HorizontalKafkaTopology(t *testing.T) {
	s := setupContract(t)
	s.ensureSourcing(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx

	t.Run("real_event_chains", func(t *testing.T) {
		// order-events → notify（#4/#6）与 sourcing（order.confirmed → 寻源单）。
		if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#4", s.res.sourcingOf.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("order-events → notify: %v", err)
		}
		// order-events → sourcing：寻源单由本轮订单生成（按订单反查，不只看 sourcingID 非空）。
		srcRow, found, err := s.obs.SourcingByOrderID(ctx, s.res.sourcingOf.OrderID)
		if err != nil {
			t.Fatalf("order-events → sourcing 反查寻源单: %v", err)
		}
		if !found {
			t.Fatal("order-events → sourcing 未生成寻源单")
		}
		if srcRow.ID != s.res.sourcingID || srcRow.OrderID != s.res.sourcingOf.OrderID {
			t.Fatalf("寻源单与订单关联不符: sourcing=%s order=%s", srcRow.ID, srcRow.OrderID)
		}
		// user-events → sourcing（供应商副本）：等待副本落库且标签一致（行不存在不算同步成功）。
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, s.obs, fx.SupplierA.UserID,
			fx.SupplierTags[fx.SupplierA.UserID], testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("user-events → sourcing 副本: %v", err)
		}
		if _, err := testkit.WaitInbox(ctx, kit, fx.SupplierA, "#32", fx.SupplierA.UserID, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("user-events → notify: %v", err)
		}
		// payment-events → 仅 order（定金成功后订单推进 CONFIRMED/SOURCING）。
		row, found, err := s.obs.OrderByID(ctx, s.res.sourcingOf.OrderID)
		if err != nil || !found {
			t.Fatalf("读订单行: %v found=%v", err, found)
		}
		if row.Status != "SOURCING" && row.Status != "CONFIRMED" {
			t.Fatalf("payment-events → order 推进不符: %s", row.Status)
		}
		// coupon-events → 仅 notify（#26）。
		if _, err := testkit.WaitInbox(ctx, kit, fx.CustomerA, "#26", s.res.couponID, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("coupon-events → notify: %v", err)
		}
		// sourcing-events：order.cancelled → sourcing.cancelled → #33，走真实取消链路。
		resp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+s.res.sourcingOf.OrderID+"/cancel", nil,
			s.res.sourcingOf.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if _, err := waitInboxExact(ctx, kit, fx.SupplierA, "#33", s.res.sourcingID, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("sourcing-events → order/notify: %v", err)
		}
	})

	t.Run("product_behavior_coupon_blocked", func(t *testing.T) {
		if err := kit.BindBlocked("E2E-CT-H-KAFKA-PRODUCT-COUPON", http.MethodPost, "/api/v1/admin/coupons/issue",
			"./timetravel", "order-events → product 行为发券须订单 COMPLETED 后触发 order_completed，并核对本轮券实例与 #26（阶段 12）"); err != nil {
			t.Fatalf("登记 product 行为发券 BLOCKED: %v", err)
		}
	})

	t.Run("sourcing_events_notify_review_bid_blocked", func(t *testing.T) {
		if err := kit.BindBlocked("E2E-CT-H-KAFKA-SOURCING-NOTIFY", http.MethodGet, "/api/v1/notifications",
			"./timetravel", "sourcing-events → notify 评审/报价（#10 截止未中标集合 / #22 角色通知）须寻源截止后链路（阶段 12）"); err != nil {
			t.Fatalf("登记 sourcing-events → notify BLOCKED: %v", err)
		}
	})

	t.Run("notify_does_not_subscribe_payment_events", func(t *testing.T) {
		// 订阅关系取配置事实为证：notify-svc 只绑定 order/sourcing/user/coupon 四个 topic、
		// 只声明五个消费组；不读 KAFKA_TOPIC_PAYMENT。ca-svc/gateway 不接 Kafka。
		root := s.kit.Cfg.RepoRoot
		cfgPath := filepath.Join(root, "services", "notify-svc", "cmd", "config.go")
		cfgSrc, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("读 notify-svc 配置事实: %v", err)
		}
		// 只认 env 键映射表里的**带引号键名**：文件注释里出现「不读 KAFKA_TOPIC_PAYMENT」是说明性文字，
		// 不是绑定事实，裸子串匹配会误判。
		if strings.Contains(string(cfgSrc), `"KAFKA_TOPIC_PAYMENT"`) {
			t.Fatal("notify-svc 不得绑定 payment-events（配置事实）")
		}
		for _, key := range []string{"KAFKA_TOPIC_ORDER", "KAFKA_TOPIC_SOURCING", "KAFKA_TOPIC_USER", "KAFKA_TOPIC_COUPON"} {
			if !strings.Contains(string(cfgSrc), key) {
				t.Fatalf("notify-svc 配置缺 %s", key)
			}
		}
		groupsPath := filepath.Join(root, "services", "notify-svc", "internal", "consumer", "groups.go")
		groupsSrc, err := os.ReadFile(groupsPath)
		if err != nil {
			t.Fatalf("读 notify-svc 消费组事实: %v", err)
		}
		for _, g := range []string{"notify-svc-order", "notify-svc-sourcing-review", "notify-svc-sourcing-bid",
			"notify-svc-user", "notify-svc-coupon"} {
			if !strings.Contains(string(groupsSrc), g) {
				t.Fatalf("notify-svc 消费组缺 %s", g)
			}
		}
	})
}

// TestContract_HorizontalOrderStateMachine C.3：主链前 2 段 + PENDING 段取消 + ≥3 类非法迁移 409。
// 主链后 6 段与取消后两段在 ./timetravel（BLOCKED）。
func TestContract_HorizontalOrderStateMachine(t *testing.T) {
	s := setupContract(t)
	s.ensureSourcing(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	of := s.res.sourcingOf

	t.Run("main_chain_first_two_segments", func(t *testing.T) {
		row, found, err := s.obs.OrderByID(ctx, of.OrderID)
		if err != nil || !found {
			t.Fatalf("读订单行: %v", err)
		}
		if row.Status != "SOURCING" {
			t.Fatalf("主链前 2 段应到 SOURCING, got %s", row.Status)
		}
		if row.ConfirmedAt == nil || row.SourcingAt == nil {
			t.Fatal("confirmed_at / sourcing_at 须非空")
		}
		if row.ConfirmedAt.IsZero() || row.SourcingAt.IsZero() {
			t.Fatal("confirmed_at / sourcing_at 须为零值以外的真实时刻")
		}
		if !row.SourcingAt.After(*row.ConfirmedAt) && !row.SourcingAt.Equal(*row.ConfirmedAt) {
			t.Fatal("sourcing_at 不得早于 confirmed_at")
		}
		// 对外 ISO 8601 UTC 口径经 REST 详情断言（GC56/FE11）。
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/orders/"+of.OrderID, nil, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		for _, k := range []string{"confirmed_at", "sourcing_at"} {
			ts, _ := m[k].(string)
			testkit.ExpectISO8601UTC(t, ts)
		}
		// 签章写入必须递增 version；CONFIRMED/SOURCING 可能在一个轮询间隔内连续到达，
		// 因此以两个状态时间戳证明两段迁移，并要求最终 version 至少比签章后高 2。
		versions := s.res.sourcingVersions[of.OrderID]
		created, signed, final := versions["created"], versions["signed"], versions["sourcing"]
		if created == 0 || signed <= created {
			t.Fatalf("签章未递增 version: created=%d signed=%d", created, signed)
		}
		if final < signed+2 {
			t.Fatalf("两段状态迁移后 version = %d, want 签章后 %d 至少 +2", final, signed)
		}
		if row.Version != final {
			t.Fatalf("SOURCING 最终 version = %d, want 节点记录 %d", row.Version, final)
		}
		// CONFIRMED 段：构建期快速轮询捕获到时逐段核对 version 严格递增（signed < CONFIRMED < SOURCING）；
		// 未捕获（两段同轮询间隔内连续到达）时以 confirmed_at / sourcing_at 两列时间戳 + version 差值证明。
		if confirmed, ok := versions["confirmed"]; ok {
			if confirmed <= signed || confirmed >= final {
				t.Fatalf("CONFIRMED 节点 version 须在签章与 SOURCING 之间: signed=%d confirmed=%d sourcing=%d",
					signed, confirmed, final)
			}
		} else {
			t.Logf("CONFIRMED 与 SOURCING 在同一轮询间隔内连续到达（未单独捕获 CONFIRMED 节点），以两列时间戳与 version 差值证明两段迁移")
		}
	})

	t.Run("illegal_transitions_409", func(t *testing.T) {
		oid := of.OrderID
		// 先完成合法指派，排除 inspectorOrder「未指派」前置；否则 409 无法归因于状态机。
		assignResp := s.do(t, s.admin, http.MethodPut, "/api/v1/orders/"+oid+"/assignment",
			map[string]string{"inspector_id": fx.Inspector.UserID}, oid)
		testkit.ExpectStatus(t, assignResp, http.StatusOK)
		assigned, found, err := s.obs.OrderByID(ctx, oid)
		if err != nil || !found {
			t.Fatalf("读指派后订单: %v found=%t", err, found)
		}
		// ① SOURCING 下重复推进生产（须 SUPPLIER_SELECTED）→ 409。
		resp := s.do(t, fx.Inspector, http.MethodPost, "/api/v1/orders/"+oid+"/production", nil, oid)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		// ② SOURCING 下录入质检（须 IN_PRODUCTION）→ 409。
		resp = s.do(t, fx.Inspector, http.MethodPost, "/api/v1/orders/"+oid+"/qc",
			map[string]any{"result": "passed", "report_object_keys": []string{"qc/e2e-placeholder.jpg"}}, oid)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		// ③ SOURCING 下出运（须 QC_PASSED）→ 409。
		resp = s.do(t, fx.SalesA, http.MethodPost, "/api/v1/orders/"+oid+"/shipment",
			map[string]any{"vessel_name": "V", "voyage_no": "1", "container_no": "C",
				"etd": time.Now().UTC().Format(time.RFC3339)}, oid)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		// ④ 已取消订单重复取消 → 409（状态机兜底）：先合法取消一次，再重放。
		cancelled := s.res.orderCancel
		resp = s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+cancelled.OrderID+"/cancel", nil, cancelled.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		resp = s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+cancelled.OrderID+"/cancel", nil, cancelled.OrderID)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		after, found, err := s.obs.OrderByID(ctx, oid)
		if err != nil || !found {
			t.Fatalf("读非法迁移后的订单: %v found=%t", err, found)
		}
		if after.Status != "SOURCING" || after.Version != assigned.Version {
			t.Fatalf("非法迁移不得改变状态/version: status=%s version=%d want SOURCING/%d",
				after.Status, after.Version, assigned.Version)
		}
	})

	t.Run("pending_cancel_timestamp", func(t *testing.T) {
		// 本轮新建一张 PENDING 订单并取消，断言 cancelled_at 非空且 UTC。
		of2 := s.newOrder(t, fx.CustomerA, s.res.product)
		resp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+of2.OrderID+"/cancel", nil, of2.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		ts, _ := m["cancelled_at"].(string)
		testkit.ExpectISO8601UTC(t, ts)
	})

	// C.3 取消四段之第二段（CONFIRMED~SUPPLIER_SELECTED）：退款 + 券回滚 + VoidContract。
	t.Run("sourcing_segment_cancel_refund_rollback_void", func(t *testing.T) {
		tpl := s.createCouponTemplate(t, "ct-h-cancel-"+s.f.ClientMsgID())
		couponID := s.issueCoupon(t, tpl, fx.CustomerA.UserID)
		of2, err := testkit.NewOrderFlow(s.ctx, s.kit, fx.CustomerA,
			s.itemsFor(t, s.res.product, fx.CustomerA.RegionID), &couponID, nil,
			"e2e h cancel segment "+s.kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("用券下单: %v", err)
		}
		cv, err := of2.GetContract(ctx)
		if err != nil {
			t.Fatalf("取用券合同: %v", err)
		}
		signResp, err := of2.SignContract(ctx, fx.CustomerA.CertID, cv.DocumentHash)
		if err != nil {
			t.Fatalf("用券合同签章: %v", err)
		}
		testkit.ExpectStatus(t, signResp, http.StatusOK)
		if _, err := of2.PayDepositUntilSuccess(ctx, 20); err != nil {
			t.Fatalf("用券订单定金: %v", err)
		}
		if _, err := testkit.WaitOrderStatus(ctx, kit, s.obs, of2.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("用券订单未到 SOURCING: %v", err)
		}
		// 前置：券已核销、定金已成功（否则不能证明取消后是「回滚」与「退款」）。
		redeemed, found, err := s.obs.CouponInstanceByID(ctx, couponID)
		if err != nil || !found || redeemed.Status != "used" || redeemed.UsedAt == nil {
			t.Fatalf("取消前券应已核销: found=%t status=%v err=%v", found, redeemed, err)
		}
		us, ls, err := s.obs.PaymentStatusesByNo(ctx, of2.OrderID, of2.PaymentNo)
		if err != nil || us != "SUCCESS" || ls != "SUCCESS" {
			t.Fatalf("取消前定金应 SUCCESS: upstream=%s ledger=%s err=%v", us, ls, err)
		}
		since := time.Now().Add(-10 * time.Minute)
		resp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+of2.OrderID+"/cancel", nil, of2.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		assertOrderDetailKeys(t, m)
		if m["status"] != "CANCELLED" {
			t.Fatalf("SOURCING 段取消应返回 CANCELLED 快照, got %v", m["status"])
		}
		ts, _ := m["cancelled_at"].(string)
		testkit.ExpectISO8601UTC(t, ts)
		if err := kit.Eventually(ctx, "SOURCING 段取消的退款/券回滚/合同作废", of2.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
			contract, err := of2.GetContract(ctx)
			if err != nil {
				return false, "", err
			}
			coupon, found, err := s.obs.CouponInstanceByID(ctx, couponID)
			if err != nil || !found {
				return false, "", err
			}
			upstream, ledger, err := s.obs.PaymentStatusesByNo(ctx, of2.OrderID, of2.PaymentNo)
			if err != nil {
				return false, "", err
			}
			return contract.Status == "voided" && coupon.Status == "unused" && coupon.UsedAt == nil &&
					upstream == "REFUNDED" && ledger == "REFUNDED",
				"contract=" + contract.Status + " coupon=" + coupon.Status + " upstream=" + upstream + " ledger=" + ledger, nil
		}); err != nil {
			t.Fatalf("SOURCING 段取消后语义未收敛: %v", err)
		}
		if _, err := kit.WaitAuditLog(ctx, "SOURCING 段取消退款审计", of2.OrderID, map[string]string{
			"resource": "payment:" + of2.PaymentNo, "service": "payment-svc",
			"action": "refund_payment", "result": "success",
		}, since, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("SOURCING 段取消退款审计未落: %v", err)
		}
	})

	t.Run("post_deadline_blocked", func(t *testing.T) {
		if err := kit.BindBlocked("E2E-CT-H-SM", http.MethodGet, "/api/v1/orders/{id}", "./timetravel",
			"主链后 6 段（SUPPLIER_SELECTED→IN_PRODUCTION→QC_PASSED→SHIPPED→COMPLETED）与取消后两段、其余 6 个状态时间戳列须截止后链路（阶段 12）"); err != nil {
			t.Fatalf("BindBlocked: %v", err)
		}
	})
}

// TestContract_HorizontalWSFrames C.4：8 种 frame_type 逐帧收发；notification/unread_count 不参与
// seq 连续性（负向）；catchup_messages 单批 ≤200。
func TestContract_HorizontalWSFrames(t *testing.T) {
	s := setupContract(t)
	// 寻源链路先建好再建连：避免建连后长时间无入站帧触发服务端 60s 空闲关闭（N8）。
	s.ensureSourcing(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx

	ws, err := fx.CustomerA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 WS: %v", err)
	}
	defer func() { _ = ws.Close() }()
	salesWS, err := fx.SalesA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("销售 WS: %v", err)
	}
	defer func() { _ = salesWS.Close() }()
	// notification / unread_count 帧只随 WS 通道通知（#8/#10/#22/#33）下发（notify pushWS 仅在
	// route 含 chanWS 时调用）；#33 的接收方是已报价供应商，故另建供应商连接。
	supWS, err := fx.SupplierA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("供应商 WS: %v", err)
	}
	defer func() { _ = supWS.Close() }()

	var convID string
	var lastChatSeq uint64 // setup 的 createConversation 已占用 seq 1，以实测首条为基准做差值断言
	t.Run("send_message_send_ack_chat_message", func(t *testing.T) {
		msgID := s.f.ClientMsgID()
		if err := ws.Send(ctx, "send_message", map[string]any{
			"client_msg_id": msgID, "kind": "text", "payload": "frames probe " + kit.RunID,
		}); err != nil {
			t.Fatalf("send_message: %v", err)
		}
		var ack testkit.SendAckFrame
		if err := ws.ReadType(ctx, "send_ack", &ack); err != nil {
			t.Fatalf("send_ack: %v", err)
		}
		convID = ack.ConversationID
		lastChatSeq = ack.Seq
		if ack.ClientMsgID != msgID || ack.Seq == 0 {
			t.Fatalf("send_ack 字段不符: %+v", ack)
		}
		var chat testkit.ChatMessageFrame
		if err := salesWS.ReadType(ctx, "chat_message", &chat); err != nil {
			t.Fatalf("chat_message: %v", err)
		}
		if chat.ConversationID != convID || chat.Seq != ack.Seq {
			t.Fatalf("chat_message 与 ack 不同会话/seq: %+v", chat)
		}
		var selfChat testkit.ChatMessageFrame
		if err := ws.ReadType(ctx, "chat_message", &selfChat); err != nil {
			t.Fatalf("发送方自身连接 chat_message: %v", err)
		}
		if selfChat.ConversationID != convID || selfChat.Seq != ack.Seq || selfChat.ClientMsgID != msgID {
			t.Fatal("发送方自身连接未收到同一会话/seq 的 chat_message")
		}
		// 重复 client_msg_id 回既有 seq（N28）。
		if err := ws.Send(ctx, "send_message", map[string]any{
			"client_msg_id": msgID, "kind": "text", "payload": "frames probe " + kit.RunID,
		}); err != nil {
			t.Fatalf("重复 send_message: %v", err)
		}
		var ack2 testkit.SendAckFrame
		if err := ws.ReadType(ctx, "send_ack", &ack2); err != nil {
			t.Fatalf("重复 send_ack: %v", err)
		}
		if ack2.Seq != ack.Seq {
			t.Fatalf("重复 client_msg_id 应回既有 seq: %d vs %d", ack2.Seq, ack.Seq)
		}
	})

	t.Run("product_list_message", func(t *testing.T) {
		msgID := s.f.ClientMsgID()
		card := map[string]any{
			"items": []map[string]any{{
				"product_id": s.res.product.ProductID, "name": "E2E card " + kit.RunID,
				"spec": "10in", "qty": 1, "snapshot_price": "100.00",
			}},
			"total": "100.00", "currency_code": "USD", "sent_at": time.Now().UTC().Format(time.RFC3339),
		}
		if err := ws.Send(ctx, "send_message", map[string]any{
			"client_msg_id": msgID, "kind": "product_list", "payload": card,
		}); err != nil {
			t.Fatalf("发送 product_list: %v", err)
		}
		var ack testkit.SendAckFrame
		if err := ws.ReadType(ctx, "send_ack", &ack); err != nil {
			t.Fatalf("product_list send_ack: %v", err)
		}
		lastChatSeq = ack.Seq
		for _, peer := range []*testkit.WSClient{ws, salesWS} {
			var chat testkit.ChatMessageFrame
			if err := peer.ReadType(ctx, "chat_message", &chat); err != nil {
				t.Fatalf("product_list chat_message: %v", err)
			}
			if chat.ConversationID != convID || chat.Seq != ack.Seq || chat.ClientMsgID != msgID || chat.Kind != "product_list" {
				t.Fatal("product_list 与 send_ack 的会话/seq/kind 不符")
			}
			payload, ok := chat.Payload.(map[string]any)
			if !ok {
				t.Fatal("product_list payload 不是对象")
			}
			if payload["total"] != "100.00" || payload["currency_code"] != "USD" {
				t.Fatal("product_list 总额或币种不符")
			}
			items, ok := payload["items"].([]any)
			if !ok || len(items) != 1 {
				t.Fatal("product_list items 应恰为 1 条")
			}
		}
	})

	t.Run("error_frame", func(t *testing.T) {
		if err := ws.Send(ctx, "send_message", map[string]any{
			"conversation_id": "00000000-0000-4000-8000-000000000000",
			"client_msg_id":   s.f.ClientMsgID(), "kind": "text", "payload": "bad",
		}); err != nil {
			t.Fatalf("发被拒消息: %v", err)
		}
		var ef testkit.ErrorFrame
		if err := ws.ReadType(ctx, "error", &ef); err != nil {
			t.Fatalf("error 帧: %v", err)
		}
		if ef.Code == 0 || ef.Message == "" || ef.TraceID == "" {
			t.Fatalf("error 帧须含 code/message/trace_id: %+v", ef)
		}
		// 无法处理的 catchup_request 同样回 error 帧，随后服务端关闭连接（1013，N44）。
		badWS, err := fx.CustomerA.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("第二连接 WS: %v", err)
		}
		defer func() { _ = badWS.Close() }()
		if err := badWS.Send(ctx, "catchup_request", map[string]any{
			"conversation_id": "00000000-0000-4000-8000-000000000000", "last_seq": 0,
		}); err != nil {
			t.Fatalf("发无法处理的 catchup_request: %v", err)
		}
		var ef2 testkit.ErrorFrame
		if err := badWS.ReadType(ctx, "error", &ef2); err != nil {
			t.Fatalf("无法处理的 catchup_request 应回 error 帧: %v", err)
		}
		if ef2.Code == 0 || ef2.Message == "" || ef2.TraceID == "" {
			t.Fatalf("catchup_request error 帧须含 code/message/trace_id: code=%d msg_len=%d trace_len=%d",
				ef2.Code, len(ef2.Message), len(ef2.TraceID))
		}
		// 随后连接被关闭：读至关闭错误，须为 1013。
		closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var closeErr error
		for {
			if _, closeErr = badWS.ReadFrame(closeCtx); closeErr != nil {
				break
			}
		}
		if !testkit.IsCloseCode(closeErr, 1013) {
			t.Fatalf("无法处理的 catchup_request 后应以 1013 关闭连接, got %v", closeErr)
		}
	})

	t.Run("catchup_request_and_messages", func(t *testing.T) {
		if err := ws.Send(ctx, "catchup_request", map[string]any{
			"conversation_id": convID, "last_seq": 0,
		}); err != nil {
			t.Fatalf("catchup_request: %v", err)
		}
		var cm testkit.CatchupMessagesFrame
		if err := ws.ReadType(ctx, "catchup_messages", &cm); err != nil {
			t.Fatalf("catchup_messages: %v", err)
		}
		if len(cm.Messages) == 0 || len(cm.Messages) > 200 {
			t.Fatalf("catchup_messages 单批须 1..200, got %d", len(cm.Messages))
		}
	})

	// notification + unread_count：取消寻源中的订单触发 #33（OPEN 段已报价供应商）。
	t.Run("notification_and_unread_count_frames", func(t *testing.T) {
		oid := s.res.sourcingOf.OrderID
		resp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+oid+"/cancel", nil, oid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		nfFrame, err := supWS.ReadFrameType(ctx, "notification")
		if err != nil {
			t.Fatalf("#33 notification 帧: %v", err)
		}
		var nf testkit.NotificationFrame
		if err := nfFrame.DecodeAs("notification", &nf); err != nil {
			t.Fatalf("解码 #33 notification: %v", err)
		}
		var nfPayload map[string]any
		if err := json.Unmarshal(nfFrame.Payload, &nfPayload); err != nil {
			t.Fatalf("解析 #33 原始 payload: %v", err)
		}
		testkit.ExpectExactKeys(t, nfPayload, "type", "title", "body", "ref_type", "ref_id")
		if nf.Type != "#33" || nf.RefID == nil || *nf.RefID != s.res.sourcingID {
			t.Fatalf("#33 帧字段不符: type=%q ref_match=%t", nf.Type, nf.RefID != nil && *nf.RefID == s.res.sourcingID)
		}
		ucFrame, err := supWS.ReadFrameType(ctx, "unread_count")
		if err != nil {
			t.Fatalf("unread_count 帧: %v", err)
		}
		var ucPayload map[string]any
		if err := json.Unmarshal(ucFrame.Payload, &ucPayload); err != nil {
			t.Fatalf("解析 unread_count 原始 payload: %v", err)
		}
		testkit.ExpectExactKeys(t, ucPayload, "unread_count")
		var uc testkit.UnreadCountFrame
		if err := ucFrame.DecodeAs("unread_count", &uc); err != nil {
			t.Fatalf("解码 unread_count: %v", err)
		}
		got, err := testkit.NotificationUnreadCount(ctx, fx.SupplierA)
		if err != nil {
			t.Fatalf("REST 未读数: %v", err)
		}
		if uc.UnreadCount != got {
			t.Fatalf("unread_count 帧与 REST 不同值: %d vs %d", uc.UnreadCount, got)
		}
	})

	t.Run("notification_unread_count_not_in_seq_continuity", func(t *testing.T) {
		// 负向：仅 inbox 的 #30 不推 notification 帧；notification/unread_count 不携 seq、
		// 不参与连续性——客户连接下一条 chat_message 的 seq 仍紧接上一条。
		msgID := s.f.ClientMsgID()
		if err := ws.Send(ctx, "send_message", map[string]any{
			"client_msg_id": msgID, "kind": "text", "payload": "after notification " + kit.RunID,
		}); err != nil {
			t.Fatalf("发消息: %v", err)
		}
		var ack testkit.SendAckFrame
		if err := ws.ReadType(ctx, "send_ack", &ack); err != nil {
			t.Fatalf("send_ack: %v", err)
		}
		if ack.Seq != lastChatSeq+1 {
			t.Fatalf("notification/unread_count 不参与 seq 连续性：chat seq 应紧接为 %d, got %d", lastChatSeq+1, ack.Seq)
		}
		if _, err := waitInboxExact(ctx, kit, fx.CustomerA, "#30", s.res.sourcingOf.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("#30 inbox 正向标记未到达: %v", err)
		}
		// 再以被拒 send_message 的 error 帧确认连接仍在服务；不得混入 notification 或多余 catchup。
		if err := ws.Send(ctx, "send_message", map[string]any{
			"conversation_id": "00000000-0000-4000-8000-000000000000",
			"client_msg_id":   s.f.ClientMsgID(), "kind": "text", "payload": "liveness",
		}); err != nil {
			t.Fatalf("连续性活标记: %v", err)
		}
		var liveness testkit.ErrorFrame
		if err := ws.ReadType(ctx, "error", &liveness); err != nil {
			t.Fatalf("连续性活标记 error: %v", err)
		}
		for _, ft := range ws.BufferedTypes() {
			if ft == "notification" || ft == "catchup_messages" {
				t.Fatalf("notification/unread_count 不得推 notification 或触发额外 %s", ft)
			}
		}
		// 同连接负向对照：notification/unread_count 实际到达的是供应商连接 supWS（上一子用例已收齐
		// 两帧并按精确键集断言不携 seq）。在该连接上以被拒 send_message 作活标记，再做有界负向读：
		// 不得出现 catchup_messages 或多余的 notification/unread_count 帧。
		if err := supWS.Send(ctx, "send_message", map[string]any{
			"conversation_id": "00000000-0000-4000-8000-000000000000",
			"client_msg_id":   s.f.ClientMsgID(), "kind": "text", "payload": "supplier liveness",
		}); err != nil {
			t.Fatalf("供应商活标记 send_message: %v", err)
		}
		var supEF testkit.ErrorFrame
		if err := supWS.ReadType(ctx, "error", &supEF); err != nil {
			t.Fatalf("供应商活标记 error 帧: %v", err)
		}
		negCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		var unexpected testkit.CatchupMessagesFrame
		if err := supWS.ReadType(negCtx, "catchup_messages", &unexpected); err == nil {
			t.Fatal("notification/unread_count 不参与 seq 连续性：不得因缺 seq 触发 catchup_messages")
		} else if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("供应商负向等待异常结束: %v", err)
		}
		cancel()
		for _, ft := range supWS.BufferedTypes() {
			if ft == "catchup_messages" || ft == "notification" || ft == "unread_count" {
				t.Fatalf("notification/unread_count 之后供应商连接出现多余帧 %s", ft)
			}
		}
	})

	t.Run("catchup_batch_limit_200", func(t *testing.T) {
		// 批量灌消息前先关闭不再读取的对方连接：销售/供应商连接若一直不读，其出站队列会被
		// 每条消息的 chat_message 推送填满，反压会拖住本连接的 send_ack（表现为假超时）。
		_ = salesWS.Close()
		_ = supWS.Close()
		for i := 0; i < 205; i++ {
			if err := ws.Send(ctx, "send_message", map[string]any{
				"client_msg_id": s.f.ClientMsgID(), "kind": "text", "payload": "bulk",
			}); err != nil {
				t.Fatalf("批量发消息 %d: %v", i, err)
			}
			var ack testkit.SendAckFrame
			if err := ws.ReadType(ctx, "send_ack", &ack); err != nil {
				t.Fatalf("批量 ack %d: %v", i, err)
			}
			// WS 上行 send_message 按 user_id 限流 5 帧/秒、突发 20（notify handler/sendlimit.go，
			// N30/N44：超限回 error 帧 code=42900、不断连）。批量灌消息须按该速率节流，
			// 否则第 21 帧起收到的是 error 帧而非 send_ack（表现为等 ack 超时）。
			time.Sleep(220 * time.Millisecond)
		}
		if err := ws.Send(ctx, "catchup_request", map[string]any{
			"conversation_id": convID, "last_seq": 0,
		}); err != nil {
			t.Fatalf("catchup_request: %v", err)
		}
		var cm testkit.CatchupMessagesFrame
		if err := ws.ReadType(ctx, "catchup_messages", &cm); err != nil {
			t.Fatalf("catchup_messages: %v", err)
		}
		if len(cm.Messages) != 200 {
			t.Fatalf("超过 200 条历史后首批应恰为上限 200, got %d", len(cm.Messages))
		}
		lastSeq := cm.Messages[len(cm.Messages)-1].Seq
		if err := ws.Send(ctx, "catchup_request", map[string]any{
			"conversation_id": convID, "last_seq": lastSeq,
		}); err != nil {
			t.Fatalf("请求下一批补拉: %v", err)
		}
		var remaining testkit.CatchupMessagesFrame
		if err := ws.ReadType(ctx, "catchup_messages", &remaining); err != nil {
			t.Fatalf("下一批 catchup_messages: %v", err)
		}
		if len(remaining.Messages) == 0 {
			t.Fatal("超过 200 条历史后仍应有下一批消息")
		}
		if len(remaining.Messages) > 200 {
			t.Fatalf("下一批 catchup_messages 单批须 ≤200, got %d", len(remaining.Messages))
		}
		for _, msg := range remaining.Messages {
			if msg.Seq <= lastSeq {
				t.Fatalf("下一批消息 seq 必须大于上批末 seq %d", lastSeq)
			}
		}
	})
}
