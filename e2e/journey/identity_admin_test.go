package journey

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.1 IDN-007（账号生命周期/归属）。与 identity_test.go 同域，因 800 行文件上限拆分（裁定 S7-R4）；
// IDN-008（字段集/入参校验）在 identity_fields_test.go。作用对象均为本轮身份，不动引导账号。

var oneTimePwdRe = regexp.MustCompile(`one-time password is: ([A-Za-z0-9]+)`)

// issueRegisterOTP 给 email 发一次注册 OTP 并从 Mailpit 取回验证码（占用一次注册 OTP 预算）。
func issueRegisterOTP(t *testing.T, ctx context.Context, kit *testkit.Kit, email string) string {
	t.Helper()
	if err := kit.Budget.AcquireOTP(email, kit.RunID, testkit.OTPRegistration); err != nil {
		t.Fatalf("OTP 闸门: %v", err)
	}
	otpBody, _ := json.Marshal(map[string]string{"email": email})
	otpResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/otp/send", Body: otpBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("OTP 发送: %v", err)
	}
	testkit.ExpectStatus(t, otpResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, otpResp)
	if err := kit.Budget.RecordOTPSendCompleted(email); err != nil {
		t.Fatalf("校正 OTP 完成时刻: %v", err)
	}
	mailpit := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
	msg, err := mailpit.WaitForMessage(ctx, kit.RunID, email, "Your verification code", testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("取 OTP 邮件: %v", err)
	}
	code, ok := testkit.ExtractOTP(msg.Text)
	if !ok {
		t.Fatalf("提取 OTP")
	}
	return code
}

// registerPendingSupplier 注册供应商（pending_review），返回 email/password/userID，不审核。
func registerPendingSupplier(t *testing.T, ctx context.Context, kit *testkit.Kit, f *testkit.Factory, label string) (email, password, userID string) {
	t.Helper()
	email = strings.ToLower(f.Email(label))
	password = f.Password()
	key, err := testkit.GenerateRSAKey(2048)
	if err != nil {
		t.Fatalf("生成 RSA: %v", err)
	}
	pubPEM, err := testkit.PublicKeySPKIPEM(&key.PublicKey)
	if err != nil {
		t.Fatalf("导出公钥: %v", err)
	}
	code := issueRegisterOTP(t, ctx, kit, email)
	nonceID, nonce := getChallenge(t, ctx, kit)
	sig, err := testkit.PoPSign(key, email, pubPEM, nonce)
	if err != nil {
		t.Fatalf("PoP: %v", err)
	}
	regBody, _ := json.Marshal(map[string]any{
		"email": email, "password": password, "name": "E2E " + label,
		"country": f.Country(), "region_id": f.Region(), "language": f.Language(),
		"public_key_pem": pubPEM, "role": "supplier", "code": code, "nonce_id": nonceID, "pop_signature": sig,
	})
	resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/register", Body: regBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("供应商注册: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusCreated)
	var out struct {
		UserID string `json:"user_id"`
		Status string `json:"status"`
	}
	testkit.DecodeJSON(t, resp, &out)
	if out.Status != "pending_review" {
		t.Fatalf("供应商注册状态 = %q, want pending_review", out.Status)
	}
	kit.RegisterRoundSupplier(out.UserID) // 本地裸注册路径不经 testkit 登记点；轮末置 disabled
	return email, password, out.UserID
}

// loginRaw 以邮箱口令登录，返回 access/refresh 与 must_change_password；status 为最终结果：
// 登录非 200 回登录状态码，登录 200 但 Me 探针 4 次均非 200 回最后一次探针的真实状态码。
func loginRaw(t *testing.T, ctx context.Context, kit *testkit.Kit, email, password string) (access, refresh string, mustChange bool, status int) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	// 宿主时钟回拨（环境问题②）可能使 RevokeAll 后重登 token 出生即吊销，以 Me 探针 + 有界重试鲁棒处理。
	var lastProbe int // 循环体必经 Me 探针，返回前必有赋值
	for attempt := 0; attempt < 4; attempt++ {
		resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/auth/login", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}},
		})
		if err != nil {
			t.Fatalf("登录: %v", err)
		}
		if resp.Status != http.StatusOK {
			// 刚 RevokeAll 后宿主时钟回拨：重登请求的墙钟时刻早于 revoked_at，服务端按「签发与吊销交错」
			// fail-closed 回 401（不计登录失败计数）。跨秒后重试（环境问题②）；其它状态码原样返回。
			if resp.Status == http.StatusUnauthorized && attempt < 3 {
				testkit.WaitNextSecond()
				continue
			}
			return "", "", false, resp.Status
		}
		access, refresh, err = testkit.DecodeTokens(resp)
		if err != nil {
			t.Fatalf("解码 token: %v", err)
		}
		var v struct {
			MustChangePassword bool `json:"must_change_password"`
		}
		testkit.DecodeJSON(t, resp, &v)
		meResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/users/me",
			Header: http.Header{"Authorization": []string{"Bearer " + access}},
		})
		if err != nil {
			t.Fatalf("登录探针: %v", err)
		}
		if meResp.Status == http.StatusOK {
			return access, refresh, v.MustChangePassword, http.StatusOK
		}
		lastProbe = meResp.Status
		testkit.WaitNextSecond() // 跨过当前秒后重登再探（有界等待至跨秒，不用固定 sleep；裁定 R7）
	}
	// 登录 4 次均 200 而 Me 探针始终非 200：回最后一次探针的真实状态，供调用方归因（不写死 401）。
	return "", "", false, lastProbe
}

