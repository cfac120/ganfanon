package testkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
		t.Fatalf("evidence not JSON line: %v (%q)", err, ev)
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
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":40100,"trace_id":"t1"}`))
	}))
	defer srv.Close()
	c, dir := newTestClient(t, srv)

	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer super-secret-token")
	_, err := c.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/v1/users/me", Header: hdr})
	if err != nil {
		t.Fatalf("Do error = %v", err)
	}
	ev := strings.ToLower(readEvidence(t, dir))
	for _, forbidden := range []string{"authorization", "set-cookie", "refresh_token", "access_token", "super-secret-token", "session=secret"} {
		if strings.Contains(ev, forbidden) {
			t.Errorf("evidence leaks forbidden key/value %q", forbidden)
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
		t.Errorf("evidence leaks query token: %q", ev)
	}
	if !strings.Contains(ev, "/ws/chat") {
		t.Errorf("evidence should keep path /ws/chat: %q", ev)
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
		t.Errorf("transport error leaks query token: %v", err)
	}
	if !strings.Contains(err.Error(), "/ws/chat") {
		t.Errorf("transport error should name path /ws/chat: %v", err)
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
