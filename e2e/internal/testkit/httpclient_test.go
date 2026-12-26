package testkit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func newTestClient(t *testing.T, srv *httptest.Server) (*Client, string) {
	t.Helper()
	dir := t.TempDir()
	ev, err := NewEvidenceWriter(dir, "test")
	if err != nil {
		t.Fatalf("NewEvidenceWriter: %v", err)
	}
	t.Cleanup(func() { _ = ev.Close() })
	c, err := NewClient(srv.URL, ev)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c.testName = t.Name()
	return c, dir
}

func readEvidence(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "test.requests.jsonl"))
	if err != nil {
		t.Fatalf("read evidence: %v", err)
	}
	return string(b)
}

func TestClient_DoReturnsStatusAndBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"hello":"world"}`))
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)

	resp, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/docs/openapi.json"})
	if err != nil {
		t.Fatalf("Do error = %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Errorf("Status = %d, want 200", resp.Status)
	}
	if string(resp.Body) != `{"hello":"world"}` {
		t.Errorf("Body = %q", resp.Body)
	}
}

func TestClient_Non2xxIsNotTransportError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)

	resp, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/missing"})
	if err != nil {
		t.Fatalf("non-2xx should not be transport error, got %v", err)
	}
	if resp.Status != http.StatusNotFound {
		t.Errorf("Status = %d, want 404", resp.Status)
	}
}

func TestClient_ExtractsTraceIDFromBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":40100,"message":"authorization token required","trace_id":"abc123trace"}`))
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)

	resp, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me"})
	if err != nil {
		t.Fatalf("Do error = %v", err)
	}
	if resp.TraceID != "abc123trace" {
		t.Errorf("TraceID = %q, want abc123trace", resp.TraceID)
	}
}

func TestClient_EvidenceRecordsRequiredFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c, dir := newTestClient(t, srv)

	_, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/v1/products"})
	if err != nil {
		t.Fatalf("Do error = %v", err)
	}
	ev := readEvidence(t, dir)
	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(ev)), &entry); err != nil {
		t.Fatalf("evidence not JSON line: %v", err)
	}
	for _, k := range []string{"method", "path", "status", "duration_ms", "trace_id"} {
		if _, ok := entry[k]; !ok {
			t.Errorf("evidence missing key %q", k)
		}
	}
	if entry["method"] != "GET" || entry["path"] != "/api/v1/products" {
		t.Errorf("evidence method/path wrong: %v", entry)
	}
}

func TestClient_EvidenceIsRedacted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "session=secret")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":40100,"trace_id":"t1","access_token":"CANARY-ACCESS","email":"alice@example.com"}`))
	}))
	defer srv.Close()
	c, dir := newTestClient(t, srv)

	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer super-secret-token")
	_, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me", Header: hdr})
	if err != nil {
		t.Fatalf("Do error = %v", err)
	}
	ev := readEvidence(t, dir)
	// 值一律不得落盘（键名自阶段 4 起合法出现，判据以 canary 值检索为准，总述 §7）。
	for i, forbidden := range []string{"super-secret-token", "session=secret", "CANARY-ACCESS", "alice@example.com"} {
		if strings.Contains(ev, forbidden) {
			t.Errorf("evidence 残留第 %d 个禁入值", i)
		}
	}
	var entry struct {
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(ev)), &entry); err != nil {
		t.Fatalf("evidence not JSON line: %v", err)
	}
	if entry.Headers["Set-Cookie"] != "[REDACTED]" {
		t.Error("Set-Cookie 头未脱敏")
	}
	if entry.Headers["Cache-Control"] != "no-store" {
		t.Errorf("Cache-Control 应保留供断言: %q", entry.Headers["Cache-Control"])
	}
	if !strings.Contains(entry.Body, "[REDACTED]") {
		t.Error("响应体副本未脱敏")
	}
}