// loginErrorRaw 以邮箱口令登录并返回原始响应（不重试、不解码 token），供登录负向断言使用：
// 403 等错误体须按纪律 4 校验 HTTP/code/message，不能只看状态码。
func loginErrorRaw(t *testing.T, ctx context.Context, kit *testkit.Kit, email, password string) *testkit.RawResponse {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/login", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("登录: %v", err)
	}
	return resp
}

// wsHandshakeStatus 以指定 token 直连 WS，返回握手 HTTP 状态（成功 101）。token 只进拨号 query，
// 拨号失败信息不含 query（纪律 5：token 不进日志/证据）。
func wsHandshakeStatus(t *testing.T, kit *testkit.Kit, access string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	status, err := testkit.WSHandshakeStatus(ctx, kit.Cfg.WSURL, access)
	if err != nil {
		t.Fatalf("WS 握手: %v", err)
	}
	return status
}

// TestJourney_IDN007 账号生命周期与归属：①员工编辑/禁用/启用/重置口令 ②供应商 reject/启用/标签
// ③销售换绑/本人改名 ④自动分配三档（U8/U16/U17/U18/U19/U20）。
func TestJourney_IDN007(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	fx := mustFullFixture(t, kit)
	f := mustFactory(t, kit)
	sa := fx.SeniorAdmin
	admin := fx.Admin

	// ① 员工编辑 / 禁用 / 启用 / 重置口令。
	t.Run("employee_edit_disable_reset", func(t *testing.T) {
		emp, err := testkit.CreateEmployee(ctx, kit, sa, f, "sales", "idn7emp", testkit.IdentitySpec{Language: "zh"})
		if err != nil {
			t.Fatalf("创建员工: %v", err)
		}
		// 编辑 name/language（不吊销）。
		newName := "E2E idn7 renamed"
		editBody, _ := json.Marshal(map[string]any{"name": newName, "language": "fr"})
		editResp, err := sa.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPut, Path: "/api/v1/admin/employees/" + emp.UserID, Body: editBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: emp.UserID,
		})
		if err != nil {
			t.Fatalf("编辑员工: %v", err)
		}
		testkit.ExpectStatus(t, editResp, http.StatusOK)
		if me, err := emp.Me(ctx); err != nil || me.Name != newName || me.Language != "fr" {
			t.Fatalf("编辑 name/language 后会话应仍有效且字段生效: %v", err)
		}
		// 编辑 role → 先 RevokeAll，旧会话失效 + 审计 role_changed。
		roleBody, _ := json.Marshal(map[string]any{"role": "inspector"})
		roleResp, err := sa.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPut, Path: "/api/v1/admin/employees/" + emp.UserID, Body: roleBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: emp.UserID,
		})
		if err != nil {
			t.Fatalf("改角色: %v", err)
		}
		testkit.ExpectStatus(t, roleResp, http.StatusOK)
		if roleEmp, err := testkit.GetEmployee(ctx, sa, emp.UserID); err != nil || roleEmp.Role != "inspector" {
			// 只打印被断言的字段：EmployeeView 含原始邮箱，失败输出不得带出（总述 §7 脱敏负向）。
			gotRole := ""
			if roleEmp != nil {
				gotRole = roleEmp.Role
			}
			t.Fatalf("改角色后员工 role 未生效: role=%q err=%v", gotRole, err)
		}
		meResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/users/me",
			Header: http.Header{"Authorization": []string{"Bearer " + emp.AccessTokenValue()}},
		})
		if err != nil {
			t.Fatalf("改角色后旧 access: %v", err)
		}
		testkit.ExpectError(t, meResp, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100, Message: "token has been revoked"})
		// 审计 role_changed：L17 四字段齐查，按本次编辑请求注入的 trace 精确归因（同一员工在本用例内还有
		// 其它审计行，只靠 action+resource 会被更早/更晚的行满足）。
		if err := kit.VerifyL18Audit(ctx, "role_changed 审计", emp.UserID, map[string]string{
			"service": "user-svc", "action": "role_changed", "resource": "user:" + emp.UserID,
			"result": "success", "trace_id": roleResp.RequestTraceID,
		}, time.Now().Add(-5*time.Minute), "success"); err != nil {
			t.Fatalf("role_changed 审计未命中: %v", err)
		}

		// 改 region_id 同样先 RevokeAll；审计落 staff_manage——仅 role 实际变更才落 role_changed
		//（2026-12-21 裁定，需求 U18 与计划 7.1 IDN-007① 原文已同步）。
		regAccess, _, _, regSt := loginRaw(t, ctx, kit, emp.Email, emp.PasswordValue())
		if regSt != http.StatusOK {
			t.Fatalf("改 region 前重登: %d", regSt)
		}
		// 目标 region 须与当前值不同：员工初始 region 随机取 1–9，同值提交按幂等处理（不吊销、不落审计），
		// 下面的「旧会话失效 + staff_manage」断言会落空。
		newRegion := 2
		if emp.RegionID == newRegion {
			newRegion = 3
		}
		regionBody, _ := json.Marshal(map[string]any{"region_id": newRegion})
		regionResp, err := sa.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPut, Path: "/api/v1/admin/employees/" + emp.UserID, Body: regionBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: emp.UserID,
		})
		if err != nil {
			t.Fatalf("改 region: %v", err)
		}
		testkit.ExpectStatus(t, regionResp, http.StatusOK)
		if regionEmp, err := testkit.GetEmployee(ctx, sa, emp.UserID); err != nil || regionEmp.RegionID != newRegion {
			// 同上：只打印 region_id，不整结构体输出（含原始邮箱）。
			gotRegion := 0
			if regionEmp != nil {
				gotRegion = regionEmp.RegionID
			}
			t.Fatalf("改 region 后员工 region_id 未生效: region_id=%d want=%d err=%v", gotRegion, newRegion, err)
		}
		meRegResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/users/me",
			Header: http.Header{"Authorization": []string{"Bearer " + regAccess}},
		})
		if err != nil {
			t.Fatalf("改 region 后旧 access: %v", err)
		}
		testkit.ExpectError(t, meRegResp, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100, Message: "token has been revoked"})
		// region 变更落 staff_manage 审计：按本次请求的 trace 精确归因（纪律 3）。
		if _, err := kit.WaitAuditLog(ctx, "region 变更 staff_manage 审计", emp.UserID, map[string]string{
			"service": "user-svc", "action": "staff_manage", "resource": "user:" + emp.UserID,
			"result": "success", "trace_id": regionResp.RequestTraceID,
		}, time.Now().Add(-5*time.Minute), 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("region 变更 staff_manage 审计未命中: %v", err)
		}
		// 同一请求不得落 role_changed。两种审计是服务端互斥分支：正向行（staff_manage）已可见后再查同 trace
		// 的 role_changed，才不会被审计入 ES 的延迟误导。
		if docs, err := kit.ESAuditSearch(ctx, map[string]string{
			"service": "user-svc", "action": "role_changed", "trace_id": regionResp.RequestTraceID,
		}, time.Time{}, 10); err != nil || len(docs) != 0 {
			t.Fatalf("仅 region_id 变更不得落 role_changed: hits=%d err=%v", len(docs), err)
		}
		// 重登取新鲜 token，供后续重置/禁用断言。
		regAccess2, _, _, regSt2 := loginRaw(t, ctx, kit, emp.Email, emp.PasswordValue())
		if regSt2 != http.StatusOK {
			t.Fatalf("改 region 后重登: %d", regSt2)
		}
		if err := emp.SetAccessToken(regAccess2); err != nil {
			t.Fatalf("装配 token: %v", err)
		}
		preResetAccess := emp.AccessTokenValue()

		// SA 重置口令 → 204，Mailpit 收一次性口令，取回以重建可控凭据。
		resetResp, err := sa.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees/" + emp.UserID + "/reset-password", BusinessID: emp.UserID,
		})
		if err != nil {
			t.Fatalf("重置口令: %v", err)
		}
		testkit.ExpectStatus(t, resetResp, http.StatusNoContent)
		testkit.ExpectNoBody(t, resetResp)
		// 重置口令 RevokeAll → 重置前的旧会话失效（U18b）。
		mePreReset, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/users/me",
			Header: http.Header{"Authorization": []string{"Bearer " + preResetAccess}},
		})
		if err != nil {
			t.Fatalf("重置后旧 access: %v", err)
		}
		testkit.ExpectError(t, mePreReset, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100, Message: "token has been revoked"})
		mailpit := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
		msg, err := mailpit.WaitForMessage(ctx, kit.RunID, emp.Email, "Your one-time password", testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("取一次性口令邮件: %v", err)
		}
		m := oneTimePwdRe.FindStringSubmatch(msg.Text)
		if len(m) < 2 {
			t.Fatalf("一次性口令邮件未提取到口令")
		}
		oneTimePwd := m[1]
		access, _, mustChange, status := loginRaw(t, ctx, kit, emp.Email, oneTimePwd)
		if status != http.StatusOK || !mustChange {
			t.Fatalf("一次性口令登录应 must_change=1: status=%d mustChange=%v", status, mustChange)
		}
		// 改密到可控工作口令。
		workingPwd := f.Password()
		changeBody, _ := json.Marshal(map[string]string{"old_password": oneTimePwd, "new_password": workingPwd})
		changeResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/auth/change-password", Body: changeBody,
			Header: http.Header{"Content-Type": []string{"application/json"}, "Authorization": []string{"Bearer " + access}},
		})
		if err != nil {
			t.Fatalf("改密: %v", err)
		}
		testkit.ExpectStatus(t, changeResp, http.StatusNoContent)
		testkit.ExpectNoBody(t, changeResp)
		// 改密 RevokeAll 落秒 T：等客户端时钟跨过当前秒再重登（裁定 R7，不用固定 sleep）。
		testkit.WaitNextSecond()
		access, _, _, status = loginRaw(t, ctx, kit, emp.Email, workingPwd)
		if status != http.StatusOK {
			t.Fatalf("改密后重登: %d", status)
		}

		// 禁用 → 旧 access REST 401 / WS 握手 401 / 登录 403（E10⑧）。
		disBody, _ := json.Marshal(map[string]string{"status": "disabled"})
		disResp, err := sa.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees/" + emp.UserID + "/status", Body: disBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: emp.UserID,
		})
		if err != nil {
			t.Fatalf("禁用: %v", err)
		}
		testkit.ExpectStatus(t, disResp, http.StatusOK)
		var disView struct {
			DisabledAt *string `json:"disabled_at"`
		}
		testkit.DecodeJSON(t, disResp, &disView)
		if disView.DisabledAt == nil {
			t.Fatalf("禁用响应 disabled_at 应非空")
		}
		meResp, err = kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/users/me",
			Header: http.Header{"Authorization": []string{"Bearer " + access}},
		})
		if err != nil {
			t.Fatalf("禁用后旧 access: %v", err)
		}
		testkit.ExpectError(t, meResp, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100, Message: "token has been revoked"})
		if wsStatus := wsHandshakeStatus(t, kit, access); wsStatus != http.StatusUnauthorized {
			t.Fatalf("禁用后 WS 握手应 401, got %d", wsStatus)
		}
		// 禁用后登录 403：按纪律 4 校验错误信封（HTTP/code/message 锁 E10⑧），不只看状态码。
		testkit.ExpectError(t, loginErrorRaw(t, ctx, kit, emp.Email, workingPwd), testkit.ErrorWant{
			HTTP: http.StatusForbidden, Code: 40300, Message: "account is disabled, please contact your administrator"})
		// 启用 → disabled_at=NULL，可重登。
		enBody, _ := json.Marshal(map[string]string{"status": "active"})
		enResp, err := sa.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees/" + emp.UserID + "/status", Body: enBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: emp.UserID,
		})
		if err != nil {
			t.Fatalf("启用: %v", err)
		}
		testkit.ExpectStatus(t, enResp, http.StatusOK)
		var enView struct {
			DisabledAt *string `json:"disabled_at"`
		}
		testkit.DecodeJSON(t, enResp, &enView)
		if enView.DisabledAt != nil {
			t.Fatalf("启用后 disabled_at 应为 NULL")
		}
		_, _, _, status = loginRaw(t, ctx, kit, emp.Email, workingPwd)
		if status != http.StatusOK {
			t.Fatalf("启用后重登应 200, got %d", status)
		}
	})

	// ② 供应商 reject（reason 必填）/ 启用 / pending_review 误走 /status / 标签幂等。
	t.Run("supplier_reject_enable_tags", func(t *testing.T) {
		email, password, supID := registerPendingSupplier(t, ctx, kit, f, "idn7sup")
		// 管理端详情读回 status：状态迁移须落到读取面，不能只凭写端点 204 与登录 403 间接推断。
		supplierStatus := func() string {
			t.Helper()
			detailResp, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/suppliers/" + supID, BusinessID: supID})
			if err != nil {
				t.Fatalf("供应商详情: %v", err)
			}
			testkit.ExpectStatus(t, detailResp, http.StatusOK)
			var detail struct {
				Status string `json:"status"`
			}
			testkit.DecodeJSON(t, detailResp, &detail)
			return detail.Status
		}
		if got := supplierStatus(); got != "pending_review" {
			t.Fatalf("注册后供应商详情 status = %q, want pending_review", got)
		}
		// reject 缺 reason → 400。
		noReason, _ := json.Marshal(map[string]string{})
		resp, err := admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + supID + "/reject", Body: noReason,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: supID,
		})
		if err != nil {
			t.Fatalf("reject 缺 reason: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		// reject 带 reason → disabled，#32，登录 403（E10⑧）。
		rejectBody, _ := json.Marshal(map[string]string{"reason": "e2e reject"})
		resp, err = admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + supID + "/reject", Body: rejectBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: supID,
		})
		if err != nil {
			t.Fatalf("reject: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
		testkit.ExpectNoBody(t, resp)
		if got := supplierStatus(); got != "disabled" {
			t.Fatalf("reject 后供应商详情 status = %q, want disabled", got)
		}
		if err := kit.VerifyL18Audit(ctx, "供应商审核拒绝审计", supID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "user-svc", "action": "supplier_review_rejected", "result": "rejected",
		}, time.Now().Add(-5*time.Minute), "rejected"); err != nil {
			t.Fatalf("supplier_review_rejected 审计未命中: %v", err)
		}
		// reject 后供应商禁用不可登录（403 E10⑧，错误信封齐查）；#32（收件人=供应商本人）在启用后
		// 连同启用 #32 一并断言。
		testkit.ExpectError(t, loginErrorRaw(t, ctx, kit, email, password), testkit.ErrorWant{
			HTTP: http.StatusForbidden, Code: 40300, Message: "account is disabled, please contact your administrator"})
		// 启用 → active，#32 + 审计 recovered_from_rejected。
		enBody, _ := json.Marshal(map[string]string{"status": "active"})
		resp, err = admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + supID + "/status", Body: enBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: supID,
		})
		if err != nil {
			t.Fatalf("供应商启用: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
		testkit.ExpectNoBody(t, resp)
		if got := supplierStatus(); got != "active" {
			t.Fatalf("启用后供应商详情 status = %q, want active", got)
		}
		// 审计 supplier_enabled / recovered_from_rejected：resource=supplier:<id>（本轮定位键）+ 附加 operator_id。
		supDocs, err := kit.WaitAuditLog(ctx, "recovered_from_rejected 审计", supID, map[string]string{
			"service": "user-svc", "action": "supplier_enabled", "result": "recovered_from_rejected",
			"resource": "supplier:" + supID,
		}, time.Now().Add(-5*time.Minute), 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("recovered_from_rejected 审计未命中: %v", err)
		}
		for i, d := range supDocs {
			if got, _ := d["operator_id"].(string); got != admin.UserID {
				t.Fatalf("supplier_enabled 审计[%d] operator_id = %q, want 操作者 %q", i, got, admin.UserID)
			}
		}
		if err := kit.RecordL18Retrieval(supDocs, "user-svc", "supplier_enabled", "recovered_from_rejected", map[string]string{
			"service": "user-svc", "action": "supplier_enabled", "result": "recovered_from_rejected", "resource": "supplier:" + supID,
		}); err != nil {
			t.Fatalf("登记 supplier_enabled: %v", err)
		}
		access, _, _, status := loginRaw(t, ctx, kit, email, password)
		if status != http.StatusOK {
			t.Fatalf("供应商启用后登录应 200, got %d", status)
		}
		supActor := supplierActorStub(kit, supID, email)
		if err := supActor.SetAccessToken(access); err != nil {
			t.Fatalf("装配供应商 access token: %v", err)
		}
		// reject 与 enable 各发一条 #32（收件人=供应商本人）；禁用期不可登录，启用后 inbox 应含 2 条。
		if _, err := testkit.WaitInbox(ctx, kit, supActor, "#32", supID, 2, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("#32 reject+enable 通知应共 2 条到供应商 inbox: %v", err)
		}
		// pending_review 误走 /status → 409（E10⑫）。
		_, _, pendingID := registerPendingSupplier(t, ctx, kit, f, "idn7sup2")
		resp, err = admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + pendingID + "/status", Body: enBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: pendingID,
		})
		if err != nil {
			t.Fatalf("pending_review 误走 /status: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{
			HTTP: http.StatusConflict, Code: 40900, Message: "account is under review; use the approve/reject endpoints",
		})
		// 标签 upsert（同品类覆盖）与删除幂等（U9）。
		upsertTag := func(quality int) (*testkit.RawResponse, []testkit.Tag) {
			body, _ := json.Marshal(map[string]any{"category": "glass", "quality_standard": quality})
			r, err := admin.Do(ctx, testkit.RequestSpec{
				Method: http.MethodPut, Path: "/api/v1/admin/suppliers/" + supID + "/tags", Body: body,
				Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: supID,
			})
			if err != nil {
				t.Fatalf("标签 upsert: %v", err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			var out struct {
				Tags []testkit.Tag `json:"tags"`
			}
			testkit.DecodeJSON(t, r, &out)
			return r, out.Tags
		}
		_, gotTags := upsertTag(3)
		assertTagsEqual(t, gotTags, []testkit.Tag{{Category: "glass", QualityStandard: 3}})
		_, gotTags = upsertTag(4)
		assertTagsEqual(t, gotTags, []testkit.Tag{{Category: "glass", QualityStandard: 4}})
		delResp, err := admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodDelete, Path: "/api/v1/admin/suppliers/" + supID + "/tags/glass", BusinessID: supID,
		})
		if err != nil {
			t.Fatalf("删除标签: %v", err)
		}
		testkit.ExpectStatus(t, delResp, http.StatusOK)
		var delTags struct {
			Tags []testkit.Tag `json:"tags"`
		}
		testkit.DecodeJSON(t, delResp, &delTags)
		assertTagsEqual(t, delTags.Tags, nil)
		if _, err := kit.WaitAuditLog(ctx, "首次删除标签审计正向标记", supID, map[string]string{
			"service": "user-svc", "trace_id": delResp.RequestTraceID,
		}, time.Time{}, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("首次删除标签审计未落库: %v", err)
		}
		delAgain, err := admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodDelete, Path: "/api/v1/admin/suppliers/" + supID + "/tags/glass", BusinessID: supID,
		})
		if err != nil {
			t.Fatalf("重复删除标签: %v", err)
		}
		testkit.ExpectStatus(t, delAgain, http.StatusOK)
		var againTags struct {
			Tags []testkit.Tag `json:"tags"`
		}
		testkit.DecodeJSON(t, delAgain, &againTags)
		assertTagsEqual(t, againTags.Tags, nil)
		if docs, err := kit.ESAuditSearch(ctx, map[string]string{"service": "user-svc", "trace_id": delAgain.RequestTraceID}, time.Time{}, 10); err != nil || len(docs) != 0 {
			t.Fatalf("幂等重复删除不应写审计: hits=%d err=%v", len(docs), err)
		}
	})

	// ③ 销售换绑（U17）与本人改名（U16）。
	t.Run("sales_rebind_rename", func(t *testing.T) {
		cust := fx.CustomerA
		before, err := testkit.GetCustomer(ctx, admin, cust.UserID)
		if err != nil {
			t.Fatalf("换绑前详情: %v", err)
		}
		// 销售无权换绑（U17 仅 A/SA）→ 403。
		resp, err := fx.SalesA.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPut, Path: "/api/v1/admin/customers/" + cust.UserID + "/sales",
			Body:   []byte(`{"sales_id":"` + fx.SalesB.UserID + `"}`),
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: cust.UserID,
		})
		if err != nil {
			t.Fatalf("销售换绑: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
		// 目标非 sales 角色 → 400。
		resp, err = admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPut, Path: "/api/v1/admin/customers/" + cust.UserID + "/sales",
			Body:   []byte(`{"sales_id":"` + fx.Inspector.UserID + `"}`),
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: cust.UserID,
		})
		if err != nil {
			t.Fatalf("非销售目标换绑: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		// 目标为已禁用 sales → 400（U17 目标须 active）。
		disSales, err := testkit.CreateEmployee(ctx, kit, sa, f, "sales", "idn7dissales", testkit.IdentitySpec{Language: "zh"})
		if err != nil {
			t.Fatalf("创建待禁用销售: %v", err)
		}
		disBody, _ := json.Marshal(map[string]string{"status": "disabled"})
		disResp, err := sa.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees/" + disSales.UserID + "/status", Body: disBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: disSales.UserID,
		})
		if err != nil {
			t.Fatalf("禁用销售: %v", err)
		}
		testkit.ExpectStatus(t, disResp, http.StatusOK)
		resp, err = admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPut, Path: "/api/v1/admin/customers/" + cust.UserID + "/sales",
			Body:   []byte(`{"sales_id":"` + disSales.UserID + `"}`),
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: cust.UserID,
		})
		if err != nil {
			t.Fatalf("禁用销售目标换绑: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		// 真实换绑 → sales_bound_at 刷新。
		toB, err := testkit.BindCustomerSales(ctx, admin, cust.UserID, fx.SalesB.UserID)
		if err != nil {
			t.Fatalf("换绑到乙: %v", err)
		}
		if toB.SalesID == nil || *toB.SalesID != fx.SalesB.UserID {
			t.Fatalf("换绑响应归属不符")
		}
		afterB, err := testkit.GetCustomer(ctx, admin, cust.UserID)
		if err != nil {
			t.Fatalf("换绑后详情: %v", err)
		}
		if afterB.SalesBoundAt == nil || strPtrEqual(before.SalesBoundAt, afterB.SalesBoundAt) {
			t.Fatalf("真实换绑未刷新 sales_bound_at")
		}
		// 先确认真实换绑的 sales_assign 审计已可检索（审计通道正向标记）。
		if _, err := kit.WaitAuditLog(ctx, "真实换绑审计正向标记", cust.UserID, map[string]string{
			"service": "user-svc", "action": "sales_assign", "resource": "user:" + cust.UserID,
		}, time.Now().Add(-5*time.Minute), 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("真实换绑审计未命中: %v", err)
		}
		// 同值幂等 → 不刷新 sales_bound_at、不写审计。
		sameResp, err := admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPut, Path: "/api/v1/admin/customers/" + cust.UserID + "/sales",
			Body:   []byte(`{"sales_id":"` + fx.SalesB.UserID + `"}`),
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: cust.UserID,
		})
		if err != nil {
			t.Fatalf("同值换绑: %v", err)
		}
		testkit.ExpectStatus(t, sameResp, http.StatusOK)
		afterSame, err := testkit.GetCustomer(ctx, admin, cust.UserID)
		if err != nil {
			t.Fatalf("同值换绑后详情: %v", err)
		}
		if !strPtrEqual(afterB.SalesBoundAt, afterSame.SalesBoundAt) {
			t.Fatalf("同值换绑刷新了 sales_bound_at")
		}
		if docs, err := kit.ESAuditSearch(ctx, map[string]string{
			"service": "user-svc", "trace_id": sameResp.RequestTraceID,
		}, time.Time{}, 10); err != nil || len(docs) != 0 {
			t.Fatalf("同值换绑不应写审计: hits=%d err=%v", len(docs), err)
		}
		// 本人改名（U16，全角色）。
		newName := "E2E idn7 self rename"
		renameBody, _ := json.Marshal(map[string]string{"name": newName})
		renameResp, err := cust.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPut, Path: "/api/v1/users/me/name", Body: renameBody,
			Header: http.Header{"Content-Type": []string{"application/json"}},
		})
		if err != nil {
			t.Fatalf("本人改名: %v", err)
		}
		testkit.ExpectStatus(t, renameResp, http.StatusOK)
		var renameView struct {
			Name string `json:"name"`
		}
		testkit.DecodeJSON(t, renameResp, &renameView)
		if renameView.Name != newName {
			t.Fatalf("本人改名未生效: %q", renameView.Name)
		}
	})

	// ④ 自动分配三档（U8）：精确匹配 / 英语回退 / 未分配。
	t.Run("auto_assign_three_tiers", func(t *testing.T) {
		// 精确匹配：lang=zh（销售甲 zh），不携工号 → 绑定到 zh 销售。
		custExact, resExact, err := testkit.RegisterCustomer(ctx, kit, f, "idn7exact", testkit.IdentitySpec{Language: "zh"}, "")
		if err != nil {
			t.Fatalf("精确匹配注册: %v", err)
		}
		if resExact.SalesID == "" {
			t.Fatalf("精确匹配应绑定销售")
		}
		exactSales, err := testkit.GetCustomer(ctx, admin, custExact.UserID)
		if err != nil || exactSales.SalesID == nil {
			t.Fatalf("精确匹配客户详情: %v", err)
		}
		assignedSales, err := testkit.GetEmployee(ctx, sa, *exactSales.SalesID)
		if err != nil || assignedSales.Language != "zh" {
			// 同上：只打印 language，不整结构体输出（含原始邮箱）。
			gotLang := ""
			if assignedSales != nil {
				gotLang = assignedSales.Language
			}
			t.Fatalf("精确匹配应分配给 zh 销售: language=%q err=%v", gotLang, err)
		}
		// 英语回退：建 en 销售，注册一个无 active 销售语言匹配的客户 → 回退 en 销售。
		enSales, err := testkit.CreateEmployee(ctx, kit, sa, f, "sales", "idn7ensales", testkit.IdentitySpec{Language: "en"})
		if err != nil {
			t.Fatalf("创建 en 销售: %v", err)
		}
		// 用例结束（含中途失败）必须禁用 en 销售，避免残留 active en 销售污染后续客户 D 构造。
		// 重登 SA 取新鲜 token（防时钟回拨使 token 出生即吊销）并有界重试，确保清理可靠。
		t.Cleanup(func() {
			rctx := context.Background()
			disBody, _ := json.Marshal(map[string]string{"status": "disabled"})
			for attempt := 0; attempt < 4; attempt++ {
				access, _, _, status := loginRaw(t, rctx, kit, sa.Email, sa.PasswordValue())
				if status == http.StatusOK {
					if serr := sa.SetAccessToken(access); serr != nil {
						t.Logf("装配 SA access token 失败（第 %d 次）: %v", attempt+1, serr)
					} else {
						r, err := sa.Do(rctx, testkit.RequestSpec{
							Method: http.MethodPost, Path: "/api/v1/admin/employees/" + enSales.UserID + "/status", Body: disBody,
							Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: enSales.UserID,
						})
						if err == nil && r.Status == http.StatusOK {
							return
						}
					}
				}
				testkit.WaitNextSecond() // 跨秒后重登再试（裁定 R7，不用固定 sleep）
			}
			t.Errorf("清理禁用 en 销售失败（重试 4 次）")
		})
		fallbackLang := pickFallbackLanguage(t, ctx, kit, sa) // 员工列表 SA 独占（U18）
		custFB, resFB, err := testkit.RegisterCustomer(ctx, kit, f, "idn7fb", testkit.IdentitySpec{Language: fallbackLang}, "")
		if err != nil {
			t.Fatalf("英语回退注册: %v", err)
		}
		if resFB.SalesID != enSales.UserID {
			t.Fatalf("英语回退应绑定 en 销售 %q, got %q", enSales.UserID, resFB.SalesID)
		}
		// 英语回退客户自身视角复核绑定（走真实外部入口，不只依赖注册响应）。
		meFB, merr := custFB.Me(ctx)
		if merr != nil {
			t.Fatalf("英语回退客户 me: %v", merr)
		}
		if meFB.SalesID == nil || *meFB.SalesID != enSales.UserID {
			t.Fatalf("英语回退客户 me 的 sales_id 应为 en 销售 %q, got %v", enSales.UserID, meFB.SalesID)
		}
		// 用例结束禁用 en 销售（避免影响后续自动分配）。
		disBody, _ := json.Marshal(map[string]string{"status": "disabled"})
		disResp, err := sa.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees/" + enSales.UserID + "/status", Body: disBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: enSales.UserID,
		})
		if err != nil {
			t.Fatalf("禁用 en 销售: %v", err)
		}
		testkit.ExpectStatus(t, disResp, http.StatusOK)
		// 未分配：客户 D（fixture 已构造无绑定）。
		meD, err := fx.CustomerD.Me(ctx)
		if err != nil {
			t.Fatalf("客户 D me: %v", err)
		}
		if meD.SalesID != nil && *meD.SalesID != "" {
			t.Fatalf("客户 D 应无绑定销售")
		}
		found, err := testkit.CustomerInUnassignedList(ctx, admin, fx.CustomerD.UserID)
		if err != nil || !found {
			t.Fatalf("客户 D 应在待分配清单: found=%v err=%v", found, err)
		}
	})
}

