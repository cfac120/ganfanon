package smoke

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

func TestSmoke_AccountRateLimitNoUnexpected429(t *testing.T) {
	kit := testkit.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	factory, err := testkit.NewFactory(kit.RunID)
	if err != nil {
		t.Fatal(err)
	}
	email := factory.Email("ratelimit")
	password := factory.Password()
	if err := kit.Budget.AcquireOTP(email, kit.RunID, testkit.OTPRegistration); err != nil {
		t.Fatalf("注册 OTP 预算: %v", err)
	}
	resp := doAccountJSON(t, kit.HTTP, ctx, http.MethodPost, "/api/v1/auth/otp/send", map[string]string{
		"email": email,
	}, "", http.StatusNoContent)
	testkit.ExpectNoBody(t, resp)

	mailpit := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
	message, err := mailpit.WaitForMessage(ctx, kit.RunID, email, "Your verification code", kit.Cfg.AsyncTimeout)
	if err != nil {
		t.Fatalf("等待注册邮件: %v", err)
	}
	otp, ok := testkit.ExtractOTP(message.Text)
	if !ok {
		t.Fatal("注册邮件未包含独立 6 位 OTP")
	}

	resp = doAccountJSON(t, kit.HTTP, ctx, http.MethodGet, "/api/v1/auth/challenge", nil, "", http.StatusOK)
	var challenge struct {
		NonceID string `json:"nonce_id"`
		Nonce   string `json:"nonce"`
	}
	testkit.DecodeJSON(t, resp, &challenge)
	if challenge.NonceID == "" || challenge.Nonce == "" {
		t.Fatal("challenge 响应缺 nonce_id 或 nonce")
	}
	key, err := testkit.GenerateRSAKey(2048)
	if err != nil {
		t.Fatal(err)
	}
	publicKeyPEM, err := testkit.PublicKeySPKIPEM(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	popSignature, err := testkit.PoPSign(key, email, publicKeyPEM, challenge.Nonce)
	if err != nil {
		t.Fatal(err)
	}
	resp = doAccountJSON(t, kit.HTTP, ctx, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"email": email, "password": password, "name": "E2E Rate Limit", "country": "CN",
		"region_id": 1, "language": "zh", "role": "customer", "public_key_pem": publicKeyPEM,
		"code": otp, "nonce_id": challenge.NonceID, "pop_signature": popSignature,
	}, "", http.StatusCreated)
	var registered struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
		Status string `json:"status"`
	}
	testkit.DecodeJSON(t, resp, &registered)
	if registered.UserID == "" || registered.Role != "customer" || registered.Status != "active" {
		t.Fatal("注册响应未确认 active customer 身份")
	}

	resp = doAccountJSON(t, kit.HTTP, ctx, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email": email, "password": password,
	}, "", http.StatusOK)
	var tokens struct {
		AccessToken string `json:"access_token"`
	}
	testkit.DecodeJSON(t, resp, &tokens)
	if tokens.AccessToken == "" {
		t.Fatal("登录响应缺 access_token")
	}
	userID, err := testkit.AccessTokenSubject(tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if userID != registered.UserID {
		t.Fatal("登录 token sub 与注册 user_id 不一致")
	}
	actor, err := kit.HTTP.ForAccount(userID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		resp := doAccountJSON(t, actor, context.Background(), http.MethodPost, "/api/v1/auth/logout", nil, tokens.AccessToken, http.StatusNoContent)
		testkit.ExpectNoBody(t, resp)
	})

	start := time.Now()
	for i := 0; i < 12; i++ {
		resp = doAccountJSON(t, actor, ctx, http.MethodGet, "/api/v1/users/me", nil, tokens.AccessToken, http.StatusOK)
		var me struct {
			UserID string `json:"user_id"`
		}
		testkit.DecodeJSON(t, resp, &me)
		if me.UserID != userID {
			t.Fatal("users/me 返回了非本账号身份")
		}
	}
	if elapsed := time.Since(start); elapsed < 1200*time.Millisecond {
		t.Errorf("12 次真实请求耗时 %v，账号限速未生效", elapsed)
	}
	if got := kit.HTTP.Unexpected429Count(); got != 0 {
		t.Errorf("非预期 429 = %d, want 0", got)
	}
	t.Logf("真实 customer 连续 12 次 /users/me 耗时 %v，非预期 429=0", time.Since(start))
}

func doAccountJSON(t *testing.T, client *testkit.Client, ctx context.Context, method, path string, body any, accessToken string, wantStatus int) *testkit.RawResponse {
	t.Helper()
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	header := http.Header{}
	if body != nil {
		header.Set("Content-Type", "application/json")
	}
	if accessToken != "" {
		header.Set("Authorization", "Bearer "+accessToken)
	}
	resp, err := client.Do(ctx, testkit.RequestSpec{Method: method, Path: path, Body: data, Header: header})
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	testkit.ExpectStatus(t, resp, wantStatus)
	return resp
}
