package webrender

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/web"
	"github.com/stretchr/testify/require"
)

// fakeFetcher 按 (service, path) 返回预置 JSON，并记录全部调用。
type fakeFetcher struct {
	mu     sync.Mutex
	calls  []string
	bodies map[string]string
	status map[string]int
	errs   map[string]error
}

func (f *fakeFetcher) Fetch(_ context.Context, service, method, path, bearer string, _ url.Values) (*http.Response, error) {
	key := service + " " + path
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.mu.Unlock()
	if err, ok := f.errs[key]; ok {
		return nil, err
	}
	status := http.StatusOK
	if s, ok := f.status[key]; ok {
		status = s
	}
	body, ok := f.bodies[key]
	if !ok {
		body = `{}`
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (f *fakeFetcher) countOf(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == key {
			n++
		}
	}
	return n
}

func (f *fakeFetcher) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func newFakeFetcher() *fakeFetcher {
	return &fakeFetcher{
		// 裸数组端点的缺省夹具：§9.2 的 categories / coupons-available 返回 []，不是 {}。
		bodies: map[string]string{
			"product-svc /api/v1/categories":        `[]`,
			"product-svc /api/v1/coupons/available": `[]`,
		},
		status: map[string]int{}, errs: map[string]error{},
	}
}

const meBody = `{"user_id":"u1","email":"a@b.c","name":"张三","role":"customer","language":"zh","country":"CN","region_id":1,"region_name":"East Asia","status":"active","must_change_password":false,"sales_id":"s1","cert_id":"c1","cert_status":"active","cert_issued_at":"2026-01-01T00:00:00Z","created_at":"2025-01-01T00:00:00Z"}`

// testDeadLetterServices 是夹具注入运维页的死信服务清单；生产由组合根从路由表注入，
// 本包只负责「给什么清单就拉哪些服务」。
var testDeadLetterServices = []string{"order-svc", "user-svc", "sourcing-svc", "product-svc", "notify-svc"}

func pageCtx(pattern, role, token string, f Fetcher) PageContext {
	req := httptest.NewRequest(http.MethodGet, pattern, nil)
	return PageContext{
		Request: req, Templates: web.FS, Fetch: f,
		AccessToken: token, Role: role, UserID: "u1", Pattern: pattern, Query: req.URL.Query(),
		DeadLetterServices: testDeadLetterServices,
	}
}

func roleForPortal(p Portal) string {
	switch p {
	case PortalAdmin:
		return jwtx.RoleSeniorAdmin
	case PortalSupplier:
		return jwtx.RoleSupplier
	default:
		return jwtx.RoleCustomer
	}
}

func renderWith(t *testing.T, pattern, role, concretePath string, f *fakeFetcher) string {
	t.Helper()
	pc := pageCtx(pattern, role, "tok", f)
	if concretePath != "" {
		pc.Request = httptest.NewRequest(http.MethodGet, concretePath, nil)
	}
	var buf bytes.Buffer
	require.NoError(t, RenderPage(context.Background(), &buf, pc))
	return buf.String()
}
