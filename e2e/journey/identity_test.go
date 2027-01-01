package journey

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.1 身份与证书（E2E-IDN-001..008）。作用对象均为本轮身份，不动引导账号（纪律 3）。
// 业务 oracle：4.1-user-svc U2/U6/U16–U24、4.3 CA2/CA3/CA9、E10。

// getChallenge 取注册/补发 PoP nonce（{nonce_id, nonce}）。
func getChallenge(t *testing.T, ctx context.Context, kit *testkit.Kit) (nonceID, nonce string) {
	t.Helper()
	resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/auth/challenge"})
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var m map[string]any
	testkit.DecodeJSON(t, resp, &m)
	testkit.ExpectExactKeys(t, m, "nonce_id", "nonce")
	nonceID, _ = m["nonce_id"].(string)
	nonce, _ = m["nonce"].(string)
	if nonceID == "" || nonce == "" {
		t.Fatalf("challenge 缺 nonce_id/nonce")
	}
	return nonceID, nonce
}

// rawRegisterPoP 以指定 RSA 私钥与签名构造发起注册（PoP 负向用）。tamper=true 时对错误消息签名
// （验签必失败）；否则正常 PoPSign。返回原始响应与归一化邮箱。
func rawRegisterPoP(t *testing.T, ctx context.Context, kit *testkit.Kit, f *testkit.Factory, label string, key *rsa.PrivateKey, tamper bool) (*testkit.RawResponse, string) {
	t.Helper()
	email := strings.ToLower(f.Email(label))
	pubPEM, err := testkit.PublicKeySPKIPEM(&key.PublicKey)
	if err != nil {
		t.Fatalf("导出公钥: %v", err)
	}
	if err := kit.Budget.AcquireOTP(email, kit.RunID, testkit.OTPRegistration); err != nil {
		t.Fatalf("注册 OTP 闸门: %v", err)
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
		t.Fatalf("取注册 OTP 邮件: %v", err)
	}
	code, ok := testkit.ExtractOTP(msg.Text)
	if !ok {
		t.Fatalf("OTP 邮件未提取到 6 位码")
	}
	nonceID, nonce := getChallenge(t, ctx, kit)
	var sig string
	if tamper {
		digest := testkit.PoPDigest(email, pubPEM, nonce+"tamper")
		s, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatalf("PoP 签名: %v", err)
		}
		sig = base64.StdEncoding.EncodeToString(s)
	} else {
		sig, err = testkit.PoPSign(key, email, pubPEM, nonce)
		if err != nil {
			t.Fatalf("PoP 签名: %v", err)
		}
	}
	regBody, _ := json.Marshal(map[string]any{
		"email": email, "password": f.Password(), "name": "E2E " + label,
		"country": f.Country(), "region_id": f.Region(), "language": f.Language(),
		"public_key_pem": pubPEM, "role": "customer", "code": code,
		"nonce_id": nonceID, "pop_signature": sig,
	})
	resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/register", Body: regBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("注册: %v", err)
	}
	return resp, email
}

