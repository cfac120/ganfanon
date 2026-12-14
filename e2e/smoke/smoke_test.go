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
			if resp.Status != http.StatusNotFound {
				t.Errorf("API_DOCS_ENABLED=false 时 %s status=%d, want 404", p, resp.Status)
			}
		}
		return
	}

	resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/docs/openapi.json"})
	if err != nil {
		t.Fatalf("GET /api/docs/openapi.json 失败（Gateway 是否已启动？base=%s）: %v", kit.Cfg.BaseURL, err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("GET /api/docs/openapi.json status=%d, want 200（body=%s）", resp.Status, truncate(resp.Body))
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("OpenAPI 响应非合法 JSON: %v", err)
	}
	if doc["openapi"] != "3.1.0" {
		t.Errorf("openapi 版本 = %v, want 3.1.0", doc["openapi"])
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		t.Errorf("OpenAPI paths 为空或非对象")
	}
}

// TestSmoke_ProtectedEndpointNoTokenIs401 验证受保护端点无 token 返回 401 标准错误体
// （code=40100，含非空 trace_id；E5/E10⑦）。
func TestSmoke_ProtectedEndpointNoTokenIs401(t *testing.T) {
	kit := testkit.New(t)
	resp, err := kit.HTTP.Do(context.Background(), testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me"})
	if err != nil {
		t.Fatalf("GET /api/v1/users/me 失败（Gateway 是否已启动？base=%s）: %v", kit.Cfg.BaseURL, err)
	}
	if resp.Status != http.StatusUnauthorized {
		t.Fatalf("无 token 访问受保护端点 status=%d, want 401（body=%s）", resp.Status, truncate(resp.Body))
	}
	var body struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		TraceID string `json:"trace_id"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		t.Fatalf("401 错误体非标准 JSON envelope: %v（body=%s）", err, truncate(resp.Body))
	}
	if body.Code != 40100 {
		t.Errorf("错误 code=%d, want 40100", body.Code)
	}
	if body.TraceID == "" {
		t.Errorf("错误体 trace_id 为空（须非空）")
	}
	// 阶段3：冒烟经两层限速跑通，非预期 gateway 429 计数=0（纪律2）。
	if got := kit.HTTP.Unexpected429Count(); got != 0 {
		t.Errorf("非预期 429 计数 = %d, want 0", got)
	}
}

func truncate(b []byte) string {
	const max = 256
	if len(b) > max {
		return string(b[:max]) + "…"
	}
	return string(b)
}
