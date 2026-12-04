package auditlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/services/gateway/internal/urlx"
)

// ES 出站连接池上限：与反代面的 rest 客户端一样只限池大小，空闲连接 90s 回收。
const (
	esMaxIdleConns        = 20
	esMaxIdleConnsPerHost = 10
	esIdleConnTimeout     = 90 * time.Second
)

// esHTTPClient 是只读 ES 查询客户端：POST {base}/{index}/_search，
// API key 只放 Authorization: ApiKey <key>，绝不入日志（GC46）。
type esHTTPClient struct {
	base   string
	apiKey string
	client *http.Client
}

// NewESSearchClient 校验 ES_URL 并预建客户端。
// 不设 http.Client.Timeout：单次查询预算由 Handler 以 UPSTREAM_TIMEOUT 派生的 ctx 决定，
// 禁止依赖 http.Server 的 30s WriteTimeout 充当无界等待。
func NewESSearchClient(esURL, apiKey string) (SearchClient, error) {
	raw := strings.TrimSpace(esURL)
	if raw == "" {
		return nil, errors.New("auditlog: ES_URL 不得为空")
	}
	if !strings.Contains(raw, "://") {
		return nil, fmt.Errorf("auditlog: ES_URL 必须带 scheme，got %q", raw)
	}
	u, err := urlx.ParseHTTPURL(raw)
	if err != nil {
		switch {
		case errors.Is(err, urlx.ErrScheme):
			return nil, fmt.Errorf("auditlog: ES_URL scheme 必须是 http/https，got %q", u.Scheme)
		case errors.Is(err, urlx.ErrNoHost):
			return nil, errors.New("auditlog: ES_URL 缺少 host")
		default:
			return nil, fmt.Errorf("auditlog: 解析 ES_URL: %w", err)
		}
	}
	if u.Path != "" && u.Path != "/" {
		return nil, errors.New("auditlog: ES_URL 不得含路径（索引由本包固定为 logs-audit-*）")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return nil, errors.New("auditlog: ES_URL 不得含 userinfo / query / fragment")
	}
	return &esHTTPClient{
		base:   strings.TrimSuffix(raw, "/"),
		apiKey: apiKey,
		client: &http.Client{Transport: &http.Transport{
			MaxIdleConns:        esMaxIdleConns,
			MaxIdleConnsPerHost: esMaxIdleConnsPerHost,
			IdleConnTimeout:     esIdleConnTimeout,
		}},
	}, nil
}

// Search 发起一次只读 _search。ctx 的 deadline 与取消原样传播。
func (e *esHTTPClient) Search(ctx context.Context, index string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.base+"/"+index+"/_search", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("auditlog: build ES request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if e.apiKey != "" {
		req.Header.Set("Authorization", "ApiKey "+e.apiKey)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		// 剥离 *url.Error，避免把完整 ES URL 拼进错误文本与日志（GC46）。
		cause := err
		if ue, ok := errors.AsType[*url.Error](err); ok && ue.Err != nil {
			cause = ue.Err
		}
		if errors.Is(cause, context.DeadlineExceeded) {
			return nil, fmt.Errorf("auditlog: ES query deadline exceeded: %w", cause)
		}
		return nil, fmt.Errorf("auditlog: ES query failed: %w", cause)
	}
	return resp, nil
}
