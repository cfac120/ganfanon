// Package smoke 是最小真实冒烟套件：经真实外部入口（Gateway）验证公开文档与受保护端点鉴权。
// 不依赖正式前端、不 import services/*/internal、不用 httptest/bufconn，必需用例不跳过（阶段 1/6 判据）。
package smoke

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// TestSmoke_PublicOpenAPIDocs 验证公开 OpenAPI 文档可达且为合法 OpenAPI 3.1。
// E2E_API_DOCS_ENABLED=false 时断言 /api/docs 与 /api/docs/openapi.json 均 404。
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

	resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/docs/openapi.json"})
	if err != nil {
		t.Fatalf("GET /api/docs/openapi.json 失败（Gateway 是否已启动？base=%s）: %v", kit.Cfg.BaseURL, err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)

	var doc map[string]any
	testkit.DecodeJSON(t, resp, &doc)
	if doc["openapi"] != "3.1.0" {
		t.Errorf("openapi 版本 = %v, want 3.1.0", doc["openapi"])
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		t.Errorf("OpenAPI paths 为空或非对象")
	}
}

// TestSmoke_OrderDetailNoStore 经真实登录与订单详情端点验证 no-store，并验证 logout 204 无响应体。
func TestSmoke_OrderDetailNoStore(t *testing.T) {
	kit := testkit.New(t)
	if kit.Cfg.BootstrapAdminEmail == "" || kit.Cfg.BootstrapAdminPassword == "" {
		t.Fatal("真实 no-store 验证须配置 E2E_BOOTSTRAP_ADMIN_EMAIL/PASSWORD")
	}
	body, err := json.Marshal(map[string]string{
		"email": kit.Cfg.BootstrapAdminEmail, "password": kit.Cfg.BootstrapAdminPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := kit.HTTP.Do(context.Background(), testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/auth/login", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("引导管理员登录失败: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	var tokens struct {
		AccessToken string `json:"access_token"`
	}
	testkit.DecodeJSON(t, resp, &tokens)
	if tokens.AccessToken == "" {
		t.Fatal("登录响应缺 access_token")
	}
	userID, err := testkit.AccessTokenSubject(tokens.AccessToken)
	if err != nil {
		t.Fatalf("登录 token 缺本地限速所需 sub: %v", err)
	}
	actorHTTP, err := kit.HTTP.ForAccount(userID)
	if err != nil {
		t.Fatalf("创建账号级 HTTP client: %v", err)
	}
	t.Cleanup(func() {
		logoutResp, logoutErr := actorHTTP.Do(context.Background(), testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/auth/logout",
			Header: http.Header{"Authorization": []string{"Bearer " + tokens.AccessToken}},
		})
		if logoutErr != nil {
			t.Errorf("管理员 logout 失败: %v", logoutErr)
			return
		}
		if logoutResp.Status != http.StatusNoContent {
			t.Errorf("管理员 logout status = %d, want 204", logoutResp.Status)
			return
		}
		testkit.ExpectNoBody(t, logoutResp)
	})

	resp, err = actorHTTP.Do(context.Background(), testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/orders/00000000-0000-0000-0000-000000000000",
		Header: http.Header{"Authorization": []string{"Bearer " + tokens.AccessToken}},
	})
	if err != nil {
		t.Fatalf("读取不存在订单失败: %v", err)
	}
	// 纪律 4：错误体必查 HTTP + code + 非空 trace_id + details 排他边界（40400 = apperr.ErrNotFound）。
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
	testkit.ExpectNoStore(t, resp)
}

// TestSmoke_ProtectedEndpointNoTokenIs401 验证受保护端点无 token 返回 401 标准错误体
// （code=40100，含非空 trace_id 与非空 message；E5/E10⑦）。
func TestSmoke_ProtectedEndpointNoTokenIs401(t *testing.T) {
	kit := testkit.New(t)
	resp, err := kit.HTTP.Do(context.Background(), testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me"})
	if err != nil {
		t.Fatalf("GET /api/v1/users/me 失败（Gateway 是否已启动？base=%s）: %v", kit.Cfg.BaseURL, err)
	}
	// ExpectError 验 HTTP + code + 非空 trace_id + 非空 message + details 排他边界。
	testkit.ExpectError(t, resp, testkit.ErrorWant{
		HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
	})

	// 阶段3：冒烟经两层限速跑通，非预期 gateway 429 计数=0（纪律2）。
	if got := kit.HTTP.Unexpected429Count(); got != 0 {
		t.Errorf("非预期 429 计数 = %d, want 0", got)
	}
}
