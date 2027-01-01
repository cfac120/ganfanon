package contract

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 §8.1 REST operation 覆盖：逐条真实用例 + coverage.Bind 绑定 + 契约级判据
// （成功码 / 封闭清单字段集 / 分页 / 内容协商 / no-store / 幂等映射 / 非法 {service}）。
// user-svc 侧的封闭清单字段集由 ./journey 的 IDN-008 承担（02 §7.1），本套件不重复实现该维度，
// 但仍以真实功能用例绑定这些 operation（未绑定检查对账全 122 条）。

func TestContract_RESTContract(t *testing.T) {
	s := setupContract(t)

	t.Run("user_ops", func(t *testing.T) { restUserOps(t, s) })
	t.Run("product_ops", func(t *testing.T) { restProductOps(t, s) })
	t.Run("order_ops", func(t *testing.T) { restOrderOps(t, s) })
	t.Run("sourcing_notify_ops", func(t *testing.T) { restSourcingNotifyOps(t, s) })
	t.Run("gateway_ops", func(t *testing.T) { restGatewayOps(t, s) })
	t.Run("success_codes", func(t *testing.T) { restSuccessCodes(t, s) })
	t.Run("closed_field_lists", func(t *testing.T) { restClosedFieldLists(t, s) })
	t.Run("pagination", func(t *testing.T) { restPagination(t, s) })
	t.Run("content_negotiation", func(t *testing.T) { restContentNegotiation(t, s) })
	t.Run("no_store_and_idempotency", func(t *testing.T) { restNoStoreAndIdempotency(t, s) })
	t.Run("ssr_static_paths", func(t *testing.T) { restSSRStaticPaths(t, s) })
	t.Run("ws_handshake", func(t *testing.T) { restWSHandshake(t, s) })
	t.Run("pr_unreachable_blocked", func(t *testing.T) { restPRUnreachableBlocked(t, s) })
}

