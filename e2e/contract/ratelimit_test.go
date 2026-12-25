package contract

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 限流契约（E10⑥/GW3）与伪造 XFF（安全基线③/GW2）：故意击穿服务端桶，其 429 属预期、
// 经 RateLimitBypassCase 显式声明并单独登记，不计入「非预期 429=0」。两用例末尾等 IP 桶恢复
// （有界轮询至连续 200）后才继续后续用例；专用账号此后不再复用。

// rateLimitMessage 是 E10⑥ 的唯一通用文案（IP 与角色两维度共用，不得携内部标识）。
const rateLimitMessage = "too many requests, please try again later"

func assertRateLimitEnvelope(t *testing.T, resp *testkit.RawResponse) {
	t.Helper()
	testkit.ExpectError(t, resp, testkit.ErrorWant{
		HTTP: http.StatusTooManyRequests, Code: 42900, Message: rateLimitMessage,
	})
	if got := resp.Header.Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
	// 不携 IP / 角色等内部标识：错误体恒为三字段，message 逐字等于登记文案。
	m := mapOf(t, resp)
	testkit.ExpectExactKeys(t, m, "code", "message", "trace_id")
}

// TestContract_RateLimitContract 角色桶按 user_id 计（M2/GW3b）+ GW3c 轮询豁免 + IP 桶契约。
func TestContract_RateLimitContract(t *testing.T) {
	kit := testkit.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	f, err := testkit.NewFactoryForKit(kit)
	if err != nil {
		t.Fatalf("工厂: %v", err)
	}
	bypass := &testkit.RateLimitBypassCase{Name: "TestContract_RateLimitContract"}

	// 两个本轮专用同角色账号（customer 5 rps / burst 10）；此后不再复用。
	mkCustomer := func(label string) *testkit.Actor {
		t.Helper()
		a, _, err := testkit.RegisterCustomer(ctx, kit, f, label, testkit.IdentitySpec{}, "")
		if err != nil {
			t.Fatalf("专用账号 %s: %v", label, err)
		}
		return a
	}
	acctA := mkCustomer("rla")
	acctB := mkCustomer("rlb")

	// 起跑前等桶恢复，避免上一用例残留令牌影响判据。
	if err := kit.HTTP.WaitBucketRecovery(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/categories",
	}); err != nil {
		t.Fatalf("起跑前等桶恢复: %v", err)
	}

	t.Run("role_bucket_per_user_id", func(t *testing.T) {
		// 打满 A 的角色桶：burst=10，连发 16 次必出现 429。
		var got429 bool
		for i := 0; i < 16; i++ {
			resp, err := acctA.Do(ctx, testkit.RequestSpec{
				Method: http.MethodGet, Path: "/api/v1/users/me", BypassRateLimit: bypass,
			})
			if err != nil {
				t.Fatalf("A 请求 %d: %v", i, err)
			}
			if resp.Status == http.StatusTooManyRequests {
				assertRateLimitEnvelope(t, resp)
				got429 = true
				break
			}
			testkit.ExpectStatus(t, resp, http.StatusOK)
		}
		if !got429 {
			t.Fatal("连发 16 次未击穿 customer 角色桶（burst 10），限流未生效")
		}
		// 同角色另一账号不受影响（角色桶按 user_id 计，不是按角色共享）。
		resp, err := acctB.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/users/me", BypassRateLimit: bypass,
		})
		if err != nil {
			t.Fatalf("B 请求: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)

		// GW3c：A 的角色桶已满时两个 unread-count 仍 200（豁免角色限流，IP 桶照常）。
		for _, p := range []string{"/api/v1/notifications/unread-count", "/api/v1/conversations/unread-count"} {
			resp, err := acctA.Do(ctx, testkit.RequestSpec{
				Method: http.MethodGet, Path: p, BypassRateLimit: bypass, GlobalRateLimitOnly: true,
			})
			if err != nil {
				t.Fatalf("GW3c %s: %v", p, err)
			}
			testkit.ExpectStatus(t, resp, http.StatusOK)
		}
		// 其余业务端点仍 429。
		resp, err = acctA.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/orders", BypassRateLimit: bypass,
		})
		if err != nil {
			t.Fatalf("A 业务端点: %v", err)
		}
		assertRateLimitEnvelope(t, resp)
	})

	t.Run("ip_bucket_contract", func(t *testing.T) {
		// 故意击穿共享 IP 桶（10 rps / burst 20）：匿名公开读连发 40 次。
		var got429 bool
		for i := 0; i < 40; i++ {
			resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
				Method: http.MethodGet, Path: "/api/v1/categories", BypassRateLimit: bypass,
			})
			if err != nil {
				t.Fatalf("IP 桶请求 %d: %v", i, err)
			}
			if resp.Status == http.StatusTooManyRequests {
				assertRateLimitEnvelope(t, resp)
				got429 = true
				break
			}
		}
		if !got429 {
			t.Fatal("连发 40 次未击穿 IP 桶（burst 20），限流未生效")
		}
	})

	// 末尾等 IP/角色桶恢复（有界轮询至连续 200）后才继续后续用例。
	if err := kit.HTTP.WaitBucketRecovery(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/categories",
	}); err != nil {
		t.Fatalf("末尾等桶恢复: %v", err)
	}
	if n := kit.HTTP.Expected429Count(); n == 0 {
		t.Fatal("预期 429 应单独登记且非零")
	}
	// GW16②：限流触发 → action=ratelimit_exceeded / result=quota_exceeded / resource=-。
	if _, err := kit.WaitAuditLog(ctx, "限流触发审计", "ratelimit", map[string]string{
		"service": "gateway", "action": "ratelimit_exceeded", "result": "quota_exceeded",
		"user_id": acctA.UserID,
	}, time.Now().Add(-5*time.Minute), 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("GW16② 限流审计: %v", err)
	}
	t.Logf("限流契约预期 429 = %d（单独登记，不计入非预期）", kit.HTTP.Expected429Count())
	if err := kit.Bind("E2E-CT-GW-RATELIMIT", http.MethodGet, "/api/v1/users/me", testkit.EvidenceE2E); err != nil {
		t.Fatalf("Bind: %v", err)
	}
}

