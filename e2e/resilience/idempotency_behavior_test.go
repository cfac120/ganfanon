package resilience

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// otpPwdRe 从 U18b 一次性口令邮件正文提取口令（"one-time password is: <pwd>"）。
var otpPwdRe = regexp.MustCompile(`one-time password is: (\S+)`)

// 第 11 类：§九⑧ 逐端点重放/并发行为结论（映射表单一事实源于 contract/idempotency_mapping_test.go，
// 本套件不重复建表，只逐端点给出行为终态）。子用例名为字面量 slug，供 contract 映射经 BindBehavior 引用、
// 覆盖报告对账 go test 结果派生结论。截止后/故障注入端点（qc/shipment/bl/production/progress/acceptance/
// select/stuck-finish/saga 与五死信 replay）在 contract 侧标 BLOCKED，不在本套件构造。
//
// 本文件：user-svc 端点。product/order/sourcing/notify 见同包其余文件。

func TestResilience_IdempotencyBehavior(t *testing.T) {
	s := newSetup(t)
	ctx, kit, obs := s.ctx, s.kit, s.obs
	admin, bootstrap := s.admin, s.bootstrap
	sales := s.sales(t, "rsb-sales")
	cust := s.customer(t, "rsb-cust", sales.EmployeeNo)

	// ① 唯一约束：建员工，重放同 email → 409，不新增行；换 email 保 employee_no → 409，不新增行。
	// 「不重复发事件与通知」为空要求：user-svc 的 5 个 outbox 事件（UserNameChanged / UserSupplierTagChanged /
	// UserSupplierChanged / UserSupplierRegistrationSubmitted / UserSupplierReviewCompleted）均无「员工创建」事件，
	// 建员工也不发通知（初始口令由请求体传入，一次性口令邮件只由 reset-password 端点下发）——
	// 核对：services/user-svc/internal/service/event.go:16-22、staff.go:242-246、store.go:227-229。
	t.Run("post_admin_employees", func(t *testing.T) {
		email := "rsb-emp-" + s.f.ClientMsgID() + "@e2e.invalid"
		empNo := s.f.EmployeeNo()
		body, _ := json.Marshal(map[string]any{
			"email": email, "password": s.f.Password(), "name": "rsb emp", "employee_no": empNo,
			"role": "inspector", "language": "en", "region_id": 1, "country": "CN",
		})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/employees", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}}
		r1, err := bootstrap.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusOK)
		r2, err := bootstrap.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		if cnt, err := obs.UserCountByEmail(ctx, email); err != nil || cnt != 1 {
			t.Fatalf("重放同 email 不得新增行: cnt=%d err=%v", cnt, err)
		}
		// users.employee_no 唯一：换 email 保 employee_no → 409（staff.go:245-246 ErrEmployeeNoDuplicate）。
		email2 := "rsb-emp2-" + s.f.ClientMsgID() + "@e2e.invalid"
		body2, _ := json.Marshal(map[string]any{
			"email": email2, "password": s.f.Password(), "name": "rsb emp2", "employee_no": empNo,
			"role": "inspector", "language": "en", "region_id": 1, "country": "CN",
		})
		r3, err := bootstrap.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/employees", Body: body2,
			Header: http.Header{"Content-Type": []string{"application/json"}}})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r3, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		if cnt, err := obs.UserCountByEmail(ctx, email2); err != nil || cnt != 0 {
			t.Fatalf("employee_no 冲突不得新增行: cnt=%d err=%v", cnt, err)
		}
	})

	// ② PUT 全量覆盖：编辑员工，同值重放 → 200 同值。
	t.Run("put_admin_employees_id", func(t *testing.T) {
		emp, err := testkit.CreateEmployee(ctx, kit, bootstrap, s.f, "inspector", "rsb-put", testkit.IdentitySpec{})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"name": "rsb renamed", "language": "en", "region_id": 2, "country": "US"})
		spec := testkit.RequestSpec{Method: http.MethodPut, Path: "/api/v1/admin/employees/" + emp.UserID, Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: emp.UserID}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := bootstrap.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		changedBody, _ := json.Marshal(map[string]any{"name": "rsb audit marker", "language": "en", "region_id": 2, "country": "US"})
		changedSpec := spec
		changedSpec.Body = changedBody
		positive, err := bootstrap.Do(ctx, changedSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, positive, http.StatusOK)
		restored, err := bootstrap.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, restored, http.StatusOK)
		s.expectNoAuditForReplay(t, emp.UserID, replay, positive)
		got, err := testkit.GetEmployee(ctx, bootstrap, emp.UserID)
		if err != nil {
			t.Fatalf("读回员工: %v", err)
		}
		if got.Name != "rsb renamed" || got.RegionID != 2 {
			// 不打整结构体（%+v 会带出未掩码邮箱，GC46 / L21）：只报判定字段。
			t.Fatalf("同值重放后读回不符: name=%q region_id=%d", got.Name, got.RegionID)
		}
	})

	// ② /status 覆盖：置 disabled 同值重放 → 200 同态。
	t.Run("post_admin_employees_id_status", func(t *testing.T) {
		emp, err := testkit.CreateEmployee(ctx, kit, bootstrap, s.f, "inspector", "rsb-st", testkit.IdentitySpec{})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"status": "disabled"})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/employees/" + emp.UserID + "/status", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: emp.UserID}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := bootstrap.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(map[string]string{"status": "active"})
		positive, err := bootstrap.Do(ctx, changedSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, positive, http.StatusOK)
		restored, err := bootstrap.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, restored, http.StatusOK)
		s.expectNoAuditForReplay(t, emp.UserID, replay, positive)
		if st, err := obs.UserStatusByID(ctx, emp.UserID); err != nil || st != "disabled" {
			t.Fatalf("同值 /status 重放后应 disabled: %q err=%v", st, err)
		}
	})

	// 声明例外：reset-password 以最后一次为准（U18b：服务端生成一次性口令经邮件下发，前一次立即失效）。
	t.Run("post_admin_employees_id_reset_password", func(t *testing.T) {
		emp, err := testkit.CreateEmployee(ctx, kit, bootstrap, s.f, "inspector", "rsb-rp", testkit.IdentitySpec{})
		if err != nil {
			t.Fatal(err)
		}
		mailpit := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
		const subject = "Your one-time password"
		reset := func() string {
			base, err := mailpit.SnapshotMessageIDs(ctx)
			if err != nil {
				t.Fatal(err)
			}
			r, err := bootstrap.Do(ctx, testkit.RequestSpec{Method: http.MethodPost,
				Path:   "/api/v1/admin/employees/" + emp.UserID + "/reset-password",
				Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: emp.UserID})
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusNoContent)
			testkit.ExpectNoBody(t, r)
			msg, err := mailpit.WaitForNewMessageTo(ctx, base, emp.Email, subject, testkit.AsyncConvergeBudget)
			if err != nil {
				t.Fatalf("取一次性口令邮件: %v", err)
			}
			m := otpPwdRe.FindStringSubmatch(msg.Text)
			if len(m) != 2 {
				t.Fatalf("邮件未提取到一次性口令")
			}
			return m[1]
		}
		pwd1 := reset()
		pwd2 := reset()
		login := func(pwd string) *testkit.RawResponse {
			body, _ := json.Marshal(map[string]string{"email": emp.Email, "password": pwd})
			r, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/login", Body: body,
				Header: http.Header{"Content-Type": []string{"application/json"}}})
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		if st := login(pwd2).Status; st != http.StatusOK {
			t.Fatalf("最后一次 reset 的一次性口令应可登录: %d", st)
		}
		if kit.Budget.RemainingNegativeLogin() <= 0 {
			t.Fatal("负向登录 IP 预算不足，停止发送旧口令登录")
		}
		oldLogin := login(pwd1)
		testkit.ExpectError(t, oldLogin, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100, Message: "incorrect email or password"})
		if err := kit.Budget.ConsumeNegativeLogin(); err != nil {
			t.Fatalf("登记旧口令登录 IP 预算: %v", err)
		}
		if err := kit.Budget.RecordLoginFail(emp.Email); err != nil {
			t.Fatalf("登记旧口令邮箱登录失败: %v", err)
		}
	})

	// ② 换绑覆盖：同值重放不刷新 sales_bound_at、不写审计。
	t.Run("put_admin_customers_id_sales", func(t *testing.T) {
		before, err := testkit.GetCustomer(ctx, admin, cust.UserID)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"sales_id": sales.UserID})
		spec := testkit.RequestSpec{Method: http.MethodPut, Path: "/api/v1/admin/customers/" + cust.UserID + "/sales", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: cust.UserID}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		after, err := testkit.GetCustomer(ctx, admin, cust.UserID)
		if err != nil {
			t.Fatal(err)
		}
		if after.SalesID == nil || *after.SalesID != sales.UserID {
			// 不打整结构体（%+v 会带出未掩码邮箱，GC46 / L21）：只报判定字段。
			t.Fatalf("换绑后 sales_id 不符: sales_id=%v", after.SalesID)
		}
		if before.SalesBoundAt != nil && after.SalesBoundAt != nil && *before.SalesBoundAt != *after.SalesBoundAt {
			t.Fatalf("同值换绑不得刷新 sales_bound_at: before=%v after=%v", *before.SalesBoundAt, *after.SalesBoundAt)
		}
		otherSales := s.sales(t, "rsb-sales-marker")
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(map[string]string{"sales_id": otherSales.UserID})
		positive, err := admin.Do(ctx, changedSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, positive, http.StatusOK)
		restored, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, restored, http.StatusOK)
		s.expectNoAuditForReplay(t, cust.UserID, replay, positive)
	})

	// ② PUT /users/me/name 覆盖。
	t.Run("put_users_me_name", func(t *testing.T) {
		body, _ := json.Marshal(map[string]string{"name": "rsb new name"})
		spec := testkit.RequestSpec{Method: http.MethodPut, Path: "/api/v1/users/me/name", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := cust.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(map[string]string{"name": "rsb name audit marker"})
		positive, err := cust.Do(ctx, changedSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, positive, http.StatusOK)
		restored, err := cust.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, restored, http.StatusOK)
		s.expectNoAuditForReplay(t, cust.UserID, replay, positive)
		me, err := cust.Me(ctx)
		if err != nil {
			t.Fatalf("读回本人: %v", err)
		}
		if me.Name != "rsb new name" {
			// 不打整结构体（%+v 会带出未掩码邮箱，GC46 / L21）：只报判定字段。
			t.Fatalf("同值改名重放后读回不符: name=%q", me.Name)
		}
	})

	// 声明：login 刻意非幂等——每次成功签发新 token 对。
	t.Run("post_auth_login", func(t *testing.T) {
		body, _ := json.Marshal(map[string]string{"email": cust.Email, "password": cust.PasswordValue()})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/login", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}}
		r1, err := kit.HTTP.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusOK)
		r2, err := kit.HTTP.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r2, http.StatusOK)
		// refresh token 随机必新；access token 同秒 iat 可同值，故以 refresh 判「新 token 对」。
		_, rf1, _ := testkit.DecodeTokens(r1)
		_, rf2, _ := testkit.DecodeTokens(r2)
		if rf1 == "" || rf1 == rf2 {
			t.Fatalf("login 刻意非幂等：两次应签发不同 refresh token")
		}
	})

	// 声明：logout 天然幂等——RevokeAll 重复无副作用（登出→重登→再登出均 204）。
	t.Run("post_auth_logout", func(t *testing.T) {
		lc := s.customer(t, "rsb-lo", sales.EmployeeNo)
		if err := lc.Logout(ctx); err != nil {
			t.Fatalf("首次登出: %v", err)
		}
		// 重登（新 token），再登出仍 204（RevokeAll 重复无副作用）。
		body, _ := json.Marshal(map[string]string{"email": lc.Email, "password": lc.PasswordValue()})
		lr, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/login", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, lr, http.StatusOK)
		at, _, _ := testkit.DecodeTokens(lr)
		if err := lc.SetAccessToken(at); err != nil {
			t.Fatal(err)
		}
		if err := lc.Logout(ctx); err != nil {
			t.Fatalf("再次登出应 204: %v", err)
		}
	})

	// 声明：change-password 天然幂等——旧口令失效后重放返 40001，不写第二份 hash。
	t.Run("post_auth_change_password", func(t *testing.T) {
		cc := s.customer(t, "rsb-cp", sales.EmployeeNo)
		old := cc.PasswordValue()
		newPwd := s.f.Password()
		body, _ := json.Marshal(map[string]string{"old_password": old, "new_password": newPwd})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/change-password", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}}
		r1, err := cc.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusNoContent)
		// 改密 RevokeAll 吊销旧 token；以新口令重登取有效 token 后再重放（跨秒避免同秒吊销）。
		testkit.WaitNextSecond()
		lbody, _ := json.Marshal(map[string]string{"email": cc.Email, "password": newPwd})
		lr, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/login", Body: lbody,
			Header: http.Header{"Content-Type": []string{"application/json"}}})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, lr, http.StatusOK)
		at, _, _ := testkit.DecodeTokens(lr)
		if err := cc.SetAccessToken(at); err != nil {
			t.Fatal(err)
		}
		// 重放同旧口令 → 40001（旧口令已失效，不写第二份 hash）。
		r2, err := cc.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		if err := kit.Budget.ConsumeChangePasswordFailure(cc.Email); err != nil {
			t.Fatalf("登记改密旧口令失败预算: %v", err)
		}
	})

	// ① register：users.email 唯一 + code/nonce 单次消费——同体重放不新增行。
	// 「不重复发事件与通知」为空要求（customer 注册）：user-svc 5 事件中仅供应商注册发
	// UserSupplierRegistrationSubmitted（#31），customer 注册不发事件也不发通知——
	// 核对：services/user-svc/internal/service/event.go:16-22、register.go:345-353。
	t.Run("post_auth_register", func(t *testing.T) {
		_, res, err := testkit.RegisterCustomer(ctx, kit, s.f, "rsb-reg", testkit.IdentitySpec{}, sales.EmployeeNo)
		if err != nil {
			t.Fatal(err)
		}
		// 同体（同 email/code/nonce/pop）重放：email 已存在或 nonce 已消费 → 非 201，不新增行。
		r2, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/register",
			Body: res.RawBody, Header: http.Header{"Content-Type": []string{"application/json"}}})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		// 按注册邮箱核对恰 1 行（经 user_id 反查邮箱）。
		email, err := obs.UserEmailByID(ctx, res.UserID)
		if err != nil {
			t.Fatal(err)
		}
		if cnt, err := obs.UserCountByEmail(ctx, email); err != nil || cnt != 1 {
			t.Fatalf("重放注册不得新增行: cnt=%d err=%v", cnt, err)
		}
	})

	// 声明：otp/send 限流非幂等——60s 冷却内第 2 次 → 429。
	t.Run("post_auth_otp_send", func(t *testing.T) {
		email := "rsb-otp-" + s.f.ClientMsgID() + "@e2e.invalid"
		if err := kit.Budget.AcquireOTP(email, kit.RunID, testkit.OTPRateLimitContract); err != nil {
			t.Fatalf("OTP 闸门: %v", err)
		}
		body, _ := json.Marshal(map[string]string{"email": email})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/otp/send", Body: body,
			Header:              http.Header{"Content-Type": []string{"application/json"}},
			DeclaredBusiness429: &testkit.Business429Case{Name: "TestResilience_IdempotencyBehavior"}}
		r1, err := kit.HTTP.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusNoContent)
		if err := kit.Budget.RecordOTPSendCompleted(email); err != nil {
			t.Fatalf("校正 OTP 实际发送完成时刻: %v", err)
		}
		// 60s 内第 2 次 → 429（业务限流，预期）。
		r2, err := kit.HTTP.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusTooManyRequests, Code: 42900, Message: "please try again later"})
	})

	// 声明：password-reset/otp/send 同 otp/send 冷却（须注册邮箱，非存在邮箱静默 204 不置冷却）。
	t.Run("post_auth_password_reset_otp_send", func(t *testing.T) {
		rc := s.customer(t, "rsb-rotp", sales.EmployeeNo)
		email := rc.Email
		// 等注册 OTP 的 60s 冷却滚过（有界），使首次重置发送不被注册冷却拦截。
		if rem := kit.Budget.OTPCooldownRemaining(email); rem > 0 {
			time.Sleep(rem + time.Second)
		}
		if err := kit.Budget.AcquireOTP(email, kit.RunID, testkit.OTPRateLimitContract); err != nil {
			t.Fatalf("OTP 闸门: %v", err)
		}
		body, _ := json.Marshal(map[string]string{"email": email})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/password-reset/otp/send", Body: body,
			Header:              http.Header{"Content-Type": []string{"application/json"}},
			DeclaredBusiness429: &testkit.Business429Case{Name: "TestResilience_IdempotencyBehavior"}}
		r1, err := kit.HTTP.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusNoContent)
		if err := kit.Budget.RecordOTPSendCompleted(email); err != nil {
			t.Fatalf("校正 OTP 实际发送完成时刻: %v", err)
		}
		r2, err := kit.HTTP.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusTooManyRequests, Code: 42900, Message: "please try again later"})
	})

	// 声明：refresh 并发——同 token 齐射 N 次全 200 且 refresh_token 逐字相同（U24/J9/J10）。
	t.Run("post_auth_refresh", func(t *testing.T) {
		rc := s.customer(t, "rsb-rf", sales.EmployeeNo)
		origToken := rc.RefreshTokenValue()
		const n = 6
		results := s.fireSalvo(t, rc, "并发 refresh", rc.UserID, "user-svc", n, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
			return testkit.RefreshRaw(ctx, kit, origToken)
		})
		var firstRefresh string
		for i, r := range results {
			testkit.ExpectStatus(t, r, http.StatusOK)
			_, refresh, err := testkit.DecodeTokens(r)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				firstRefresh = refresh
			} else if refresh != firstRefresh {
				// 不打印 token 明文（GC46）：仅报下标与「不一致」事实。
				t.Fatalf("并发 refresh 应返回同一条 token: 第 %d 个响应与首个不一致", i)
			}
		}
		if firstRefresh == origToken {
			t.Fatalf("窗口内复用应沿链返回 rotation 后的同一条新 token，不得是原 token")
		}
	})

	// 其余端点行为探针分批挂同一顶层用例（子用例名为字面量 slug，供 contract BindBehavior 引用）。
	behaviorUser2(t, s)
	behaviorProduct(t, s)
	behaviorOrder(t, s)
	behaviorSourcingNotify(t, s)
}