func TestClient_Expected429OnlyForGatewayRateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gateway" {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":42900,"message":"too many requests","trace_id":"t"}`))
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":42901,"message":"business quota","trace_id":"t"}`))
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	c.testName = "TestContract_RateLimitContract"

	for _, path := range []string{"/gateway", "/business"} {
		if _, err := c.Do(context.Background(), RequestSpec{
			Method: http.MethodGet, Path: path,
			BypassRateLimit: &RateLimitBypassCase{Name: "TestContract_RateLimitContract"},
		}); err != nil {
			t.Fatalf("Do(bypass %s): %v", path, err)
		}
	}
	if _, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/gateway"}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got := c.Unexpected429Count(); got != 2 {
		t.Errorf("Unexpected429Count = %d, want 2（业务 429 与普通请求均非预期）", got)
	}
	if got := c.Expected429Count(); got != 1 {
		t.Errorf("Expected429Count = %d, want 1（仅故意击穿的 Gateway 42900）", got)
	}
}

// TestClient_BypassRateLimitRequiresDeclaration 未显式声明（nil 以外但用例名不符）时不得跳过两层限速：
// Do 直接报错、不发请求，两类 429 统计均不变；声明成立才放行并把 Gateway 429 单独登记为预期
// （阶段 3 第 4 条：只有显式声明为该用例时才跳过两层限速）。
func TestClient_BypassRateLimitRequiresDeclaration(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":42900,"message":"too many requests","trace_id":"t"}`))
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	c.WithRateLimiter(DefaultRateLimiter(), "u1")

	for _, decl := range []*RateLimitBypassCase{
		{Name: ""},
		{Name: "TestSmoke_Bypass"},
		{Name: "testcontract_lower"},
		{Name: "TestContract_RateLimitContract"}, // 已登记名仍不得冒充当前 TestClient 用例
	} {
		if _, err := c.Do(context.Background(), RequestSpec{
			Method: http.MethodGet, Path: "/gateway", BypassRateLimit: decl,
		}); err == nil {
			t.Errorf("声明 %+v 应被拒绝（须 TestContract_ 前缀）", decl)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("未声明的绕过不得发请求：服务端收到 %d 次", got)
	}
	if c.Unexpected429Count() != 0 || c.Expected429Count() != 0 {
		t.Errorf("未声明的绕过不得计入任一 429 统计: unexpected=%d expected=%d",
			c.Unexpected429Count(), c.Expected429Count())
	}

	c.testName = "TestContract_RateLimitContract"
	if _, err := c.Do(context.Background(), RequestSpec{
		Method: http.MethodGet, Path: "/gateway",
		BypassRateLimit: &RateLimitBypassCase{Name: "TestContract_RateLimitContract"},
	}); err != nil {
		t.Fatalf("声明成立的绕过应放行: %v", err)
	}
	if c.Unexpected429Count() != 0 || c.Expected429Count() != 1 {
		t.Errorf("声明成立的 Gateway 429 应只计入预期: unexpected=%d expected=%d",
			c.Unexpected429Count(), c.Expected429Count())
	}
}

func TestClient_ForAccountSharesEvidenceAnd429Counters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":42901,"message":"business quota","trace_id":"t"}`))
	}))
	defer srv.Close()
	c, dir := newTestClient(t, srv)
	c.WithRateLimiter(DefaultRateLimiter(), "anonymous")
	actor, err := c.ForAccount("user-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := actor.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/a"}); err != nil {
		t.Fatal(err)
	}
	if got := c.Unexpected429Count(); got != 1 {
		t.Errorf("原 client 应共享账号请求的 429 计数, got %d", got)
	}
	other, err := c.ForAccount("user-b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/b"}); err != nil {
		t.Fatal(err)
	}
	if got := c.Unexpected429Count(); got != 2 {
		t.Errorf("两个账号应共享用例总计数, got %d", got)
	}
	lines := strings.Split(strings.TrimSpace(readEvidence(t, dir)), "\n")
	if len(lines) != 2 {
		t.Errorf("两个账号应共享证据文件, 行数=%d", len(lines))
	}
	c.rl.mu.Lock()
	accounts := len(c.rl.accounts)
	c.rl.mu.Unlock()
	if accounts != 2 {
		t.Errorf("账号桶数量 = %d, want 2", accounts)
	}
	if _, err := c.ForAccount(""); err == nil {
		t.Error("空账号键应拒绝")
	}
}

