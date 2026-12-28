package contract

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 §8.4 C.6：E10①–⑲ 契约 message 逐条按登记口径核对。
// ⑬（登录 IP 锁）归 ./disruptive 排全部套件末尾；④（出运重放）归 ./timetravel；
// ⑩（取消时支付在飞）黑盒无法稳定构造 → INTEGRATION（order TestCancel_PaymentRace）。

// e10Result 承载后台 OTP 日配额序列的结果（goroutine 内不调 t）。
type e10Result struct {
	statuses []int
	messages []string
	err      error
}

func TestContract_HorizontalE10(t *testing.T) {
	s := setupContract(t)
	kit, fx := s.kit, s.fx
	ctx, cancel := context.WithCancel(s.ctx)
	dailyDone := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-dailyDone
	})
	// E10①/② 故意构造业务 429（OTP 冷却/日上限、登录锁定）：显式声明后单独登记，
	// 不计入「非预期 gateway 429=0」，也不跳过两层限速。
	s.biz429 = &testkit.Business429Case{Name: "TestContract_HorizontalE10"}

	// ① 每日上限文案须同邮箱当日第 11 次发送（前 10 次每次间隔 60s，≥10 分钟）。
	// 序列在后台按真实冷却推进，主用例并行执行其余 E10 条目，末尾取结果（不压缩等待）。
	dailyEmail := strings.ToLower(s.f.Email("e10daily"))
	dailyCh := make(chan e10Result, 1)
	go func() {
		defer close(dailyDone)
		var res e10Result
		fail := func(err error) {
			res.err = err
			dailyCh <- res
		}
		for i := 0; i < 11; i++ {
			if i > 0 {
				// 有界等待至该邮箱 60s 冷却结束；提前失败时由 Cleanup 立即取消。
				deadline := time.Now().Add(90 * time.Second)
				for kit.Budget.OTPCooldownRemaining(dailyEmail) > 0 && time.Now().Before(deadline) {
					select {
					case <-ctx.Done():
						fail(ctx.Err())
						return
					case <-time.After(time.Second):
					}
				}
				if kit.Budget.OTPCooldownRemaining(dailyEmail) > 0 {
					fail(fmt.Errorf("等 OTP 冷却超过 90s"))
					return
				}
			}
			// 前 10 次经预算闸门登记（该邮箱当日配额内）；第 11 次是**故意探测服务端日上限**
			// 的契约用例，本地闸门会先行拒绝，故不经 AcquireOTP，直接发请求取服务端文案。
			if i < 10 {
				if err := kit.Budget.AcquireOTP(dailyEmail, kit.RunID, testkit.OTPRateLimitContract); err != nil {
					fail(err)
					return
				}
			}
			body, _ := json.Marshal(map[string]string{"email": dailyEmail})
			resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
				Method: http.MethodPost, Path: "/api/v1/auth/otp/send", Body: body,
				Header:              http.Header{"Content-Type": []string{"application/json"}},
				DeclaredBusiness429: &testkit.Business429Case{Name: "TestContract_HorizontalE10"},
			})
			if err != nil {
				fail(err)
				return
			}
			if i < 10 {
				if err := kit.Budget.RecordOTPSendCompleted(dailyEmail); err != nil {
					fail(err)
					return
				}
			}
			res.statuses = append(res.statuses, resp.Status)
			msg := ""
			if len(resp.Body) > 0 {
				var m map[string]any
				if err := json.Unmarshal(resp.Body, &m); err != nil {
					fail(fmt.Errorf("解码第 %d 次 OTP 响应: %w", i+1, err))
					return
				}
				msg, _ = m["message"].(string)
			}
			res.messages = append(res.messages, msg)
			if resp.Status == http.StatusTooManyRequests && i >= 10 {
				break
			}
		}
		dailyCh <- res
	}()

	// ① 冷却文案：专用一次性邮箱 60s 内第 2 次发送。
	t.Run("e10_1_cooldown", func(t *testing.T) {
		email := strings.ToLower(s.f.Email("e10cool"))
		s.sendRegistrationOTP(t, email)
		resp := s.doAnon(t, http.MethodPost, "/api/v1/auth/otp/send", map[string]string{"email": email}, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusTooManyRequests, Code: 42900, Message: "please try again later",
		})
	})

	// ② 登录锁定：专用邮箱连错 5 次后第 6 次（口令正确亦 429）。计入负向登录预算。
	t.Run("e10_2_login_lock", func(t *testing.T) {
		email := strings.ToLower(s.f.Email("e10lock"))
		password := s.f.Password()
		s.registerRaw(t, email, password, roleCustomer, "")
		for i := 0; i < 5; i++ {
			if err := kit.Budget.ConsumeNegativeLogin(); err != nil {
				t.Fatalf("负向登录预算: %v", err)
			}
			resp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
				map[string]string{"email": email, "password": "wrong-password-" + strconv.Itoa(i)}, "")
			testkit.ExpectStatus(t, resp, http.StatusUnauthorized)
			if err := kit.Budget.RecordLoginFail(email); err != nil {
				t.Fatalf("登记登录失败: %v", err)
			}
		}
		// 第 6 次即便口令正确也 429（锁定持续到次日零点，该身份此后不再登录）。
		resp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
			map[string]string{"email": email, "password": password}, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusTooManyRequests, Code: 42900,
			Message: "too many incorrect password attempts today, please try again tomorrow",
		})
	})

	// ② 改密锁：同邮箱当日旧密码连错 5 次后第 6 次（旧密码正确亦 429），
	// 文案与登录锁同款；**不计入 IP 负向登录预算**（U6 `user:pwd_fail:{userID}`，按用户不是按 IP）。
	t.Run("e10_2_change_password_lock", func(t *testing.T) {
		email := strings.ToLower(s.f.Email("e10pwd"))
		password := s.f.Password()
		regResp := s.registerRaw(t, email, password, roleCustomer, "")
		testkit.ExpectStatus(t, regResp, http.StatusCreated)
		var reg struct {
			UserID string `json:"user_id"`
		}
		testkit.DecodeJSON(t, regResp, &reg)
		loginResp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
			map[string]string{"email": email, "password": password}, "")
		testkit.ExpectStatus(t, loginResp, http.StatusOK)
		access, _, err := testkit.DecodeTokens(loginResp)
		if err != nil {
			t.Fatalf("解码 token: %v", err)
		}
		stub := testkit.NewActorStub(kit, reg.UserID, email, roleCustomer)
		if err := stub.SetAccessToken(access); err != nil {
			t.Fatalf("装配 token: %v", err)
		}
		newPwd := s.f.Password() // 必须强口令：弱口令先于凭证校验被拒且不落失败计数
		for i := 0; i < 5; i++ {
			if err := kit.Budget.ConsumeChangePasswordFailure(email); err != nil {
				t.Fatalf("改密失败闸门: %v", err)
			}
			resp := s.do(t, stub, http.MethodPost, "/api/v1/auth/change-password",
				map[string]string{"old_password": "wrong-old-" + strconv.Itoa(i), "new_password": newPwd}, reg.UserID)
			testkit.ExpectError(t, resp, testkit.ErrorWant{
				HTTP: http.StatusBadRequest, Code: 40001, Message: "incorrect old password",
			})
		}
		// 第 6 次即便旧密码正确也 429（锁定拒绝不吊销不落库）。
		resp := s.do(t, stub, http.MethodPost, "/api/v1/auth/change-password",
			map[string]string{"old_password": password, "new_password": newPwd}, reg.UserID)
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusTooManyRequests, Code: 42900,
			Message: "too many incorrect password attempts today, please try again tomorrow",
		})
		// 不落库：原口令仍可登录（该身份此后不再用于改密）。
		okResp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
			map[string]string{"email": email, "password": password}, "")
		testkit.ExpectStatus(t, okResp, http.StatusOK)
	})

	// ③ 供应商待审核 403。
	t.Run("e10_3_supplier_pending", func(t *testing.T) {
		pending := s.registerPendingSupplier(t)
		resp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
			map[string]string{"email": pending.email, "password": pending.password}, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusForbidden, Code: 40300,
			Message: "supplier account is under review, please wait for admin approval before signing in",
		})
		// ⑫ pending_review 误走 /status → 409。
		resp = s.do(t, s.admin, http.MethodPost, "/api/v1/admin/suppliers/"+pending.userID+"/status",
			map[string]string{"status": "active"}, pending.userID)
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusConflict, Code: 40900,
			Message: "account is under review; use the approve/reject endpoints",
		})
	})

	// ⑤ 价格复核失败：409 + code 40002 + details 差异行。
	t.Run("e10_5_price_mismatch", func(t *testing.T) {
		items := s.itemsFor(t, s.res.product, fx.CustomerA.RegionID)
		items[0].SnapshotPrice = "1.00"
		idemKey := s.f.IdempotencyKey()
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, items, nil, nil,
			"e2e e10 price "+kit.RunID, idemKey)
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		m := testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40002})
		details, _ := m["details"].([]any)
		if len(details) == 0 {
			t.Fatal("价格复核失败须回带差异行 details")
		}
		row := details[0].(map[string]any)
		testkit.ExpectExactKeys(t, row, "sku_id", "server_price", "moq")
		// 不落库、不消耗幂等键（OR16）：同键重放仍可成功创建。
		retry, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, s.itemsFor(t, s.res.product, fx.CustomerA.RegionID),
			nil, nil, "e2e e10 price "+kit.RunID, idemKey)
		if err != nil {
			t.Fatalf("同键重放: %v", err)
		}
		testkit.ExpectStatus(t, retry, http.StatusOK)
	})

	// ⑧ disabled 登录 403（不得与③审核中文案互用）。
	t.Run("e10_8_disabled_login", func(t *testing.T) {
		sup := s.res.dispSupplier
		resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/suppliers/"+sup.UserID+"/status",
			map[string]string{"status": "disabled"}, sup.UserID)
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
		loginResp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
			map[string]string{"email": sup.Email, "password": sup.PasswordValue()}, "")
		testkit.ExpectError(t, loginResp, testkit.ErrorWant{
			HTTP: http.StatusForbidden, Code: 40300,
			Message: "account is disabled, please contact your administrator",
		})
		// 恢复 active 供后续用例。
		back := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/suppliers/"+sup.UserID+"/status",
			map[string]string{"status": "active"}, sup.UserID)
		testkit.ExpectStatus(t, back, http.StatusNoContent)
	})

	// ⑨ 员工未改初始口令 → 409。
	t.Run("e10_9_must_change_password", func(t *testing.T) {
		emp := s.createEmployeeRaw(t, "e10emp")
		resp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
			map[string]string{"email": emp.email, "password": emp.password}, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		access, _, err := testkit.DecodeTokens(resp)
		if err != nil {
			t.Fatalf("解码 token: %v", err)
		}
		stub := testkit.NewActorStub(kit, emp.userID, emp.email, roleInspector)
		if err := stub.SetAccessToken(access); err != nil {
			t.Fatalf("装配 token: %v", err)
		}
		// 拦截范围以 U6 与已裁决缺陷 E2E-DEF-002 为准：强制改密只在 user-svc 域内生效
		// （GC20 禁跨库，其他服务无法读权威 users 行）。故以 user-svc 非白名单写端点断言。
		bizResp := s.do(t, stub, http.MethodPut, "/api/v1/users/me/name",
			map[string]string{"name": "should be blocked"}, emp.userID)
		testkit.ExpectError(t, bizResp, testkit.ErrorWant{
			HTTP: http.StatusConflict, Code: 40900, Message: "please change your initial password first",
		})
	})

	// ⑪ 券模板软删后重名 409：唯一范围包含已软删行，文案必须带软删提示。
	t.Run("e10_11_template_name_conflict", func(t *testing.T) {
		name := "e10-dup-" + s.f.ClientMsgID()
		tplID := s.createCouponTemplate(t, name)
		resp := s.do(t, s.admin, http.MethodDelete, "/api/v1/admin/coupon-templates/"+tplID, nil, tplID)
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
		testkit.ExpectNoBody(t, resp)
		now := time.Now().UTC()
		body := map[string]any{
			"name": name, "discount_rate": "0.10", "category_scope": []string{"bone-china"},
			"valid_from":   now.Add(-time.Hour).Format(time.RFC3339),
			"valid_to":     now.Add(24 * time.Hour).Format(time.RFC3339),
			"target_scope": "all_customer",
		}
		resp = s.do(t, s.admin, http.MethodPost, "/api/v1/admin/coupon-templates", body, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusConflict, Code: 40900,
			Message: "template name already exists (including deleted)",
		})
	})

	// ⑭ 券核验失败 400。
	t.Run("e10_14_coupon_invalid", func(t *testing.T) {
		tpl := s.createCouponTemplateScoped(t, "e10-glass-"+s.f.ClientMsgID(), []string{"glass"})
		cid := s.issueCoupon(t, tpl, fx.CustomerA.UserID)
		items := s.itemsFor(t, s.res.product, fx.CustomerA.RegionID)
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, items, &cid, nil,
			"e2e e10 coupon "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusBadRequest, Code: 40004, Message: "coupon is not available for this order",
		})
	})

	// ⑮ 起订量不足 400 + details 不满足行。
	t.Run("e10_15_moq_not_met", func(t *testing.T) {
		pf, err := testkit.CreateProductFlow(ctx, kit, s.admin, s.f, testkit.ProductSpec{
			Category: "bone-china", Pattern: "e10-moq-" + s.f.ClientMsgID(),
			Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "12in", BasePrice: "40.00", Moq: 50}},
		})
		if err != nil {
			t.Fatalf("建高起订量产品: %v", err)
		}
		if err := testkit.SetProductStatus(ctx, kit, s.admin, pf.ProductID, "on_sale"); err != nil {
			t.Fatalf("上架: %v", err)
		}
		price, err := testkit.RoundPrice2("40.00", s.region[fx.CustomerA.RegionID], s.quality[1])
		if err != nil {
			t.Fatalf("重算价: %v", err)
		}
		items := []testkit.OrderItemInput{{SkuID: pf.Skus[0].SKUID, Qty: 1, SnapshotPrice: price}}
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, items, nil, nil,
			"e2e e10 moq "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		m := testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusBadRequest, Code: 40003, Message: "minimum order quantity not met",
		})
		if details, _ := m["details"].([]any); len(details) == 0 {
			t.Fatal("起订量不足须回带不满足行 details")
		}
	})

	// ⑯ 产品非在售：REST 面只断言 code=40900 且无 details（文案由 gRPC 承载，不保证透传）。
	t.Run("e10_16_product_not_on_sale", func(t *testing.T) {
		items := s.itemsFor(t, s.res.draft, fx.CustomerA.RegionID)
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, items, nil, nil,
			"e2e e10 offsale "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		m := testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		if _, ok := m["details"]; ok {
			t.Fatal("⑯ 不得带 details")
		}
	})

	// ⑰ 订单明细超百行 400。
	t.Run("e10_17_too_many_items", func(t *testing.T) {
		base := s.itemsFor(t, s.res.product, fx.CustomerA.RegionID)
		items := make([]testkit.OrderItemInput, 0, 101)
		for i := 0; i < 101; i++ {
			items = append(items, base[0])
		}
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, items, nil, nil,
			"e2e e10 items "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusBadRequest, Code: 40001, Message: "order items cannot exceed 100",
		})
	})

	// ⑱ 口令强度（注册与员工创建两处登记同义文案）。
	t.Run("e10_18_password_strength", func(t *testing.T) {
		resp := s.registerRaw(t, strings.ToLower(s.f.Email("e10weak")), "short", roleCustomer, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusBadRequest, Code: 40001,
			MessageAnyOf: []string{
				"password too weak: 10-128 characters containing letters and digits",
				"password must be 10-128 characters and contain letters and digits",
			},
		})
		empBody := map[string]any{
			"email": strings.ToLower(s.f.Email("e10weakemp")), "password": "short",
			"name": "E2E Weak", "employee_no": s.f.EmployeeNo(), "role": roleInspector,
			"language": "zh", "region_id": 1, "country": "CN",
		}
		resp = s.do(t, fx.SeniorAdmin, http.MethodPost, "/api/v1/admin/employees", empBody, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusBadRequest, Code: 40001,
			MessageAnyOf: []string{
				"password too weak: 10-128 characters containing letters and digits",
				"password must be 10-128 characters and contain letters and digits",
			},
		})
	})

	// ⑲ notify WS 握手无绑定销售 403（客户 D）。
	t.Run("e10_19_ws_no_sales", func(t *testing.T) {
		status, body, err := testkit.WSHandshakeRejection(ctx, kit.Cfg.WSURL, fx.CustomerD.AccessTokenValue())
		if err != nil {
			t.Fatalf("WS 握手: %v", err)
		}
		expectWSHandshakeError(t, status, body, testkit.ErrorWant{
			HTTP: http.StatusForbidden, Code: 40300, Message: "no sales assigned yet, please wait for assignment",
		})
	})

	// ④ / ⑩ / ⑬ 的归属与证据来源。
	t.Run("other_profile_and_integration", func(t *testing.T) {
		if err := kit.BindBlocked("E2E-CT-H-E10-4", http.MethodPost, "/api/v1/orders/{id}/shipment",
			"./timetravel", "E10④ 出运重放 409 `order already shipped` 须 SHIPPED 后重放（阶段 12）"); err != nil {
			t.Fatalf("BindBlocked: %v", err)
		}
		if err := kit.BindBlocked("E2E-CT-H-E10-13", http.MethodPost, "/api/v1/auth/login",
			"./disruptive", "E10⑬ 登录 IP 锁 429 触发即锁共享 IP 900s，排全部套件末尾并单独登记消耗（阶段 12）"); err != nil {
			t.Fatalf("BindBlocked: %v", err)
		}
		// ⑩ 黑盒无法稳定构造（须 ConfirmPay 在飞时取消）→ 证据来源 INTEGRATION，
		// 由 order 集成版 TestCancel_PaymentRace 承接（断言 409、E10⑩ 精确 message 与订单不落终态）。
		// 随轮按**当前 commit** 核验直接证据（命令、退出码、逐包口径计数、点名用例确有 pass 事件），
		// 再登记承接用例与证据位置；不硬编码 commit 与计数（纪律 9）。
		run := directEvidenceGroup(t, kit, "order-integration", "TestCancel_PaymentRace")
		if err := kit.SaveState(testkit.StateCurrent, "e10_10_integration", "E10⑩", map[string]any{
			"result":             "cancel blocked while payment in flight (409)",
			"source":             "INTEGRATION",
			"test":               "TestCancel_PaymentRace",
			"group":              "services/order-svc/internal/integration",
			"evidence":           run.Log,
			"evidence_commit":    kit.Header.Commit,
			"evidence_cmd":       directGroupCmd["order-integration"],
			"top_level_pass":     run.PassCnt,
			"services_unchanged": true,
			"note":               "同 commit 直接证据由 make e2e-rpc-evidence 逐轮重取并经 directEvidenceGroup 核验；CI integration-test job 仍 NOT_RUN",
		}); err != nil {
			t.Fatalf("登记 E10⑩ 集成证据: %v", err)
		}
	})

	// ① 每日上限：取后台序列结果（前 10 次 204，第 11 次 429 + 登记文案）。
	t.Run("e10_1_daily_limit", func(t *testing.T) {
		select {
		case res := <-dailyCh:
			if res.err != nil {
				t.Fatalf("日配额序列: %v", res.err)
			}
			if len(res.statuses) < 11 {
				t.Fatalf("日配额序列须 11 次发送, got %d", len(res.statuses))
			}
			for i := 0; i < 10; i++ {
				if res.statuses[i] != http.StatusNoContent {
					t.Fatalf("第 %d 次发送应 204, got %d", i+1, res.statuses[i])
				}
			}
			if res.statuses[10] != http.StatusTooManyRequests {
				t.Fatalf("第 11 次发送应 429, got %d", res.statuses[10])
			}
			if res.messages[10] != "daily send limit reached" {
				t.Fatalf("E10① 每日上限文案不符（长度=%d）", len(res.messages[10]))
			}
		case <-time.After(15 * time.Minute):
			t.Fatal("日配额序列超时（预算 15 分钟）")
		}
	})
}
