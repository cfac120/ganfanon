package journey

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.2 journey 末尾长等待批（一次等待 >5min，固定排在 journey 包最后——文件名 zz_ 排序末位）。
// 覆盖：预签名 PUT URL 过期（安全基线⑤）、OTP 5min 有效期（U2）、券已过期 + 已过期模板再发放（PR16/PR14）。
// 三者共享同一次等待：批开始备妥预签名/OTP/短有效期券，等待 6min 后逐一断言过期行为。

func TestJourney_LongWaitBatch(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	admin, cust := s.admin, fx.CustomerA

	// --- 批开始备妥 ---
	// 1) 预签名 PUT URL（5min TTL）。
	pf := s.newProduct(t, "100.00", 1)
	pr, err := testkit.PresignMedia(ctx, kit, admin, "product-media", pf.ProductID, "gallery", "image/jpeg")
	if err != nil {
		t.Fatalf("预签名: %v", err)
	}
	defer func() { _ = testkit.ReleasePresign(kit.Budget, admin.UserID) }()

	// 2) 专用一次性邮箱注册 OTP（只发这 1 次，5min TTL）。
	otpEmail := strings.ToLower("longwait-" + kit.RunID + "@e2e.invalid")
	if err := kit.Budget.AcquireOTP(otpEmail, kit.RunID, testkit.OTPRegistration); err != nil {
		t.Fatalf("OTP 闸门: %v", err)
	}
	otpBody, _ := json.Marshal(map[string]string{"email": otpEmail})
	otpResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/otp/send", Body: otpBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("OTP 发送: %v", err)
	}
	testkit.ExpectStatus(t, otpResp, http.StatusNoContent)
	testkit.ExpectNoBody(t, otpResp)
	if err := kit.Budget.RecordOTPSendCompleted(otpEmail); err != nil {
		t.Fatalf("校正 OTP 完成时刻: %v", err)
	}
	mailpit := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
	msg, err := mailpit.WaitForMessage(ctx, kit.RunID, otpEmail, "Your verification code", testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("取 OTP 邮件: %v", err)
	}
	otpCode, ok := testkit.ExtractOTP(msg.Text)
	if !ok {
		t.Fatalf("提取 OTP")
	}

	// 3) 短有效期券模板（valid_to = now+5min，落在等待窗口内到期），发放并持有实例。
	now := time.Now().UTC()
	tplID := createTemplate(t, s, map[string]any{
		"category_scope": []string{"bone-china"},
		"valid_from":     now.Add(-1 * time.Hour).Format(time.RFC3339),
		"valid_to":       now.Add(5 * time.Minute).Format(time.RFC3339),
	})
	issueBody, _ := json.Marshal(map[string]any{"template_id": tplID, "customer_ids": []string{cust.UserID}})
	issueResp, err := admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupons/issue", Body: issueBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("发券: %v", err)
	}
	testkit.ExpectStatus(t, issueResp, http.StatusOK)
	var issued struct {
		CouponIDs []string `json:"coupon_ids"`
	}
	testkit.DecodeJSON(t, issueResp, &issued)
	if len(issued.CouponIDs) != 1 {
		t.Fatalf("发券应恰返回 1 张: %d", len(issued.CouponIDs))
	}
	couponID := issued.CouponIDs[0]

	// --- 共享一次等待 >5min（OTP/预签名 5min TTL，券 valid_to 5min）---
	t.Logf("长等待批：等待 6min 使 OTP/预签名/券到期")
	time.Sleep(6 * time.Minute)

	// --- 等待后断言 ---
	// 1) 预签名 PUT URL 过期 → 直传被拒，不产生可用媒体。
	data, err := testkit.ReadAsset(kit, "gallery-ok-1.jpg")
	if err != nil {
		t.Fatalf("读资产: %v", err)
	}
	putStatus, err := testkit.PutPresigned(ctx, pr.UploadURL, "image/jpeg", data)
	if err != nil {
		t.Fatalf("过期直传: %v", err)
	}
	if putStatus != http.StatusForbidden {
		t.Fatalf("过期预签名 PUT 应 403 拒绝, got %d", putStatus)
	}
	if row, found, err := obs.MediaByObjectKey(ctx, pr.ObjectKey); err != nil || !found || row.Usable {
		t.Fatalf("过期预签名不得产生可用媒体: found=%v row=%+v err=%v", found, row, err)
	}

	// 2) OTP 过期 → 注册 400 40001「verification code has expired or was never sent」，不落 users 行、不签发证书。
	// 其余字段须全部合法（真实 2048 位密钥 + 新 challenge 的正确 PoP），400 才能归因到过期 OTP；
	// 中间步骤的错误不得吞掉——否则任意 400 都能让断言通过。
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("生成 RSA: %v", err)
	}
	pubPEM, err := testkit.PublicKeySPKIPEM(&key.PublicKey)
	if err != nil {
		t.Fatalf("导出公钥: %v", err)
	}
	nonceID, nonce := getChallenge(t, ctx, kit) // 等待后取新 nonce（旧 nonce 可能已过期）
	sig, err := testkit.PoPSign(key, otpEmail, pubPEM, nonce)
	if err != nil {
		t.Fatalf("PoP 签名: %v", err)
	}
	regBody, _ := json.Marshal(map[string]any{
		"email": otpEmail, "password": s.f.Password(), "name": "E2E longwait",
		"country": "CN", "region_id": 1, "language": "zh",
		"public_key_pem": pubPEM, "role": "customer", "code": otpCode,
		"nonce_id": nonceID, "pop_signature": sig,
	})
	regResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/register", Body: regBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("过期 OTP 注册: %v", err)
	}
	testkit.ExpectError(t, regResp, testkit.ErrorWant{
		HTTP: http.StatusBadRequest, Code: 40001, Message: "verification code has expired or was never sent",
	})
	if exists, err := obs.UserExistsByEmail(ctx, otpEmail); err != nil || exists {
		t.Fatalf("过期 OTP 不应落 users 行: exists=%v err=%v", exists, err)
	}
	if certExists, err := obs.CertExistsByEmail(ctx, otpEmail); err != nil || certExists {
		t.Fatalf("过期 OTP 不应签发证书: exists=%v err=%v", certExists, err)
	}

	// 3) 券已过期 → 用券下单 400 40004 + 审计 coupon_invalid，无订单。
	if availableHas(t, ctx, cust, couponID) {
		t.Fatalf("过期券不应出现在 available")
	}
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	expiredCouponKey := s.f.IdempotencyKey()
	orderResp, err := testkit.CreateOrderRaw(ctx, cust, items, &couponID, nil, "e2e delivery "+kit.RunID, expiredCouponKey)
	if err != nil {
		t.Fatalf("过期券下单: %v", err)
	}
	testkit.ExpectError(t, orderResp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40004})
	expectNoOrderEffects(t, ctx, obs, expiredCouponKey)
	// 审计 coupon_invalid：resource 恒为 `-`，按审计主体（本轮客户）精确归因（纪律 3）。
	if _, err := kit.WaitAuditLog(ctx, "readonly_reject coupon_invalid（过期券）", cust.UserID, map[string]string{
		"service": "order-svc", "action": "readonly_reject", "result": "coupon_invalid",
		"user_id": cust.UserID,
	}, timeNowMinus5m(), 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("coupon_invalid 审计未命中: %v", err)
	}
	// 已过期模板再发放 → 409 40900（PR14）。
	reissueBody, _ := json.Marshal(map[string]any{"template_id": tplID, "customer_ids": []string{cust.UserID}})
	reissueResp, err := admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/admin/coupons/issue", Body: reissueBody,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("过期模板再发放: %v", err)
	}
	testkit.ExpectError(t, reissueResp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
}