func TestClient_GlobalRateLimitOnlySkipsAccountBucket(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	rl := DefaultRateLimiter()
	c.WithRateLimiter(rl, "unread-user")
	_, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/v1/notifications/unread-count", GlobalRateLimitOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	rl.mu.Lock()
	accounts := len(rl.accounts)
	rl.mu.Unlock()
	if accounts != 0 {
		t.Errorf("免角色限流端点不应消耗账号桶，accounts=%d", accounts)
	}
}

func TestClient_PathErrorsOmitSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	for _, path := range []string{"http://evil.example.com/x?token=CANARY-PATH", "/%zz?token=CANARY-PATH"} {
		if _, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: path}); err == nil || strings.Contains(err.Error(), "CANARY-") {
			t.Errorf("路径错误不得泄漏 query secret: %v", err)
		}
	}
}

func TestClient_RejectsAbsolutePath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c, _ := newTestClient(t, srv)
	for _, bad := range []string{"http://evil.example.com/x", "//evil.example.com/x"} {
		if _, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: bad}); err == nil {
			t.Errorf("path %q 应被拒绝（不得绕过 base URL 的 loopback 启动保护）", bad)
		}
	}
}

func TestClient_EvidenceStripsQueryToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c, dir := newTestClient(t, srv)

	_, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/ws/chat?token=leaked-token-value"})
	if err != nil {
		t.Fatalf("Do error = %v", err)
	}
	ev := readEvidence(t, dir)
	if strings.Contains(ev, "leaked-token-value") {
		t.Error("evidence leaks query token")
	}
	if !strings.Contains(ev, "/ws/chat") {
		t.Error("evidence should keep path /ws/chat")
	}
}

func TestClient_TransportErrorRedactsQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // 制造 transport 失败（连接拒绝）
	ev, _ := NewEvidenceWriter(t.TempDir(), "redact")
	cl, err := NewClient(url, ev)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, err = cl.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/ws/chat?token=supersecret-token"})
	if err == nil {
		t.Fatal("expected transport error against closed server")
	}
	if strings.Contains(err.Error(), "supersecret-token") {
		t.Error("transport error leaks query token")
	}
	if !strings.Contains(err.Error(), "/ws/chat") {
		t.Errorf("transport error should name path /ws/chat: %v", err)
	}
}