// restSuccessCodes 逐端点断言 §九⑦ 的成功码：创建 201 仅 POST /auth/register；
// 无体 204 共 15 个（逐条验无响应体）；其余登记端点默认 200 由各功能用例断言。
func restSuccessCodes(t *testing.T, s *contractSetup) {
	// 201：注册（经真实 PoP + OTP）。响应字段集封闭清单由 journey IDN-008 承担（02 §7.1），
	// 本套件只绑定 operation、不重复实现该维度（§8.1）。
	t.Run("register_201", func(t *testing.T) {
		resp := s.registerDisposableCustomer(t, "ct201")
		testkit.ExpectStatus(t, resp, http.StatusCreated)
		s.bind(t, "E2E-CT-REST-201", http.MethodPost, "/api/v1/auth/register")
	})

	// 204 清单（§九⑦ 逐条点名，缺一条即未完成）。每条都验无响应体。
	t.Run("no_content_204", func(t *testing.T) {
		fx := s.fx
		// 专用一次性身份：改密/登出/重置口令会吊销会话，不得动共享 fixture。
		cust := s.res.dispCustomer
		cust2 := s.res.dispCustomer2
		empID := s.res.dispEmployee.UserID
		supID := s.res.dispSupplier.UserID

		// 两个 OTP 发送端点各用一枚本轮专用一次性邮箱，表内只发一次（60s 冷却/日 10 次闸门；
		// 重发会命中 E10① 冷却 429，属业务 429、计入非预期统计，故不在此重发）。
		otpEmail2 := strings.ToLower(s.f.Email("ct204otp2"))
		resetEmail2 := strings.ToLower(s.f.Email("ct204reset2"))
		s.registerRaw(t, resetEmail2, s.f.Password(), roleCustomer, "")
		// 自助重置用例另用一枚已注册邮箱，其重置 OTP 在此取一次（供 password_reset 消费）。
		resetEmail := strings.ToLower(s.f.Email("ct204reset"))
		s.registerRaw(t, resetEmail, s.f.Password(), roleCustomer, "")
		resetCode := s.sendResetOTP(t, resetEmail)

		// 证书吊销：用一次性客户自己的证书（补发后旧证已吊销，此处吊销当前证）。
		revokeCert := cust.CertID
		// 员工重置口令 / 供应商审核需要各自前置。
		pendingApprove := s.res.pendingSup.userID
		pendingReject := s.registerPendingSupplier(t).userID

		// 产品与券模板删除各用专用资源（不动共享产品）。
		delProduct, err := testkit.CreateProductFlow(s.ctx, s.kit, s.admin, s.f, testkit.ProductSpec{
			Category: "glass", Pattern: "ct-del-" + s.f.ClientMsgID(),
			Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "8in", BasePrice: "10.00", Moq: 1}},
		})
		if err != nil {
			t.Fatalf("建待删产品: %v", err)
		}
		delTpl := s.createCouponTemplate(t, "ct-del-tpl-"+s.f.ClientMsgID())

		// 通知已读 / 全部已读 / 会话已读用 CustomerA 自己的资源。
		notifID := s.anyNotification(t, fx.CustomerA)

		cases := []struct {
			name   string
			method string
			tmpl   string
			path   string
			actor  *testkit.Actor
			body   any
			anon   bool
		}{
			{"otp_send", http.MethodPost, "/api/v1/auth/otp/send", "/api/v1/auth/otp/send", nil,
				map[string]string{"email": otpEmail2}, true},
			{"password_reset_otp_send", http.MethodPost, "/api/v1/auth/password-reset/otp/send",
				"/api/v1/auth/password-reset/otp/send", nil, map[string]string{"email": resetEmail2}, true},
			{"certificate_revoke", http.MethodPost, "/api/v1/admin/certificates/{cert_id}/revoke",
				"/api/v1/admin/certificates/" + revokeCert + "/revoke", s.admin, nil, false},
			{"employee_reset_password", http.MethodPost, "/api/v1/admin/employees/{id}/reset-password",
				"/api/v1/admin/employees/" + empID + "/reset-password", fx.SeniorAdmin, nil, false},
			{"supplier_approve", http.MethodPost, "/api/v1/admin/suppliers/{id}/approve",
				"/api/v1/admin/suppliers/" + pendingApprove + "/approve", s.admin, nil, false},
			{"supplier_reject", http.MethodPost, "/api/v1/admin/suppliers/{id}/reject",
				"/api/v1/admin/suppliers/" + pendingReject + "/reject", s.admin,
				map[string]string{"reason": "e2e contract reject " + s.kit.RunID}, false},
			{"supplier_status", http.MethodPost, "/api/v1/admin/suppliers/{id}/status",
				"/api/v1/admin/suppliers/" + supID + "/status", s.admin, map[string]string{"status": "disabled"}, false},
			{"logout", http.MethodPost, "/api/v1/auth/logout", "/api/v1/auth/logout", cust, nil, false},
			{"change_password", http.MethodPost, "/api/v1/auth/change-password", "/api/v1/auth/change-password",
				cust2, nil, false},
			{"password_reset", http.MethodPost, "/api/v1/auth/password-reset", "/api/v1/auth/password-reset", nil, nil, true},
			{"product_delete", http.MethodDelete, "/api/v1/admin/products/{id}",
				"/api/v1/admin/products/" + delProduct.ProductID, s.admin, nil, false},
			{"coupon_template_delete", http.MethodDelete, "/api/v1/admin/coupon-templates/{id}",
				"/api/v1/admin/coupon-templates/" + delTpl, s.admin, nil, false},
			{"notification_read", http.MethodPost, "/api/v1/notifications/{id}/read",
				"/api/v1/notifications/" + notifID + "/read", fx.CustomerA, nil, false},
			{"notification_read_all", http.MethodPost, "/api/v1/notifications/read-all",
				"/api/v1/notifications/read-all", fx.CustomerA, nil, false},
			{"conversation_read", http.MethodPost, "/api/v1/conversations/{id}/read",
				"/api/v1/conversations/" + s.res.convID + "/read", fx.CustomerA,
				map[string]any{"last_read_seq": 1}, false},
		}
		if len(cases) != 15 {
			t.Fatalf("204 清单应 15 条, got %d", len(cases))
		}
		// change_password / password_reset 需要真实口令与 OTP，单独构造后再跑表。
		newPwd := s.f.Password()
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				body := c.body
				// 两个 OTP 发送端点与注册 OTP 共用同一邮箱的 60s 冷却/日 10 次闸门（纪律 2）：
				// 发送前经 kit.Budget 取预算并等冷却，发送后登记完成时刻。
				budgetEmail := ""
				switch c.name {
				case "otp_send":
					budgetEmail = otpEmail2
					if err := s.kit.Budget.AcquireOTP(budgetEmail, s.kit.RunID, testkit.OTPRegistration); err != nil {
						t.Fatalf("注册 OTP 预算: %v", err)
					}
				case "password_reset_otp_send":
					budgetEmail = resetEmail2
					s.waitOTPCooldown(t, budgetEmail)
					if err := s.kit.Budget.AcquireOTP(budgetEmail, s.kit.RunID, testkit.OTPReset); err != nil {
						t.Fatalf("重置 OTP 预算: %v", err)
					}
				}
				switch c.name {
				case "change_password":
					body = map[string]string{"old_password": cust2.PasswordValue(), "new_password": newPwd}
				case "password_reset":
					body = map[string]string{"email": resetEmail, "code": resetCode, "new_password": s.f.Password()}
				}
				var resp *testkit.RawResponse
				if c.anon {
					resp = s.doAnon(t, c.method, c.path, body, "")
				} else {
					resp = s.do(t, c.actor, c.method, c.path, body, "")
				}
				testkit.ExpectStatus(t, resp, http.StatusNoContent)
				testkit.ExpectNoBody(t, resp)
				if c.name == "certificate_revoke" {
					if err := s.kit.VerifyL18Audit(s.ctx, "CA 证书吊销审计", revokeCert, map[string]string{
						"resource": "cert:" + revokeCert, "service": "ca-svc", "action": "revoke_cert", "result": "revoked",
					}, time.Now().Add(-5*time.Minute), "revoked"); err != nil {
						t.Fatalf("ca-svc revoke_cert 审计未命中: %v", err)
					}
				}
				if budgetEmail != "" {
					if err := s.kit.Budget.RecordOTPSendCompleted(budgetEmail); err != nil {
						t.Fatalf("登记 OTP 完成时刻: %v", err)
					}
				}
				if c.name == "supplier_status" {
					// 恢复 active，供后续用例复用该一次性供应商。
					back := s.do(t, s.admin, http.MethodPost, c.path, map[string]string{"status": "active"}, "")
					testkit.ExpectStatus(t, back, http.StatusNoContent)
					testkit.ExpectNoBody(t, back)
				}
				s.bind(t, "E2E-CT-REST-204", c.method, c.tmpl)
			})
		}
	})
}

