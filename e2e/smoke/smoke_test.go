// Package smoke 是最小真实冒烟套件：经真实外部入口（Gateway / 直连 notify WS）验证公开文档与静态资源、
// 公开读、鉴权负向、入口身份真实登录与核心读、Dashboard 五卡键与健康边界。
// 不依赖正式前端、不 import services/*/internal、不用进程内假服务器或内存 gRPC 连接，
// 必需用例不跳过（阶段 1/6 判据：全真实 HTTP/WS）。
// 业务写一律不在本套件造数（宣传图非空形态属 journey 7.2）；唯一身份来源是可重入的引导管理员（§5.1.3）。
package smoke

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// TestSmoke_PublicOpenAPIDocs 验证公开 API 文档可达：`/api/docs` 与 `/api/docs/openapi.json`
// 仅 `API_DOCS_ENABLED=true` 时注册，按 `E2E_API_DOCS_ENABLED` 判定 200/404（总述 §5.4）。
// 开启时 openapi 版本以 `3.1` 开头且 `paths` 非空；前端未完成，不断言 Swagger UI 最终页面内容。
func TestSmoke_PublicOpenAPIDocs(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()

	if !kit.Cfg.APIDocsEnabled {
		for _, p := range []string{"/api/docs", "/api/docs/openapi.json"} {
			resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: p})
			if err != nil {
				t.Fatalf("GET %s 失败（Gateway 是否已启动？base=%s）: %v", p, kit.Cfg.BaseURL, err)
			}
			testkit.ExpectStatus(t, resp, http.StatusNotFound)
		}
		return
	}

	docsResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/docs"})
	if err != nil {
		t.Fatalf("GET /api/docs 失败（Gateway 是否已启动？base=%s）: %v", kit.Cfg.BaseURL, err)
	}
	testkit.ExpectStatus(t, docsResp, http.StatusOK)

	resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/docs/openapi.json"})
	if err != nil {
		t.Fatalf("GET /api/docs/openapi.json 失败（Gateway 是否已启动？base=%s）: %v", kit.Cfg.BaseURL, err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)

	var doc map[string]any
	testkit.DecodeJSON(t, resp, &doc)
	version, _ := doc["openapi"].(string)
	if !strings.HasPrefix(version, "3.1") {
		t.Errorf("openapi 版本 = %q, want 以 3.1 开头", version)
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		t.Errorf("OpenAPI paths 为空或非对象")
	}
}

// TestSmoke_OrderDetailNoStore 经真实入口身份与订单详情端点验证 no-store，并验证 logout 204 无响应体。
// 身份来源为可重入引导管理员（§5.1.3）：干净环境首登须改密，改完在 t.Cleanup 还原为配置口令；
// 非干净环境直接用配置口令。直接拿配置口令登录会在干净环境撞上 E10⑨ 409（未改初始口令）。
func TestSmoke_OrderDetailNoStore(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()

	// logout 先登记 → t.Cleanup LIFO 下最后执行：引导管理员的口令还原与轮末核验先跑完再登出，
	// 避免登出 RevokeAll 与还原改密落在同秒被 M4 fail-closed 拒（GC37 含同秒）。
	var admin *testkit.Actor
	t.Cleanup(func() {
		if admin == nil {
			return
		}
		if err := admin.Logout(ctx); err != nil {
			t.Errorf("管理员 logout（须 204 且无响应体）: %v", err)
		}
	})

	var err error
	admin, err = testkit.BootstrapAdmin(kit)
	if err != nil {
		t.Fatalf("引导管理员入口身份（须配置 E2E_BOOTSTRAP_ADMIN_EMAIL/PASSWORD 并先 seedadmin）: %v", err)
	}

	resp, err := admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/orders/00000000-0000-0000-0000-000000000000",
	})
	if err != nil {
		t.Fatalf("读取不存在订单失败: %v", err)
	}
	// 纪律 4：错误体必查 HTTP + code + 非空 trace_id + details 排他边界（40400 = apperr.ErrNotFound）。
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
	testkit.ExpectNoStore(t, resp)
}

// TestSmoke_ProtectedEndpointNoTokenIs401 验证受保护端点无 token 返回 401 标准错误体
// （code=40100，含非空 trace_id 与非空 message；E5/E10⑦）。message 不锁精确文案——
// E10⑦ 四条 message 的语义区分归契约套件，smoke 只锁 code 与 HTTP（阶段 6 第 3 条）。
func TestSmoke_ProtectedEndpointNoTokenIs401(t *testing.T) {
	kit := testkit.New(t)
	resp, err := kit.HTTP.Do(context.Background(), testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me"})
	if err != nil {
		t.Fatalf("GET /api/v1/users/me 失败（Gateway 是否已启动？base=%s）: %v", kit.Cfg.BaseURL, err)
	}
	// ExpectError 验 HTTP + code + 非空 trace_id + 非空 message + details 排他边界。
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusUnauthorized, Code: 40100})

	// 阶段3：冒烟经两层限速跑通，非预期 gateway 429 计数=0（纪律2）。
	if got := kit.HTTP.Unexpected429Count(); got != 0 {
		t.Errorf("非预期 429 计数 = %d, want 0", got)
	}
}