func TestAccessTokenSubject(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"user-1"}`))
	got, err := AccessTokenSubject("header." + payload + ".signature")
	if err != nil || got != "user-1" {
		t.Fatalf("AccessTokenSubject = %q, err=%v", got, err)
	}
	for _, token := range []string{"", "header.not-base64.signature", "header." + base64.RawURLEncoding.EncodeToString([]byte(`{}`)) + ".signature"} {
		if _, err := AccessTokenSubject(token); err == nil {
			t.Error("缺 sub 或非法 token 应报错")
		}
	}
}

func TestClient_RecordErrorSurfaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	dir := t.TempDir()
	ev, err := NewEvidenceWriter(dir, "recfail")
	if err != nil {
		t.Fatalf("NewEvidenceWriter: %v", err)
	}
	c, err := NewClient(srv.URL, ev)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_ = ev.Close() // 关闭后 Record 必失败
	_, err = c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/x"})
	if err == nil {
		t.Fatal("Do should surface evidence Record error, got nil (silent swallow)")
	}
}

func TestClient_TransportFailureRecordsEvidence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	dir := t.TempDir()
	ev, err := NewEvidenceWriter(dir, "test")
	if err != nil {
		t.Fatalf("NewEvidenceWriter: %v", err)
	}
	defer func() { _ = ev.Close() }()
	c, err := NewClient(url, ev)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, _ = c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me"})
	ev2 := readEvidence(t, dir)
	if !strings.Contains(ev2, `"status":0`) {
		t.Errorf("transport-failed request should record status=0 trail, evidence=%q", ev2)
	}
	if !strings.Contains(ev2, "/api/v1/users/me") {
		t.Errorf("evidence should name path: %q", ev2)
	}
}

// TestClient_TraceparentInjectedAndRecorded 自动生成合法 traceparent 随请求头发送，
// 证据 trace_id 记录请求注入值（而非成功响应里的 trace_id），BusinessID 同步落证。
func TestClient_TraceparentInjectedAndRecorded(t *testing.T) {
	type seenHeaders struct{ traceparent, tracestate string }
	seen := make(chan seenHeaders, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- seenHeaders{r.Header.Get("traceparent"), r.Header.Get("tracestate")}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"trace_id":"server-response-trace"}`))
	}))
	defer srv.Close()
	c, dir := newTestClient(t, srv)

	resp, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/x", BusinessID: "BIZ-1"})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	got := <-seen
	if !ValidateTraceparent(got.traceparent) {
		t.Fatalf("请求未携带合法 traceparent: %q", got.traceparent)
	}
	if got.tracestate != "" {
		t.Errorf("未显式指定时不应发送 tracestate: %q", got.tracestate)
	}
	if resp.TraceID != "server-response-trace" {
		t.Errorf("RawResponse.TraceID = %q, want server-response-trace", resp.TraceID)
	}
	var entry struct {
		TraceID    string `json:"trace_id"`
		BusinessID string `json:"business_id"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(readEvidence(t, dir))), &entry); err != nil {
		t.Fatalf("证据非 JSON 行: %v", err)
	}
	if want := TraceIDFromTraceparent(got.traceparent); entry.TraceID == "" || entry.TraceID != want {
		t.Errorf("证据 trace_id = %q, want 请求注入值 %q（不得取响应体/server 值）", entry.TraceID, want)
	}
	if entry.BusinessID != "BIZ-1" {
		t.Errorf("证据 business_id = %q, want BIZ-1", entry.BusinessID)
	}
}

func TestClient_ExplicitTraceparentAndTracestate(t *testing.T) {
	const tp = "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"
	const ts = "vendor=value"
	seen := make(chan [2]string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- [2]string{r.Header.Get("traceparent"), r.Header.Get("tracestate")}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c, dir := newTestClient(t, srv)
	if _, err := c.Do(context.Background(), RequestSpec{
		Method: http.MethodGet, Path: "/x", Traceparent: tp, Tracestate: ts,
	}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	got := <-seen
	if got[0] != tp || got[1] != ts {
		t.Errorf("显式 trace 上下文未原样透传: traceparent=%q tracestate=%q", got[0], got[1])
	}
	var entry struct {
		TraceID string `json:"trace_id"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(readEvidence(t, dir))), &entry); err != nil {
		t.Fatalf("证据非 JSON 行: %v", err)
	}
	if entry.TraceID != "0123456789abcdef0123456789abcdef" {
		t.Errorf("证据 trace_id = %q, want 显式 traceparent 的 trace ID", entry.TraceID)
	}
}

func TestClient_BodyReadFailureRecordsEvidence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"access_token":"CANARY-BODY-READ"`))
	}))
	defer srv.Close()
	c, dir := newTestClient(t, srv)

	resp, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/v1/auth/login"})
	if err == nil || resp != nil {
		t.Fatalf("期望读响应体失败并返回 error，resp=%v err=%v", resp, err)
	}
	for _, want := range []string{"读响应体", "GET /api/v1/auth/login"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误缺少 %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "CANARY-BODY-READ") {
		t.Errorf("读体错误不得回显响应体内容: %v", err)
	}
	ev := readEvidence(t, dir)
	if !strings.Contains(ev, `"status":200`) || !strings.Contains(ev, "/api/v1/auth/login") {
		t.Errorf("读体失败也应留 status/path 证据行: %s", ev)
	}
	if strings.Contains(ev, "CANARY-BODY-READ") {
		t.Errorf("证据不得写入未完成读取的响应体: %s", ev)
	}
	var entry struct {
		TraceID string `json:"trace_id"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(ev)), &entry); err != nil {
		t.Fatalf("证据非 JSON 行: %v", err)
	}
	if entry.TraceID == "" {
		t.Error("读体失败证据行缺 trace_id")
	}
}