// TestContract_ForgedXFF 伪造 X-Forwarded-For 不换限流桶、不改变客户端 IP（GW2 / 安全基线③）。
// 本地 TRUSTED_PROXY_CIDRS 为空 → 取 RemoteAddr，所有请求共享一个 IP 桶。
func TestContract_ForgedXFF(t *testing.T) {
	kit := testkit.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	bypass := &testkit.RateLimitBypassCase{Name: "TestContract_ForgedXFF"}

	if err := kit.HTTP.WaitBucketRecovery(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/categories",
	}); err != nil {
		t.Fatalf("起跑前等桶恢复: %v", err)
	}

	// 轮换多段、任意 IP 的 XFF：若 gateway 采信客户端 XFF，每次都会换桶而永不 429。
	xffs := []string{
		"203.0.113.7",
		"198.51.100.23, 203.0.113.7",
		"192.0.2.1, 198.51.100.23, 203.0.113.7",
		"not-an-ip",
		"203.0.113.99",
		"::1",
		"8.8.8.8, 8.8.4.4",
	}
	var got429 bool
	for i := 0; i < 42; i++ {
		xff := xffs[i%len(xffs)]
		resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/categories",
			Header:          http.Header{"X-Forwarded-For": []string{xff}},
			BypassRateLimit: bypass,
		})
		if err != nil {
			t.Fatalf("XFF 请求 %d: %v", i, err)
		}
		if resp.Status == http.StatusTooManyRequests {
			assertRateLimitEnvelope(t, resp)
			got429 = true
			t.Logf("伪造 XFF（%d 段轮换）仍在同一 IP 桶触发 429，第 %d 次请求", len(xffs), i+1)
			break
		}
	}
	if !got429 {
		t.Fatal("轮换任意 IP / 多段 XFF 后仍未触发 429：限流桶被伪造 XFF 换掉（GW2 防伪失败）")
	}

	// 恢复后同一批 XFF 不再立即 429（桶已回满），证明上一步是桶耗尽而非永久封禁。
	if err := kit.HTTP.WaitBucketRecovery(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/categories",
	}); err != nil {
		t.Fatalf("末尾等桶恢复: %v", err)
	}
	for _, xff := range xffs {
		resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/categories",
			Header: http.Header{"X-Forwarded-For": []string{xff}},
		})
		if err != nil {
			t.Fatalf("恢复后请求: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
	}
	t.Logf("伪造 XFF 预期 429 = %d（单独登记）", kit.HTTP.Expected429Count())
	// 真实 Ingress 下 signatures.signed_ip 的核对归阶段 15（K3s）。
	if err := kit.BindBlocked("E2E-CT-SEC3-K3S", http.MethodPost, "/api/v1/orders/{id}/contract/signatures",
		"./disruptive", "真实 Ingress 下核对 signatures.signed_ip 不被伪造 XFF 改变（阶段 15 K3s）"); err != nil {
		t.Fatalf("BindBlocked: %v", err)
	}
}