// TestJourney_IDN001 客户 OTP+PoP 注册（含 PoP 负向）、真实 CA 证书、登录、me、
// refresh ≤60s 窗口复用返回同一条 token、logout 后 refresh 401（U2/U24）。
func TestJourney_IDN001(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	start := time.Now()
	obs := setupObservers(t, kit, ctx)
	f := mustFactory(t, kit)

	// 正向注册 + 真实 CA 证书 + 登录 + me。
	cust, res, err := testkit.RegisterCustomer(ctx, kit, f, "idn1ok", testkit.IdentitySpec{}, "")
	if err != nil {
		t.Fatalf("正向注册: %v", err)
	}
	if res.Status != http.StatusCreated || res.CertID == "" {
		t.Fatalf("注册响应不符: status=%d cert_id=%q", res.Status, res.CertID)
	}
	me, err := cust.Me(ctx)
	if err != nil {
		t.Fatalf("users/me: %v", err)
	}
	if me.CertStatus == nil || *me.CertStatus != "active" {
		t.Fatalf("证书未 active: %v", me.CertStatus)
	}

	// PoP 负向①：签名不符（2048 位密钥但对错误消息签名）→ 400 + 审计 pop_invalid，不落 users 行。
	key2048, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成 RSA: %v", err)
	}
	respBadSig, emailBadSig := rawRegisterPoP(t, ctx, kit, f, "idn1badsig", key2048, true)
	testkit.ExpectError(t, respBadSig, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	if exists, err := obs.UserExistsByEmail(ctx, emailBadSig); err != nil || exists {
		t.Fatalf("PoP 签名不符不应落 users 行: exists=%v err=%v", exists, err)
	}
	if certExists, err := obs.CertExistsByEmail(ctx, emailBadSig); err != nil || certExists {
		t.Fatalf("PoP 签名不符不应签发证书: exists=%v err=%v", certExists, err)
	}

	// PoP 负向②：公钥模长 <2048 → 400 + 审计 pop_invalid，不落 users 行、不签发证书。
	key1024, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("生成 1024 RSA: %v", err)
	}
	respShort, emailShort := rawRegisterPoP(t, ctx, kit, f, "idn1short", key1024, false)
	testkit.ExpectError(t, respShort, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	if exists, err := obs.UserExistsByEmail(ctx, emailShort); err != nil || exists {
		t.Fatalf("短密钥不应落 users 行: exists=%v err=%v", exists, err)
	}
	if certExists, err := obs.CertExistsByEmail(ctx, emailShort); err != nil || certExists {
		t.Fatalf("短密钥不应签发证书: exists=%v err=%v", certExists, err)
	}

	// 两条 PoP 负向各落一条审计 action=register result=pop_invalid（L18/L19）。该动作的审计主体是
	// 邮箱伪匿名标识（HMAC，测试侧不可复算）、resource 为 `-`，唯一可复现的本轮定位键是 trace_id
	//（审计 trace_id 与入站请求注入的 trace 同源 = RawResponse.RequestTraceID）。逐条按各自 trace 等待，
	// 不以 min=2 的条数凑数（纪律 3）。since 留 5min 余量：宿主时钟回拨（环境问题②）会使 audit ts
	// 短暂早于动作时刻。
	for _, neg := range []struct {
		what string
		resp *testkit.RawResponse
	}{{"PoP 签名不符", respBadSig}, {"公钥模长不足", respShort}} {
		if _, err := kit.WaitAuditLog(ctx, "PoP 负向审计 "+neg.what, neg.resp.RequestTraceID, map[string]string{
			"service": "user-svc", "action": "register", "result": "pop_invalid",
			"trace_id": neg.resp.RequestTraceID,
		}, start.Add(-5*time.Minute), 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("PoP 负向审计 pop_invalid 未命中（%s）: %v", neg.what, err)
		}
	}

	// refresh ≤60s 窗口复用：返回 replaced_by 指向的同一条 token，不新发（U24）。
	r1 := cust.RefreshTokenValue()
	respRef1, err := testkit.RefreshRaw(ctx, kit, r1)
	if err != nil {
		t.Fatalf("首次 refresh: %v", err)
	}
	testkit.ExpectStatus(t, respRef1, http.StatusOK)
	_, r2, err := testkit.DecodeTokens(respRef1)
	if err != nil || r2 == "" {
		t.Fatalf("首次 refresh 解码: %v", err)
	}
	respRef2, err := testkit.RefreshRaw(ctx, kit, r1) // 窗口内复用旧 token
	if err != nil {
		t.Fatalf("窗口内复用 refresh: %v", err)
	}
	testkit.ExpectStatus(t, respRef2, http.StatusOK)
	_, r2again, err := testkit.DecodeTokens(respRef2)
	if err != nil {
		t.Fatalf("复用 refresh 解码: %v", err)
	}
	if r2again != r2 {
		t.Fatalf("≤60s 复用未返回同一条 token（新发了第三条）")
	}

	// logout 后 refresh 401（RevokeAll，U6/U24）。
	if err := cust.Logout(ctx); err != nil {
		t.Fatalf("logout: %v", err)
	}
	respAfterLogout, err := testkit.RefreshRaw(ctx, kit, r2)
	if err != nil {
		t.Fatalf("logout 后 refresh: %v", err)
	}
	testkit.ExpectError(t, respAfterLogout, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100})
}