// TestClient_NoFollowRedirect 阶段 8 §8.3：/admin 的 302 两分支须断言跳转响应本身，
// 默认跟随重定向会把 302 变成目标页的最终响应（外壳页 JSON 表示为 404），判据被掩盖。
func TestClient_NoFollowRedirect(t *testing.T) {
	var targetHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin" {
			w.Header().Set("Location", "/login")
			w.WriteHeader(http.StatusFound)
			return
		}
		targetHits++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	ev, err := NewEvidenceWriter(t.TempDir(), t.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ev.Close() }()
	c, err := NewClient(srv.URL, ev)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/admin", NoFollowRedirect: true})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("应保留 302 与 Location, got status=%d location=%q", resp.Status, resp.Header.Get("Location"))
	}
	if targetHits != 0 {
		t.Fatalf("不得跟随重定向, 目标页被访问 %d 次", targetHits)
	}
	// 默认仍跟随（不改变既有行为）。
	resp, err = c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/admin"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusNotFound || targetHits != 1 {
		t.Fatalf("默认应跟随重定向, status=%d hits=%d", resp.Status, targetHits)
	}
}

// TestClient_DeclaredBusiness429 E10①/② 契约用例须故意构造业务 429（OTP 冷却/日上限、登录锁定）。
// 它们不是 gateway 限流（无 Retry-After），按总述 §7「非预期 gateway 429=0」应单独登记，
// 但不得因此跳过两层限速，也不得把真正的 gateway 限流 429 一并豁免。
func TestClient_DeclaredBusiness429(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/business" {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":42900,"message":"please try again later","trace_id":"t"}`))
			return
		}
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":42900,"message":"too many requests, please try again later","trace_id":"t"}`))
	}))
	defer srv.Close()
	ev, err := NewEvidenceWriter(t.TempDir(), t.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ev.Close() }()
	c, err := NewClient(srv.URL, ev)
	if err != nil {
		t.Fatal(err)
	}
	c.testName = "TestContract_HorizontalE10"
	decl := &Business429Case{Name: "TestContract_HorizontalE10"}

	resp, err := c.Do(context.Background(), RequestSpec{Method: http.MethodPost, Path: "/business", DeclaredBusiness429: decl})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusTooManyRequests {
		t.Fatalf("status=%d", resp.Status)
	}
	if got := c.Unexpected429Count(); got != 0 {
		t.Fatalf("声明成立的业务 429 不得计入非预期, got %d", got)
	}
	if got := c.ExpectedBusiness429Count(); got != 1 {
		t.Fatalf("业务 429 应单独登记 1, got %d", got)
	}
	// gateway 限流 429（带 Retry-After）即便声明了业务用例也不得豁免。
	if _, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/gateway", DeclaredBusiness429: decl}); err != nil {
		t.Fatal(err)
	}
	if got := c.Unexpected429Count(); got != 1 {
		t.Fatalf("gateway 限流 429 仍须计入非预期, got %d", got)
	}
	// 未声明的业务 429 仍计入非预期。
	c2, _ := NewClient(srv.URL, ev)
	c2.testName = "TestContract_HorizontalE10"
	if _, err := c2.Do(context.Background(), RequestSpec{Method: http.MethodPost, Path: "/business"}); err != nil {
		t.Fatal(err)
	}
	if got := c2.Unexpected429Count(); got != 1 {
		t.Fatalf("未声明的业务 429 须计入非预期, got %d", got)
	}
	// 声明与用例名不符即拒绝发请求。
	if _, err := c.Do(context.Background(), RequestSpec{Method: http.MethodPost, Path: "/business",
		DeclaredBusiness429: &Business429Case{Name: "TestContract_RateLimitContract"}}); err == nil {
		t.Fatal("声明与当前用例不符应拒绝")
	}
}
