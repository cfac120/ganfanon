package webrender

import (
	"bytes"
	"context"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRegistryCoversPageTable 逐项核对三端页面总览（plan 组件 07 的契约表）。
func TestRegistryCoversPageTable(t *testing.T) {
	want := map[Portal][]string{
		PortalClient: {
			"/", "/login", "/register", "/cart", "/api/v1/users/me", "/api/v1/products",
			"/api/v1/products/{id}", "/api/v1/orders", "/api/v1/orders/{id}",
			"/api/v1/orders/{id}/contract", "/api/v1/cashier/{payment_no}", "/api/v1/notifications",
		},
		PortalAdmin: {
			"/login", "/api/v1/users/me", "/api/v1/dashboard", "/api/v1/conversations",
			"/api/v1/orders", "/api/v1/orders/{id}", "/api/v1/sourcing", "/api/v1/sourcing/{id}",
			"/api/v1/admin/products", "/api/v1/admin/products/{id}",
			"/api/v1/admin/customers", "/api/v1/admin/customers/{id}",
			"/api/v1/admin/suppliers", "/api/v1/admin/suppliers/{id}",
			"/api/v1/admin/coupon-templates", "/api/v1/admin/employees",
			"/api/v1/admin/audit-logs", "/api/v1/admin/certificates",
			"/api/v1/admin/ops/saga-compensations", "/api/v1/notifications",
		},
		PortalSupplier: {
			"/login", "/api/v1/users/me", "/supplier", "/api/v1/sourcing", "/api/v1/sourcing/{id}",
			"/api/v1/sourcing/bids", "/api/v1/orders", "/api/v1/orders/{id}", "/api/v1/notifications",
		},
	}
	for portal, paths := range want {
		got := registeredPages(portal)
		for _, p := range paths {
			assert.True(t, slices.Contains(got, p), "%s 端缺登记 %s", portal, p)
		}
		assert.Len(t, got, len(paths), "%s 端登记数与页面总览不符", portal)
	}
}

// TestNoReverseDependencies 守住 GW14 / ST12：webrender 只依赖标准库、web 与 pkg。
func TestNoReverseDependencies(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Clean(e.Name()), nil, parser.ImportsOnly)
		require.NoError(t, err)
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(path, "github.com/cfac120/ganfanon/") {
				assert.False(t, strings.HasPrefix(path, "github.com/cfac120/ganfanon/services/"),
					"%s 不得 import 其他 gateway internal 包：%s", e.Name(), path)
			}
		}
	}
}

// TestEveryRegisteredPageHasTemplate 保证 registry 的每一格都有可解析模板。
func TestEveryRegisteredPageHasTemplate(t *testing.T) {
	for portal, pages := range registry {
		for pattern, spec := range pages {
			if spec.rawContract {
				continue
			}
			t.Run(string(portal)+pattern, func(t *testing.T) {
				pc := pageCtx(pattern, roleForPortal(portal), "tok", newFakeFetcher())
				pc.Error = &ErrorPageData{Code: 40300, Message: "probe"}
				var buf bytes.Buffer
				require.NoError(t, RenderPage(context.Background(), &buf, pc))
				assert.Contains(t, buf.String(), "40300")
			})
		}
	}
}

// registeredPages 返回某端的全部登记路径模板，供契约测试核对覆盖。
func registeredPages(portal Portal) []string {
	out := make([]string, 0, len(registry[portal]))
	for pattern := range registry[portal] {
		out = append(out, pattern)
	}
	return out
}

// partialName 返回该页登记的 partial define 名：例外表用专属片段，其余用主内容区。
func partialName(portal Portal, pattern string) (string, bool) {
	spec, ok := lookupPage(portal, pattern)
	if !ok {
		return "", false
	}
	if spec.rawContract {
		return "", true // 合同独立原文无 partial
	}
	if spec.partial != "" {
		return spec.partial, true
	}
	return defaultPartial, true
}