// restPRUnreachableBlocked 登记 §8.1 三类 PR 线不可达的 operation/分支（逐条写明依赖与落位）。
// 同一 operation 的其余可达分支仍由各功能用例在 PR 线执行。
func restPRUnreachableBlocked(t *testing.T, s *contractSetup) {
	const tt = "./timetravel"
	const dep = "依赖寻源截止后状态（阶段 12 回拨 deadline 并等真实 leader）"
	// 截止前分支已在 PR 线执行的端点用默认文案；以下 4 个端点无截止前可达分支
	// （前置分别为 QC_PASSED / SHIPPED / UNDER_REVIEW），绑定记录里只有 BLOCKED，文案须区分。
	noPreDeadlineBranch := map[string]bool{
		"/api/v1/orders/{id}/shipment":    true,
		"/api/v1/orders/{id}/shipment/bl": true,
		"/api/v1/orders/{id}/acceptance":  true,
		"/api/v1/sourcing/{id}/select":    true,
	}
	postDeadline := []struct{ method, tmpl string }{
		{http.MethodPost, "/api/v1/sourcing/{id}/bids"},
		{http.MethodPost, "/api/v1/sourcing/{id}/select"},
		{http.MethodGet, "/api/v1/sourcing"},
		{http.MethodGet, "/api/v1/sourcing/{id}"},
		{http.MethodGet, "/api/v1/sourcing/bids"},
		{http.MethodGet, "/api/v1/sourcing/suppliers/stats"},
		{http.MethodGet, "/api/v1/orders"},
		{http.MethodGet, "/api/v1/orders/{id}"},
		{http.MethodPost, "/api/v1/orders/{id}/cancel"},
		{http.MethodPut, "/api/v1/orders/{id}/assignment"},
		{http.MethodPost, "/api/v1/orders/{id}/production"},
		{http.MethodPost, "/api/v1/orders/{id}/progress"},
		{http.MethodPost, "/api/v1/orders/{id}/qc"},
		{http.MethodPost, "/api/v1/orders/{id}/shipment"},
		{http.MethodPost, "/api/v1/orders/{id}/shipment/bl"},
		{http.MethodPost, "/api/v1/orders/{id}/acceptance"},
		{http.MethodPost, "/api/v1/orders/{id}/media/presign"},
		{http.MethodGet, "/api/v1/orders/{id}/media/download"},
		{http.MethodPost, "/api/v1/orders/{id}/payments"},
		{http.MethodGet, "/api/v1/orders/{id}/payments/latest"},
		{http.MethodGet, "/api/v1/payments/{payment_no}"},
		{http.MethodGet, "/api/v1/cashier/{payment_no}"},
		{http.MethodPost, "/api/v1/cashier/{payment_no}/confirm"},
		{http.MethodPost, "/api/v1/cashier/{payment_no}/cancel"},
	}
	for _, op := range postDeadline {
		reason := dep + "；本 operation 的截止前分支已在 PR 线执行"
		if noPreDeadlineBranch[op.tmpl] {
			reason = dep + "；本 operation 无截止前可达分支（前置 QC_PASSED / SHIPPED / UNDER_REVIEW），全部结论由 ./timetravel 回填"
		}
		s.bindBlocked(t, "E2E-CT-REST-BLK-TT", op.method, op.tmpl, tt, reason)
	}
	// 截止后才可达端点的**响应字段集**同样随操作一并待回填（§8.1 封闭清单硬判据）。
	for _, op := range []struct{ method, tmpl, fields string }{
		{http.MethodPost, "/api/v1/orders/{id}/shipment", "{order_id,status,vessel_name,voyage_no,container_no,etd,bl_object_key}"},
		{http.MethodPost, "/api/v1/orders/{id}/shipment/bl", "{order_id,status,bl_object_key}"},
		{http.MethodPost, "/api/v1/orders/{id}/production", "OR11 详情字段集"},
		{http.MethodPost, "/api/v1/orders/{id}/progress", "OR11 详情字段集"},
		{http.MethodPost, "/api/v1/orders/{id}/qc", "OR11 详情字段集"},
		{http.MethodPost, "/api/v1/orders/{id}/acceptance", "OR11 详情字段集"},
		{http.MethodPost, "/api/v1/sourcing/{id}/select", "§9.4 详情行 A/SA/S 视角字段集"},
	} {
		s.bindBlocked(t, "E2E-CT-REST-FIELDS-TT", op.method, op.tmpl, tt,
			"响应字段集 "+op.fields+" 的精确键集合断言须截止后状态（阶段 12 回填）")
	}
	// OR20 ①②③④ 四类运维端点的响应字段集（命中行与写响应须注入/回拨后回填）。
	s.bindBlocked(t, "E2E-CT-REST-FIELDS-DIS", http.MethodGet, "/api/v1/admin/ops/saga-compensations",
		"./disruptive", "OR20 ① 列表项字段集 {id,order_no,action,payment_biz_no,reason,attempts,status} 须注入补偿失败命中行（阶段 12）；PR 线只验信封与分页")
	s.bindBlocked(t, "E2E-CT-REST-FIELDS-DIS", http.MethodPost, "/api/v1/admin/ops/saga-compensations/{id}/replay",
		"./disruptive", "OR20 ① replay 响应 {replayed,id} 须注入补偿失败命中行（阶段 12）")
	s.bindBlocked(t, "E2E-CT-REST-FIELDS-TT", http.MethodGet, "/api/v1/admin/ops/stuck-orders",
		"./timetravel", "OR20 ③ 列表项字段集 {order_id,order_no,status,created_at,stuck_since} 须按 EV8 回拨构造命中行（阶段 12）；PR 线只验信封与分页")
	s.bindBlocked(t, "E2E-CT-REST-FIELDS-TT", http.MethodPost, "/api/v1/admin/ops/stuck-orders/{id}/finish",
		"./timetravel", "OR20 ③ finish 响应 {order_id,status} 须回拨 shipped_at >30d 后构造（阶段 12）")
	for _, svc := range deadLetterServices {
		s.bindBlocked(t, "E2E-CT-REST-FIELDS-DIS", http.MethodGet,
			"/api/v1/admin/ops/"+svc+"/dead-letters", "./disruptive",
			"OR20 ④ 列表项字段集 {id,source,event_id,event_type,topic,consumer_group,payload,error_message,delivery_attempts,trace_context,created_at,moved_at,replayable} 须注入真实死信命中行（阶段 12）；PR 线只验信封与分页")
		s.bindBlocked(t, "E2E-CT-REST-FIELDS-DIS", http.MethodPost,
			"/api/v1/admin/ops/"+svc+"/dead-letters/{id}/replay", "./disruptive",
			"OR20 ④ replay 响应 {replayed,id,source,degraded} 须注入真实死信命中行（阶段 12）")
	}
	// ② 需时间回拨：卡单命中行与人工完结。
	s.bindBlocked(t, "E2E-CT-REST-BLK-TT", http.MethodGet, "/api/v1/admin/ops/stuck-orders", tt,
		"命中行按 EV8①–④ 分别回拨 created_at/sourcing_at/sourcing_review_at/shipped_at；PR 线只验信封与分页")
	s.bindBlocked(t, "E2E-CT-REST-BLK-TT", http.MethodPost, "/api/v1/admin/ops/stuck-orders/{id}/finish", tt,
		"须回拨 shipped_at >30d，否则 finish 必 409（OR20③）")
	// ③ 需故障注入或 ./disruptive 其他前置。
	for _, svc := range deadLetterServices {
		s.bindBlocked(t, "E2E-CT-REST-BLK-DIS", http.MethodPost,
			"/api/v1/admin/ops/"+svc+"/dead-letters/{id}/replay", "./disruptive",
			"命中行与重放须注入真实死信（阶段 12）；列表信封与分页已在 PR 线执行")
		s.bindBlocked(t, "E2E-CT-REST-BLK-DIS-LIST", http.MethodGet,
			"/api/v1/admin/ops/"+svc+"/dead-letters", "./disruptive",
			"列表命中行须注入真实死信（阶段 12）；PR 线只验信封与分页")
	}
	s.bindBlocked(t, "E2E-CT-REST-BLK-DIS-LIST", http.MethodGet, "/api/v1/admin/ops/saga-compensations",
		"./disruptive", "列表命中行须注入补偿失败（阶段 12）；PR 线只验信封与分页")
	s.bindBlocked(t, "E2E-CT-REST-BLK-DIS", http.MethodPost, "/api/v1/admin/ops/saga-compensations/{id}/replay",
		"./disruptive", "命中行与重放须注入补偿失败（阶段 12）；列表信封与分页已在 PR 线执行")
	s.bindBlocked(t, "E2E-CT-REST-BLK-DIS", http.MethodGet, "/api/v1/admin/coupons/stats", "./disruptive",
		"expired_count>0 须 PR10 每日快速路径产生 status='expired' 实例后回填（阶段 12）；PR 线已验封闭清单字段集、信封与分页三态、issued/used 计数")
}