// TestJourney_IDN002 供应商 pending 登录 403（E10③）、approve、登录、标签写读；
// #31（全部 active admin/SA 收）/#32（供应商本人收，仅 inbox）。
func TestJourney_IDN002(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	fx := mustFullFixture(t, kit)
	bootstrap := fx.Bootstrap
	f := mustFactory(t, kit)

	tags := []testkit.Tag{{Category: "bone-china", QualityStandard: 1}, {Category: "porcelain", QualityStandard: 2}}
	sup, err := testkit.SetupSupplier(ctx, kit, bootstrap, f, "idn2sup", testkit.IdentitySpec{}, tags)
	if err != nil {
		t.Fatalf("供应商注册+审核+打标（内含 pending 登录 403 E10③）: %v", err)
	}
	if err := kit.VerifyL18Audit(ctx, "供应商注册提交审计", sup.UserID, map[string]string{
		"trace_id": sup.RegisterTraceID, "service": "user-svc", "action": "supplier_registration_submitted", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("supplier_registration_submitted 审计未命中: %v", err)
	}
	// 登录后 users/me 状态 active。
	me, err := sup.Me(ctx)
	if err != nil || me.Status != "active" {
		t.Fatalf("供应商审核后 me: %v status=%v", err, me.Status)
	}
	// 标签写读：管理端详情回带标签。
	resp, err := bootstrap.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/suppliers/" + sup.UserID, BusinessID: sup.UserID})
	if err != nil {
		t.Fatalf("供应商详情: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var detail struct {
		Tags []testkit.Tag `json:"tags"`
	}
	testkit.DecodeJSON(t, resp, &detail)
	assertTagsEqual(t, detail.Tags, tags)

	// #31：全部 active admin/SA 收（含本轮员工与引导管理员），ref_id=supplier_id，仅 inbox。
	for _, recipient := range []*testkit.Actor{bootstrap, fx.Admin, fx.SeniorAdmin, fx.DestructiveSA} {
		if _, err := testkit.WaitInbox(ctx, kit, recipient, "#31", sup.UserID, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("#31 未到 active admin/SA %s inbox: %v", recipient.UserID, err)
		}
	}
	// #32：供应商本人收审核结果，ref_id=supplier_id，仅 inbox。
	if _, err := testkit.WaitInbox(ctx, kit, sup, "#32", sup.UserID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#32 供应商审核结果通知未到供应商 inbox: %v", err)
	}
}

// TestJourney_IDN003 SA 创建员工、首登只能改密/登出/me（其余 409 E10⑨）、改密后恢复。
func TestJourney_IDN003(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	sa := mustBootstrap(t, kit)
	f := mustFactory(t, kit)

	email := strings.ToLower(f.Email("idn3emp"))
	initialPwd := f.Password()
	empNo := f.EmployeeNo()
	createBody, _ := json.Marshal(map[string]any{
		"email": email, "password": initialPwd, "name": "E2E idn3 emp", "employee_no": empNo,
		"role": "sales", "language": "zh", "region_id": 1, "country": "CN",
	})
	resp, err := sa.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/employees", Body: createBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("创建员工: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var created struct {
		UserID             string `json:"user_id"`
		MustChangePassword bool   `json:"must_change_password"`
	}
	testkit.DecodeJSON(t, resp, &created)
	if !created.MustChangePassword {
		t.Fatalf("创建员工 must_change_password != true")
	}
	kit.RegisterRoundSales(created.UserID) // 本地裸创建路径不经 testkit 登记点；轮末置 disabled

	// 首登（初始口令）→ must_change_password=true。
	loginBody, _ := json.Marshal(map[string]string{"email": email, "password": initialPwd})
	loginResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/login", Body: loginBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("员工首登: %v", err)
	}
	testkit.ExpectStatus(t, loginResp, http.StatusOK)
	access, refresh, err := testkit.DecodeTokens(loginResp)
	if err != nil {
		t.Fatalf("解码首登 token: %v", err)
	}
	var loginView struct {
		MustChangePassword bool `json:"must_change_password"`
	}
	testkit.DecodeJSON(t, loginResp, &loginView)
	if !loginView.MustChangePassword {
		t.Fatalf("首登响应 must_change_password != true")
	}
	authHeader := http.Header{"Authorization": []string{"Bearer " + access}}

	// me 允许（200）。
	meResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me", Header: authHeader})
	if err != nil {
		t.Fatalf("首登 me: %v", err)
	}
	testkit.ExpectStatus(t, meResp, http.StatusOK)
	// 其余端点一律 409 E10⑨（must_change_password 拦截）。取 user-svc 非白名单端点
	// PUT /users/me/name（拦截读权威 users 行，仅 user-svc 可执行，GC20；跨服务口径差见汇报）。
	blockedResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPut, Path: "/api/v1/users/me/name", Body: []byte(`{"name":"e2e blocked"}`),
		Header: http.Header{"Content-Type": []string{"application/json"}, "Authorization": []string{"Bearer " + access}},
	})
	if err != nil {
		t.Fatalf("首登访问受限端点: %v", err)
	}
	testkit.ExpectError(t, blockedResp, testkit.ErrorWant{
		HTTP: http.StatusConflict, Code: 40900, Message: "please change your initial password first",
	})

	// 登出允许且 204 无体，随后旧 refresh 失效；再重登完成改密。
	logoutResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/logout", Header: authHeader})
	if err != nil {
		t.Fatalf("首登登出: %v", err)
	}
	testkit.ExpectStatus(t, logoutResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, logoutResp)
	afterLogoutRefresh, err := testkit.RefreshRaw(ctx, kit, refresh)
	if err != nil {
		t.Fatalf("首登登出后 refresh: %v", err)
	}
	testkit.ExpectError(t, afterLogoutRefresh, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100})
	access, _, _, st := loginRaw(t, ctx, kit, email, initialPwd)
	if st != http.StatusOK {
		t.Fatalf("登出后以初始口令重登失败: %d", st)
	}

	// 改密（204）→ 重登 → 恢复全量访问。
	newPwd := f.Password()
	changeBody, _ := json.Marshal(map[string]string{"old_password": initialPwd, "new_password": newPwd})
	changeResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/change-password", Body: changeBody,
		Header: http.Header{"Content-Type": []string{"application/json"}, "Authorization": []string{"Bearer " + access}},
	})
	if err != nil {
		t.Fatalf("改密: %v", err)
	}
	testkit.ExpectStatus(t, changeResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, changeResp)
	// 改密 RevokeAll 落秒 T，等客户端时钟跨过当前秒再重登（GC37 含同秒 fail-closed）；有界等待至跨秒，
	// 不用固定 sleep——固定时长在宿主时钟回拨下不保证跨过服务端落秒的 revoked_at（裁定 R7）。
	testkit.WaitNextSecond()
	reloginBody, _ := json.Marshal(map[string]string{"email": email, "password": newPwd})
	reloginResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/login", Body: reloginBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("改密后重登: %v", err)
	}
	testkit.ExpectStatus(t, reloginResp, http.StatusOK)
	access2, _, err := testkit.DecodeTokens(reloginResp)
	if err != nil {
		t.Fatalf("解码重登 token: %v", err)
	}
	okResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPut, Path: "/api/v1/users/me/name", Body: []byte(`{"name":"e2e restored"}`),
		Header: http.Header{"Content-Type": []string{"application/json"}, "Authorization": []string{"Bearer " + access2}},
	})
	if err != nil {
		t.Fatalf("改密后访问: %v", err)
	}
	testkit.ExpectStatus(t, okResp, http.StatusOK)
}

