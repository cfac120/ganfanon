package resilience

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 11 类 user-svc 续：证书验签/吊销、补发 nonce 幂等、供应商编辑/审核/状态/标签。

func behaviorUser2(t *testing.T, s *rsSetup) {
	ctx, kit, obs := s.ctx, s.kit, s.obs
	admin, bootstrap := s.admin, s.bootstrap

	// 声明：certificates/verify 只读验签，重复提交结果相同、无写入。
	t.Run("post_admin_certificates_verify", func(t *testing.T) {
		sales := s.sales(t, "rsb2-sales")
		cust := s.customer(t, "rsb2-vf", sales.EmployeeNo)
		pf := s.newProduct(t, "100.00", 1)
		of := s.signedOrder(t, cust, pf, nil)
		cv, err := of.GetContract(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := testkit.ContractSign(cust.RSAKey, cv.DocumentHash)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"cert_id": cust.CertID, "document_hash": cv.DocumentHash, "signature": sig})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/certificates/verify", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: cust.CertID}
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			var m map[string]any
			testkit.DecodeJSON(t, r, &m)
			if m["valid"] != true {
				t.Fatalf("重复验签应恒 valid=true: %v", m)
			}
		}
	})

	// 声明：certificates/revoke 已吊销重复吊销返回成功，revoked_at 仅首次写入（CA4）。
	t.Run("post_admin_certificates_cert_id_revoke", func(t *testing.T) {
		cust := s.customer(t, "rsb2-rv", "")
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/certificates/" + cust.CertID + "/revoke", BusinessID: cust.CertID}
		r1, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusNoContent)
		c1, found, err := obs.CertByID(ctx, cust.CertID)
		if err != nil || !found || c1.RevokedAt == nil {
			t.Fatalf("首次吊销应落 revoked_at: found=%v err=%v", found, err)
		}
		r2, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r2, http.StatusNoContent)
		c2, _, err := obs.CertByID(ctx, cust.CertID)
		if err != nil {
			t.Fatal(err)
		}
		if c2.RevokedAt == nil || !c2.RevokedAt.Equal(*c1.RevokedAt) {
			t.Fatalf("重复吊销不得重写 revoked_at: first=%v second=%v", c1.RevokedAt, c2.RevokedAt)
		}
	})

	// 声明：certificate/reissue nonce_id 幂等——同 nonce 重放返回同一新证。
	t.Run("post_users_me_certificate_reissue", func(t *testing.T) {
		cust := s.customer(t, "rsb2-ri", "")
		key, err := testkit.GenerateRSAKey(2048)
		if err != nil {
			t.Fatal(err)
		}
		pem, err := testkit.PublicKeySPKIPEM(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		nonceID, nonce := s.challenge(t)
		sig, err := testkit.PoPSign(key, cust.Email, pem, nonce)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"public_key_pem": pem, "nonce_id": nonceID, "pop_signature": sig})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/users/me/certificate/reissue", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: cust.UserID}
		r1, err := cust.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusOK)
		var o1 struct {
			CertID string `json:"cert_id"`
		}
		testkit.DecodeJSON(t, r1, &o1)
		if o1.CertID == "" || o1.CertID == cust.CertID {
			t.Fatalf("补发应返回新证: old=%s new=%s", cust.CertID, o1.CertID)
		}
		// U21：nonce_id GETDEL 单次消费即请求级幂等键——同 nonce 重放不再次签发，400。
		r2, err := cust.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		// 重放未再签发：cert_id 仍为首次补发值。
		if c, _, err := obs.CertByID(ctx, o1.CertID); err != nil || c.Status != "active" {
			t.Fatalf("首次补发证应仍 active: %+v err=%v", c, err)
		}
	})

	// 声明：password-reset OTP 单次消费——同 code 二次重置 400（U6/U23）。
	t.Run("post_auth_password_reset", func(t *testing.T) {
		cust := s.customer(t, "rsb2-pr", "")
		if rem := kit.Budget.OTPCooldownRemaining(cust.Email); rem > 0 {
			time.Sleep(rem + time.Second)
		}
		if err := kit.Budget.AcquireOTP(cust.Email, kit.RunID, testkit.OTPRateLimitContract); err != nil {
			t.Fatal(err)
		}
		sendBody, _ := json.Marshal(map[string]string{"email": cust.Email})
		sendResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/password-reset/otp/send", Body: sendBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, sendResp, http.StatusNoContent)
		if err := kit.Budget.RecordOTPSendCompleted(cust.Email); err != nil {
			t.Fatalf("校正重置 OTP 实际发送完成时刻: %v", err)
		}
		mailpit := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
		msg, err := mailpit.WaitForMessage(ctx, kit.RunID, cust.Email, "Your password reset code", testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatal(err)
		}
		code, ok := testkit.ExtractOTP(msg.Text)
		if !ok {
			t.Fatalf("重置 OTP 邮件未提取到 6 位码")
		}
		newPwd := s.f.Password()
		resetBody, _ := json.Marshal(map[string]string{"email": cust.Email, "code": code, "new_password": newPwd})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/password-reset", Body: resetBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}}
		r1, err := kit.HTTP.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusNoContent)
		// 同 code 二次重置 → 400（OTP 单次消费）。
		reuseBody, _ := json.Marshal(map[string]string{"email": cust.Email, "code": code, "new_password": s.f.Password()})
		r2, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/auth/password-reset", Body: reuseBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	})

	// ② 供应商 PUT 全量覆盖：同值重放 → 200 同值。
	t.Run("put_admin_suppliers_id", func(t *testing.T) {
		sup, err := testkit.SetupSupplier(ctx, kit, bootstrap, s.f, "rsb2-sup", testkit.IdentitySpec{}, []testkit.Tag{{Category: "bone-china", QualityStandard: 1}})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"name": "rsb2 sup renamed"})
		spec := testkit.RequestSpec{Method: http.MethodPut, Path: "/api/v1/admin/suppliers/" + sup.UserID, Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sup.UserID}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(map[string]any{"name": "rsb2 supplier audit marker"})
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
		s.expectNoAuditForReplay(t, sup.UserID, replay, positive)
		detail, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/admin/suppliers/" + sup.UserID, BusinessID: sup.UserID})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, detail, http.StatusOK)
		var supplier struct {
			Name string `json:"name"`
		}
		testkit.DecodeJSON(t, detail, &supplier)
		if supplier.Name != "rsb2 sup renamed" {
			t.Fatalf("同值供应商编辑重放后读回姓名不符: %q", supplier.Name)
		}
	})

	// ③ approve 状态机：pending→active，重复 approve 409。
	t.Run("post_admin_suppliers_id_approve", func(t *testing.T) {
		sup, err := testkit.RegisterPendingSupplier(ctx, kit, s.f, "rsb2-ap", testkit.IdentitySpec{})
		if err != nil {
			t.Fatal(err)
		}
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + sup.UserID + "/approve", BusinessID: sup.UserID}
		r1, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusNoContent)
		r2, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		if st, err := obs.UserStatusByID(ctx, sup.UserID); err != nil || st != "active" {
			t.Fatalf("approve 后应 active: %q err=%v", st, err)
		}
	})

	// ③ reject 状态机：pending→disabled，重复 reject 409。
	t.Run("post_admin_suppliers_id_reject", func(t *testing.T) {
		sup, err := testkit.RegisterPendingSupplier(ctx, kit, s.f, "rsb2-rj", testkit.IdentitySpec{})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"reason": "rsb2 reject"})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + sup.UserID + "/reject", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sup.UserID}
		r1, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusNoContent)
		r2, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		if st, err := obs.UserStatusByID(ctx, sup.UserID); err != nil || st != "disabled" {
			t.Fatalf("reject 后应 disabled: %q err=%v", st, err)
		}
	})

	// ② 供应商 /status 覆盖：active↔disabled 同值重放 200。
	t.Run("post_admin_suppliers_id_status", func(t *testing.T) {
		sup, err := testkit.SetupSupplier(ctx, kit, bootstrap, s.f, "rsb2-st", testkit.IdentitySpec{}, []testkit.Tag{{Category: "bone-china", QualityStandard: 1}})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"status": "disabled"})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + sup.UserID + "/status", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sup.UserID}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusNoContent)
			testkit.ExpectNoBody(t, r)
			replay = r
		}
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(map[string]string{"status": "active"})
		positive, err := admin.Do(ctx, changedSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, positive, http.StatusNoContent)
		restored, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, restored, http.StatusNoContent)
		s.expectNoAuditForReplay(t, sup.UserID, replay, positive)
		if st, err := obs.UserStatusByID(ctx, sup.UserID); err != nil || st != "disabled" {
			t.Fatalf("同值 /status 重放后应 disabled: %q err=%v", st, err)
		}
	})

	// ② tags upsert：同标签重放不产生重复行。
	t.Run("put_admin_suppliers_id_tags", func(t *testing.T) {
		sup, err := testkit.SetupSupplier(ctx, kit, bootstrap, s.f, "rsb2-tg", testkit.IdentitySpec{}, []testkit.Tag{{Category: "bone-china", QualityStandard: 1}})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"category": "glass", "quality_standard": 2})
		spec := testkit.RequestSpec{Method: http.MethodPut, Path: "/api/v1/admin/suppliers/" + sup.UserID + "/tags", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sup.UserID}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(map[string]any{"category": "glass", "quality_standard": 3})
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
		s.expectNoAuditForReplay(t, sup.UserID, replay, positive)
		tags := s.supplierTags(t, sup.UserID)
		var glassCount int
		for _, tg := range tags {
			if tg.Category == "glass" {
				glassCount++
			}
		}
		if glassCount != 1 {
			t.Fatalf("同值 tags upsert 重放不得重复行: glass=%d", glassCount)
		}
	})

	// ② tags DELETE：删除后重放幂等（集合不变）。
	t.Run("delete_admin_suppliers_id_tags_category", func(t *testing.T) {
		sup, err := testkit.SetupSupplier(ctx, kit, bootstrap, s.f, "rsb2-dt", testkit.IdentitySpec{}, []testkit.Tag{{Category: "bone-china", QualityStandard: 1}, {Category: "glass", QualityStandard: 2}})
		if err != nil {
			t.Fatal(err)
		}
		spec := testkit.RequestSpec{Method: http.MethodDelete, Path: "/api/v1/admin/suppliers/" + sup.UserID + "/tags/glass", BusinessID: sup.UserID}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		positiveBody, _ := json.Marshal(map[string]any{"category": "glass", "quality_standard": 2})
		positive, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodPut, Path: "/api/v1/admin/suppliers/" + sup.UserID + "/tags",
			Body: positiveBody, Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sup.UserID})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, positive, http.StatusOK)
		restored, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, restored, http.StatusOK)
		s.expectNoAuditForReplay(t, sup.UserID, replay, positive)
		tags := s.supplierTags(t, sup.UserID)
		for _, tg := range tags {
			if tg.Category == "glass" {
				t.Fatalf("删除 glass 后重放不得恢复: %+v", tags)
			}
		}
	})
}