// supplierActorStub 构造一个仅用于读取 inbox 的供应商 Actor 句柄（设置 access token 后）。
func supplierActorStub(kit *testkit.Kit, userID, email string) *testkit.Actor {
	return testkit.NewActorStub(kit, userID, email, "supplier")
}

// pickFallbackLanguage 取一个当前无 active 销售使用且非 en 的白名单语言（英语回退构造用）。
func pickFallbackLanguage(t *testing.T, ctx context.Context, kit *testkit.Kit, admin *testkit.Actor) string {
	t.Helper()
	used := map[string]bool{}
	for page := 1; ; page++ {
		resp, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: fmt.Sprintf("/api/v1/admin/employees?role=sales&status=active&page=%d&page_size=100", page)})
		if err != nil {
			t.Fatalf("查 active 销售: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		var list struct {
			Items []struct {
				Language string `json:"language"`
			} `json:"items"`
			Total    int `json:"total"`
			PageSize int `json:"page_size"`
		}
		testkit.DecodeJSON(t, resp, &list)
		for _, it := range list.Items {
			used[it.Language] = true
		}
		if len(list.Items) == 0 || page*list.PageSize >= list.Total {
			break
		}
	}
	for _, l := range testkit.Languages {
		if l != "en" && !used[l] {
			return l
		}
	}
	t.Fatalf("无可用回退语言（全部被 active 销售占用）")
	return ""
}