// waitResetOTPCooldown 原子登记一次重置 OTP；60s 冷却未到期则有界等待（与注册 OTP 共用邮箱闸门）。
func waitResetOTPCooldown(t *testing.T, ctx context.Context, kit *testkit.Kit, email string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		err := kit.Budget.AcquireOTP(email, kit.RunID, testkit.OTPReset)
		if err == nil {
			return
		}
		rem := kit.Budget.OTPCooldownRemaining(email)
		if rem <= 0 {
			t.Fatalf("重置 OTP 日配额耗尽: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("等重置 OTP 冷却超时")
		}
		select {
		case <-ctx.Done():
			t.Fatalf("ctx: %v", ctx.Err())
		case <-time.After(rem + 100*time.Millisecond):
		}
	}
}

// TestJourney_IDN004 自助密码重置、重置后旧会话失效、OTP 单次消费（U6）。
func TestJourney_IDN004(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	f := mustFactory(t, kit)

	cust, _, err := testkit.RegisterCustomer(ctx, kit, f, "idn4cust", testkit.IdentitySpec{}, "")
	if err != nil {
		t.Fatalf("注册客户: %v", err)
	}
	oldAccess := cust.AccessTokenValue()
	oldRefresh := cust.RefreshTokenValue()

	// 重置 OTP 与注册 OTP 共用邮箱 60s 冷却，须距上次发送 ≥60s（有界等待）。
	waitResetOTPCooldown(t, ctx, kit, cust.Email)
	sendBody, _ := json.Marshal(map[string]string{"email": cust.Email})
	sendResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/password-reset/otp/send", Body: sendBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("重置 OTP 发送: %v", err)
	}
	testkit.ExpectStatus(t, sendResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, sendResp)
	if err := kit.Budget.RecordOTPSendCompleted(cust.Email); err != nil {
		t.Fatalf("校正直通重置 OTP 完成时刻: %v", err)
	}
	mailpit := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
	msg, err := mailpit.WaitForMessage(ctx, kit.RunID, cust.Email, "Your password reset code", testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("取重置 OTP 邮件: %v", err)
	}
	code, ok := testkit.ExtractOTP(msg.Text)
	if !ok {
		t.Fatalf("重置 OTP 邮件未提取到 6 位码")
	}

	// 自助重置（204）→ 落新 hash + RevokeAll。
	newPwd := f.Password()
	resetBody, _ := json.Marshal(map[string]string{"email": cust.Email, "code": code, "new_password": newPwd})
	resetResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/password-reset", Body: resetBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("自助重置: %v", err)
	}
	testkit.ExpectStatus(t, resetResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, resetResp)
	if err := kit.VerifyL18Audit(ctx, "自助密码重置审计", cust.UserID, map[string]string{
		"trace_id": resetResp.RequestTraceID, "service": "user-svc", "action": "password_reset", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("password_reset 审计未命中: %v", err)
	}

	// 旧会话失效：旧 access → 401，旧 refresh → 401。
	meResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/users/me",
		Header: http.Header{"Authorization": []string{"Bearer " + oldAccess}},
	})
	if err != nil {
		t.Fatalf("旧 access 访问: %v", err)
	}
	testkit.ExpectError(t, meResp, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100})
	refResp, err := testkit.RefreshRaw(ctx, kit, oldRefresh)
	if err != nil {
		t.Fatalf("旧 refresh: %v", err)
	}
	testkit.ExpectError(t, refResp, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100})

	// OTP 单次消费：同一 code 二次重置 → 400（U6 purpose=reset 校验通过即作废）。
	reuseBody, _ := json.Marshal(map[string]string{"email": cust.Email, "code": code, "new_password": f.Password()})
	reuseResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/password-reset", Body: reuseBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("二次重置: %v", err)
	}
	testkit.ExpectError(t, reuseResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})

	// 新口令可登录（正向对照，证明重置确实落新 hash）。
	loginBody, _ := json.Marshal(map[string]string{"email": cust.Email, "password": newPwd})
	loginResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/login", Body: loginBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("新口令登录: %v", err)
	}
	testkit.ExpectStatus(t, loginResp, http.StatusOK)
}

