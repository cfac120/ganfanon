package smoke

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// forgedTokenVectors 是安全基线①的诱签面（覆盖台账 C.7 / J12 / M4）。smoke 只锁 HTTP 401 + code=40100；
// E10⑦ 四条 message 的语义区分归契约套件（03 §8.5），此处不锁文案。
var forgedTokenVectors = []struct {
	name string
	sign func(f *testkit.TokenForger, userID string) (string, error)
}{
	{"alg_none", func(f *testkit.TokenForger, u string) (string, error) { return f.AlgNone(u) }},
	{"wrong_alg", func(f *testkit.TokenForger, u string) (string, error) { return f.WrongAlg(u) }},
	{"wrong_signature", func(f *testkit.TokenForger, u string) (string, error) { return f.WrongSignature(u) }},
	{"expired", func(f *testkit.TokenForger, u string) (string, error) { return f.Expired(u) }},
	{"wrong_issuer", func(f *testkit.TokenForger, u string) (string, error) { return f.WrongIssuer(u) }},
	{"wrong_audience", func(f *testkit.TokenForger, u string) (string, error) { return f.WrongAudience(u) }},
	{"wrong_token_type", func(f *testkit.TokenForger, u string) (string, error) { return f.WrongTokenType(u) }},
	{"future_iat", func(f *testkit.TokenForger, u string) (string, error) { return f.FutureIat(u) }},
	{"kid_prev", func(f *testkit.TokenForger, u string) (string, error) { return f.KidPrev(u) }},
}

// TestSmoke_ForgedTokenIs401 伪造 token 访问受保护端点一律 401 + code=40100（M4 自行验签，
// gateway 注入头不参与鉴权）。密钥缺失即 Fatal，不 Skip（总述 §5.4）。
func TestSmoke_ForgedTokenIs401(t *testing.T) {
	kit := testkit.New(t)
	forger, err := testkit.NewTokenForger(kit.Cfg.JWTSecret)
	if err != nil {
		t.Fatalf("自造 token 须 E2E_JWT_SECRET（本地/CI 的 dev 密钥；与业务容器验签密钥同一把）: %v\n"+
			"准备步骤：export E2E_JWT_SECRET=\"$(grep -m1 '^JWT_SECRET=' services/user-svc/.env | cut -d= -f2-)\"",
			err)
	}
	const userID = "00000000-0000-0000-0000-000000000000"
	ctx := context.Background()

	for _, v := range forgedTokenVectors {
		t.Run(v.name, func(sub *testing.T) {
			token, err := v.sign(forger, userID)
			if err != nil {
				sub.Fatalf("构造 %s 向量: %v", v.name, err)
			}
			resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
				Method: http.MethodGet, Path: "/api/v1/users/me",
				Header: http.Header{"Authorization": []string{"Bearer " + token}},
			})
			if err != nil {
				sub.Fatalf("GET /api/v1/users/me 失败: %v", err)
			}
			testkit.ExpectError(sub, resp, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100})
		})
	}

	// 正向对照：证明 E2E_JWT_SECRET 与服务端验签密钥一致。密钥一致时 M4 放行签名与 claims，
	// 处理器随后按「用户不存在」返 404；密钥不一致则一律 401（E10⑦「invalid or expired token」）。
	// 故「落到 404」即密钥一致的证据——缺了它，上面 expired/iss/aud/token_type/iat/kid 六个 claim 级向量
	// 在密钥错配时会退化成同一条「签名错误」路径，9 个子用例照样全绿（阶段 6 第 3 条）。
	// 锁 HTTP 404 + code=40400 并按纪律 4 查错误 envelope，不锁文案（守「smoke 只锁 code 与 HTTP」）；
	// 只断言「非 401」会让 5xx 冒充密钥一致。用不存在的 userID 即可，不需要引导管理员登录，
	// 也不引入 GC37 同秒吊销的干扰。
	t.Run("legit_signature_reaches_handler", func(sub *testing.T) {
		token, err := forger.Legit(userID, "customer", 1, 15*time.Minute)
		if err != nil {
			sub.Fatalf("构造正向对照 token: %v", err)
		}
		resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
			Method: http.MethodGet, Path: "/api/v1/users/me",
			Header: http.Header{"Authorization": []string{"Bearer " + token}},
		})
		if err != nil {
			sub.Fatalf("GET /api/v1/users/me 失败: %v", err)
		}
		if resp.Status == http.StatusUnauthorized {
			sub.Fatalf("自造合法签名 token 被 401：E2E_JWT_SECRET 与服务端验签密钥不一致，" +
				"上面 6 个 claim 级向量只是签名失败，诱签面结论不成立")
		}
		testkit.ExpectError(sub, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
	})
}

// TestSmoke_GatewayHealthNotPublic gateway 的 /health 与 /ready 只注册在 ADMIN_PORT(9080) 独立监听器，
// 对外 :8080 禁注册这两个端点（GW17 / GC1）。Compose 未映射 9080 宿主端口，故本套件须断言
// :8080/health 与 /ready 均 404，也不得为跑测试暴露 admin 端口——探针经 docker compose exec 由外层启动脚本做。
func TestSmoke_GatewayHealthNotPublic(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	for _, p := range []string{"/health", "/ready"} {
		resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: p})
		if err != nil {
			t.Fatalf("GET %s 失败（Gateway 是否已启动？base=%s）: %v", p, kit.Cfg.BaseURL, err)
		}
		// GW17 要的是「对外未注册」，判据为 404 而非「非 200」：注册了却 panic 返 500 同样满足
		// 「非 200」，证明不了未注册。ExpectError 另按纪律 4 查 code=40400 + 非空 trace_id/message
		// 与三字段排他边界（message "not found" 未在 E10 登记，故不锁精确文案）。
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
		t.Logf(":8080%s -> 404 code=40400（未注册）", p)
	}
	// 判据 3：未为测试暴露 9080 宿主端口。完整内部端口矩阵（安全基线④）归阶段 8。
	testkit.AssertHostUnreachable(t, "127.0.0.1", []int{9080})
}
