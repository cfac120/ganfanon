package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cfac120/ganfanon/services/gateway/internal/auditlog"
	"github.com/stretchr/testify/require"
)

// upstreamCall 记录下游实际收到的请求要素。
type upstreamCall struct {
	Method, Path, RawQuery, Authorization, XUserID, XFF, Body string
}

// upstreamMux 是五个下游共用的 httptest 替身：按路径注册响应，未注册走缺省。
type upstreamMux struct {
	server *httptest.Server
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	calls  []upstreamCall
}

func newUpstreamMux(t *testing.T) *upstreamMux {
	t.Helper()
	u := &upstreamMux{routes: map[string]http.HandlerFunc{}}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.calls = append(u.calls, upstreamCall{
			Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery,
			Authorization: r.Header.Get("Authorization"), XUserID: r.Header.Get("X-User-ID"),
			XFF: r.Header.Get("X-Forwarded-For"), Body: string(body),
		})
		h := u.routes[r.Method+" "+r.URL.Path]
		if h == nil {
			for key, candidate := range u.routes {
				if strings.HasSuffix(key, "*") && strings.HasPrefix(r.Method+" "+r.URL.Path, strings.TrimSuffix(key, "*")) {
					h = candidate
					break
				}
			}
		}
		u.mu.Unlock()
		if h == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"items":[],"total":0,"page":1,"page_size":20}`)
			return
		}
		h(w, r)
	}))
	t.Cleanup(u.server.Close)
	u.defaults()
	return u
}

func (u *upstreamMux) handle(key string, h http.HandlerFunc) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.routes[key] = h
}

func (u *upstreamMux) json(key, body string) {
	u.handle(key, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	})
}

func (u *upstreamMux) recorded() []upstreamCall {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]upstreamCall(nil), u.calls...)
}

func (u *upstreamMux) defaults() {
	u.json("GET /api/v1/users/me", `{"user_id":"u1","email":"a@b.c","name":"张三","role":"customer","language":"zh","country":"CN","region_id":1,"region_name":"East Asia","status":"active","must_change_password":true,"sales_id":"s1","cert_id":"c1","cert_status":"active","cert_issued_at":"2026-01-01T00:00:00Z","created_at":"2025-01-01T00:00:00Z"}`)
	u.json("GET /api/v1/categories", `[{"id":"1","code":"porcelain","name":"Porcelain"}]`)
	u.json("GET /api/v1/coupons/available", `[]`)
	u.json("GET /api/v1/promotions", `{"items":[]}`)
	u.json("GET /api/v1/notifications/unread-count", `{"unread_count":3}`)
	u.json("GET /api/v1/conversations/unread-count", `{"unread_count":2}`)
	u.json("GET /api/v1/products", `{"total":1,"page":1,"page_size":20,"items":[{"product_id":"p1","name":"青花碗","pattern":"blue","category":"porcelain","thumbnail_url":"https://s3/x.png","price_from":"12.50"}]}`)
}

// esFake 是 Elasticsearch 的 httptest 替身，经真实 NewESSearchClient 访问。
type esFake struct {
	server *httptest.Server
	mu     sync.Mutex
	calls  int
	bodies [][]byte
	status int
	body   string
}

func newESFake(t *testing.T) *esFake {
	t.Helper()
	f := &esFake{status: http.StatusOK, body: `{"hits":{"total":{"value":0},"hits":[]}}`}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls++
		f.bodies = append(f.bodies, raw)
		status, body := f.status, f.body
		f.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *esFake) client(t *testing.T) auditlog.SearchClient {
	t.Helper()
	c, err := auditlog.NewESSearchClient(f.server.URL, "es-test-key")
	require.NoError(t, err)
	return c
}

func (f *esFake) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *esFake) recordedBodies() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]byte(nil), f.bodies...)
}

func (f *esFake) set(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

// jsonBody 把响应体解析为 map，供断言。
func jsonBody(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}