// TestJourney_IDN005 证书补发新 PoP、旧证吊销 superseded、管理端吊销幂等、调试验签 as-of 与有效期两支。
func TestJourney_IDN005(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	obs := setupObservers(t, kit, ctx)
	bootstrap := mustBootstrap(t, kit)
	f := mustFactory(t, kit)

	cust, res, err := testkit.RegisterCustomer(ctx, kit, f, "idn5cust", testkit.IdentitySpec{}, "")
	if err != nil {
		t.Fatalf("注册客户: %v", err)
	}
	oldCertID := res.CertID

	// 补发：新 RSA 密钥 + 新 PoP。
	newKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成新密钥: %v", err)
	}
	newPubPEM, err := testkit.PublicKeySPKIPEM(&newKey.PublicKey)
	if err != nil {
		t.Fatalf("导出新公钥: %v", err)
	}
	nonceID, nonce := getChallenge(t, ctx, kit)
	popSig, err := testkit.PoPSign(newKey, cust.Email, newPubPEM, nonce)
	if err != nil {
		t.Fatalf("补发 PoP: %v", err)
	}
	reissueBody, _ := json.Marshal(map[string]string{"public_key_pem": newPubPEM, "nonce_id": nonceID, "pop_signature": popSig})
	reissueResp, err := cust.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/users/me/certificate/reissue", Body: reissueBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("补发: %v", err)
	}
	testkit.ExpectStatus(t, reissueResp, http.StatusOK)
	var reissue struct {
		CertID string `json:"cert_id"`
	}
	testkit.DecodeJSON(t, reissueResp, &reissue)
	if reissue.CertID == "" || reissue.CertID == oldCertID {
		t.Fatalf("补发未返回新 cert_id: new=%q old=%q", reissue.CertID, oldCertID)
	}
	newCertID := reissue.CertID
	if err := kit.VerifyL18Audit(ctx, "证书补发审计", cust.UserID, map[string]string{
		"trace_id": reissueResp.RequestTraceID, "service": "user-svc", "action": "reissue_cert", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("reissue_cert 审计未命中: %v", err)
	}
	// 新证 active、旧证 revoked（reason=superseded），不回写新证状态（U4 守卫）。
	me, err := cust.Me(ctx)
	if err != nil || me.CertID == nil || *me.CertID != newCertID || me.CertStatus == nil || *me.CertStatus != "active" {
		t.Fatalf("补发后 me 证书不符: %v", err)
	}
	oldCert, found, err := obs.CertByID(ctx, oldCertID)
	if err != nil || !found {
		t.Fatalf("查旧证: %v found=%v", err, found)
	}
	if oldCert.Status != "revoked" || oldCert.Reason == nil || *oldCert.Reason != "superseded" {
		t.Fatalf("旧证未吊销 superseded: status=%q reason=%v", oldCert.Status, oldCert.Reason)
	}
	newCert, found, err := obs.CertByID(ctx, newCertID)
	if err != nil || !found || newCert.Status != "active" {
		t.Fatalf("新证应 active: %v found=%v", err, found)
	}

	// nonce_id 重放 → 400（GETDEL 单次消费）。
	replayResp, err := cust.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/users/me/certificate/reissue", Body: reissueBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("nonce 重放: %v", err)
	}
	testkit.ExpectError(t, replayResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})

	// 无证员工补发 → 400。
	emp, err := testkit.CreateEmployee(ctx, kit, bootstrap, f, "sales", "idn5emp", testkit.IdentitySpec{})
	if err != nil {
		t.Fatalf("创建员工: %v", err)
	}
	// 该员工是在岗销售且语言随机，用例结束（含中途失败）经 /status 禁用——同 IDN008 的 idn8sales。
	// 留在岗会占用一种白名单语言：fixture 构造无绑定客户 D 要求「存在未被 active 销售占用的非 en 语言」，
	// 12 种语言被历史轮次逐个占满后，所有依赖完整 fixture 的用例都会 BLOCKED（2026-12-24 RunID
	// s7r2c71c718d 即此转红；只读核查，冷门语言的在岗销售全部来自 idn5emp）。
	t.Cleanup(func() {
		disBody, _ := json.Marshal(map[string]string{"status": "disabled"})
		r, err := bootstrap.Do(context.Background(), testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/employees/" + emp.UserID + "/status", Body: disBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: emp.UserID,
		})
		status := 0
		if r != nil {
			status = r.Status
		}
		if err != nil || status != http.StatusOK {
			t.Errorf("清理禁用员工 idn5emp 失败: err=%v status=%d", err, status)
		}
	})
	empNonceID, empNonce := getChallenge(t, ctx, kit)
	// 密钥/PoP 中间步骤的错误不得吞掉——否则任意 400（含 PoP 非法导致的）都能让「无证员工」断言通过。
	empKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成员工 RSA: %v", err)
	}
	empPub, err := testkit.PublicKeySPKIPEM(&empKey.PublicKey)
	if err != nil {
		t.Fatalf("导出员工公钥: %v", err)
	}
	empSig, err := testkit.PoPSign(empKey, emp.Email, empPub, empNonce)
	if err != nil {
		t.Fatalf("员工 PoP 签名: %v", err)
	}
	empBody, _ := json.Marshal(map[string]string{"public_key_pem": empPub, "nonce_id": empNonceID, "pop_signature": empSig})
	empResp, err := emp.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/users/me/certificate/reissue", Body: empBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("员工补发: %v", err)
	}
	testkit.ExpectError(t, empResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})

	// 调试验签：对未吊销的新证构造签名，verify_at 有效期两支（CA2/CA3④，免等待）。
	docHash := fmt.Sprintf("%x", sha256.Sum256([]byte("e2e-idn5-document")))
	sig, err := testkit.ContractSign(newKey, docHash)
	if err != nil {
		t.Fatalf("合同签名: %v", err)
	}
	verify := func(verifyAt *time.Time) map[string]any {
		t.Helper()
		bodyMap := map[string]any{"cert_id": newCertID, "document_hash": docHash, "signature": sig}
		if verifyAt != nil {
			bodyMap["verify_at"] = verifyAt.UTC().Format(time.RFC3339)
		}
		body, _ := json.Marshal(bodyMap)
		resp, err := bootstrap.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/certificates/verify", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: newCertID,
		})
		if err != nil {
			t.Fatalf("调试验签: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		var m map[string]any
		testkit.DecodeJSON(t, resp, &m)
		return m
	}
	// 实时判定 → valid=true；通过时响应仅 {valid}（reason_code/message omitempty，U21 ② 封闭键集）。
	m := verify(nil)
	testkit.ExpectExactKeys(t, m, "valid")
	if m["valid"] != true {
		t.Fatalf("未吊销证书实时验签应 valid=true: %v", m)
	}
	// verify_at 晚于 not_after → cert_expired；不通过时响应为 {valid, reason_code, message}。
	afterExpiry := newCert.NotAfter.Add(24 * time.Hour)
	m = verify(&afterExpiry)
	testkit.ExpectExactKeys(t, m, "valid", "reason_code", "message")
	if m["valid"] != false || m["reason_code"] != "cert_expired" {
		t.Fatalf("超期 as-of 应 cert_expired: %v", m)
	}
	// verify_at 早于 not_before → cert_not_yet_valid。
	beforeValid := newCert.NotBefore.Add(-24 * time.Hour)
	m = verify(&beforeValid)
	testkit.ExpectExactKeys(t, m, "valid", "reason_code", "message")
	if m["valid"] != false || m["reason_code"] != "cert_not_yet_valid" {
		t.Fatalf("未生效 as-of 应 cert_not_yet_valid: %v", m)
	}

	// 管理端吊销（204、重复幂等），me cert_status=revoked，审计 revoke_cert 带 operator_id。
	revokeResp, err := bootstrap.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/certificates/" + newCertID + "/revoke", BusinessID: newCertID,
	})
	if err != nil {
		t.Fatalf("吊销: %v", err)
	}
	testkit.ExpectStatus(t, revokeResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, revokeResp)
	revokeAgain, err := bootstrap.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/certificates/" + newCertID + "/revoke", BusinessID: newCertID,
	})
	if err != nil {
		t.Fatalf("重复吊销: %v", err)
	}
	testkit.ExpectStatus(t, revokeAgain, http.StatusNoContent)
	testkit.ExpectNoBody(t, revokeAgain)
	me, err = cust.Me(ctx)
	if err != nil || me.CertStatus == nil || *me.CertStatus != "revoked" {
		t.Fatalf("吊销后 me cert_status 应 revoked: %v", err)
	}
	// 审计 revoke_cert（L17 四字段 + 附加 operator_id）：user_id 取证书属主、resource=cert:<id>（本轮定位键）。
	// 两次吊销（幂等重放）各落一条，逐条校验主体与操作者。
	docs, err := kit.WaitAuditLog(ctx, "吊销审计", newCertID, map[string]string{
		"service": "user-svc", "action": "revoke_cert", "resource": "cert:" + newCertID, "result": "revoked",
	}, time.Now().Add(-5*time.Minute), 1, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("revoke_cert 审计未命中: %v", err)
	}
	for i, d := range docs {
		if got, _ := d["user_id"].(string); got != cust.UserID {
			t.Fatalf("revoke_cert 审计[%d] user_id = %q, want 证书属主 %q", i, got, cust.UserID)
		}
		if got, _ := d["operator_id"].(string); got != bootstrap.UserID {
			t.Fatalf("revoke_cert 审计[%d] operator_id = %q, want 操作者 %q", i, got, bootstrap.UserID)
		}
	}
	if err := kit.RecordL18Retrieval(docs, "user-svc", "revoke_cert", "revoked", map[string]string{
		"service": "user-svc", "action": "revoke_cert", "resource": "cert:" + newCertID, "result": "revoked",
	}); err != nil {
		t.Fatalf("登记 revoke_cert: %v", err)
	}

	// 吊销后缺省实时验签 → valid=false + certificate_revoked；verify_at 取吊销前 → valid=true（CA9）。
	m = verify(nil)
	testkit.ExpectExactKeys(t, m, "valid", "reason_code", "message")
	if m["valid"] != false || m["reason_code"] != "certificate_revoked" {
		t.Fatalf("吊销后实时验签应 certificate_revoked: %v", m)
	}
	revokedCert, _, err := obs.CertByID(ctx, newCertID)
	if err != nil || revokedCert.RevokedAt == nil {
		t.Fatalf("查吊销时刻: %v", err)
	}
	// 吊销前 as-of 时刻须落在 [not_before, revoked_at] 窗口内：新证刚签发即吊销，
	// 取 not_before+1min（晚于生效、早于吊销），不能用 revoked_at-1h（会早于 not_before）。
	beforeRevoke := revokedCert.NotBefore.Add(time.Minute)
	m = verify(&beforeRevoke)
	testkit.ExpectExactKeys(t, m, "valid")
	if m["valid"] != true {
		t.Fatalf("吊销前 as-of 应 valid=true: %v", m)
	}
}

