package auditlog

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// TestNewESSearchClient_TransportPool 锁定 ES 出站连接池上限，以及「不设客户端级超时」
// （单次查询预算由 Handler 派生的 ctx 决定）的口径。
func TestNewESSearchClient_TransportPool(t *testing.T) {
	client, err := NewESSearchClient("http://127.0.0.1:9200", "")
	require.NoError(t, err)
	es, ok := client.(*esHTTPClient)
	require.True(t, ok)
	tr, ok := es.client.Transport.(*http.Transport)
	require.True(t, ok)
	assert.Equal(t, 20, tr.MaxIdleConns)
	assert.Equal(t, 10, tr.MaxIdleConnsPerHost)
	assert.Equal(t, 90*time.Second, tr.IdleConnTimeout)
	assert.Zero(t, es.client.Timeout, "查询预算由调用方 ctx 决定，不设 http.Client.Timeout")
}

func TestNewESSearchClient_RequestShape(t *testing.T) {
	var gotPath, gotAuth, gotMethod, gotCT string
	var gotBody []byte
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotMethod, gotCT = r.URL.Path, r.Header.Get("Authorization"), r.Method, r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"hits":{"total":{"value":0},"hits":[]}}`)
	})
	client, err := NewESSearchClient(srv.URL, "es-secret-key")
	require.NoError(t, err)
	resp, err := client.Search(context.Background(), "logs-audit-*", []byte(`{"size":1}`))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, "/logs-audit-*/_search", gotPath)
	assert.Equal(t, http.MethodPost, gotMethod)
	assert.Equal(t, "ApiKey es-secret-key", gotAuth)
	assert.Equal(t, "application/json", gotCT)
	assert.Equal(t, `{"size":1}`, string(gotBody))
}

func TestNewESSearchClient_InvalidURL(t *testing.T) {
	for _, u := range []string{
		"", "ftp://localhost:9200", "localhost:9200", "http://localhost:9200/base",
		"http://user:pass@localhost:9200", "http://localhost:9200?x=1", "http://localhost:9200?", "http://localhost:9200#frag",
	} {
		_, err := NewESSearchClient(u, "k")
		assert.Error(t, err, "非法 ES_URL %q", u)
	}
}

func TestESSearchClient_ErrorOmitsURL(t *testing.T) {
	client, err := NewESSearchClient("http://127.0.0.1:1", "es-secret-key")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = client.Search(ctx, "logs-audit-*", []byte(`{}`))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "127.0.0.1:1/_search", "GC46：错误文本不得回传完整 ES URL")
	assert.NotContains(t, err.Error(), "es-secret-key", "GC46：错误文本不得回传 API key")
}