// TestJourney_IDN006 refresh >60s 复用 → RevokeAll + refresh_token_reuse_total；
// 此后全部 refresh 401，已吊销 token 再调不重复计数（U24）。复用判定须落审计
// result=reuse_detected（覆盖台账 C.6 L19），按本次请求的 trace 精确归因。
func TestJourney_IDN006(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	f := mustFactory(t, kit)
	since := time.Now().Add(-10 * time.Minute)

	cust, _, err := testkit.RegisterCustomer(ctx, kit, f, "idn6cust", testkit.IdentitySpec{}, "")
	if err != nil {
		t.Fatalf("注册客户: %v", err)
	}
	r1 := cust.RefreshTokenValue()
	respRef, err := testkit.RefreshRaw(ctx, kit, r1)
	if err != nil {
		t.Fatalf("首次 refresh: %v", err)
	}
	testkit.ExpectStatus(t, respRef, http.StatusOK)
	_, r2, err := testkit.DecodeTokens(respRef)
	if err != nil {
		t.Fatalf("解码 refresh: %v", err)
	}

	before, err := kit.PromCounterValue(ctx, "refresh_token_reuse_total")
	if err != nil {
		t.Fatalf("读复用指标基线: %v", err)
	}
	// >60s 窗口（可等待，used_at 在 Redis 不改）。等 80s 使 now-used_at 超窗——
	// 宿主时钟回拨（环境问题②）会侵蚀实际经过时长，61s 边界不稳，留足回拨余量。
	time.Sleep(80 * time.Second)
	leakResp, err := testkit.RefreshRaw(ctx, kit, r1)
	if err != nil {
		t.Fatalf("超窗复用: %v", err)
	}
	testkit.ExpectError(t, leakResp, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100})

	// 复用审计（user-svc action=refresh, resource=user:<id>, result=reuse_detected）。
	reuseDocs, err := kit.WaitAuditLog(ctx, "refresh 复用审计", cust.UserID, map[string]string{
		"trace_id": leakResp.RequestTraceID, "user_id": cust.UserID,
		"service": "user-svc", "action": "refresh", "result": "reuse_detected",
	}, since, 1, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("L19 reuse_detected: %v", err)
	}
	if err := testkit.CheckAuditL17(reuseDocs); err != nil {
		t.Fatal(err)
	}
	if got := reuseDocs[0]["resource"]; got != "user:"+cust.UserID {
		t.Fatalf("复用审计 resource 应为本人, got %v", got)
	}
	if err := kit.RecordL18Retrieval(reuseDocs, "user-svc", "refresh", "reuse_detected", map[string]string{
		"trace_id": leakResp.RequestTraceID, "user_id": cust.UserID,
		"service": "user-svc", "action": "refresh", "result": "reuse_detected",
	}); err != nil {
		t.Fatalf("登记 refresh: %v", err)
	}

	// 指标递增（Prometheus 15s 采集，有界轮询至反映）。
	var after float64
	err = kit.Eventually(ctx, "refresh_token_reuse_total 递增", cust.UserID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		v, err := kit.PromCounterValue(ctx, "refresh_token_reuse_total")
		if err != nil {
			return false, "", err
		}
		after = v
		if v >= before+1 {
			return true, fmt.Sprintf("before=%v after=%v", before, v), nil
		}
		return false, fmt.Sprintf("before=%v after=%v", before, v), nil
	})
	if err != nil {
		t.Fatalf("复用指标未递增: %v", err)
	}

	// RevokeAll 后该用户全部 refresh 401。
	respR2, err := testkit.RefreshRaw(ctx, kit, r2)
	if err != nil {
		t.Fatalf("吊销后 refresh r2: %v", err)
	}
	testkit.ExpectError(t, respR2, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100})
	// 已吊销 token 再调不重复计数。
	respR1Again, err := testkit.RefreshRaw(ctx, kit, r1)
	if err != nil {
		t.Fatalf("吊销后再调 r1: %v", err)
	}
	testkit.ExpectError(t, respR1Again, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100})
	// 覆盖一个采集周期（15s）确认指标不再增：以有界轮询在 20s 稳定窗口内持续核对，
	// 一旦观测到增长立即结束等待，由下面的不等值断言失败（不用固定 sleep）。
	stableStart := time.Now()
	var stable float64
	if err := kit.Eventually(ctx, "已吊销 token 再调不重复计数", cust.UserID, 25*time.Second, func() (bool, string, error) {
		v, err := kit.PromCounterValue(ctx, "refresh_token_reuse_total")
		if err != nil {
			return false, "", err
		}
		stable = v
		snap := fmt.Sprintf("after=%v now=%v", after, v)
		if v != after {
			return true, snap, nil // 已增长：立即结束等待，交给下面的断言失败
		}
		return time.Since(stableStart) >= 20*time.Second, snap, nil
	}); err != nil {
		t.Fatalf("读复用指标稳定值: %v", err)
	}
	if stable != after {
		t.Fatalf("已吊销 token 再调重复计数: after=%v stable=%v", after, stable)
	}
}
