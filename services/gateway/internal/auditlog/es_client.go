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
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("auditlog: 解析 ES_URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("auditlog: ES_URL scheme 必须是 http/https，got %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("auditlog: ES_URL 缺少 host")
	}
	if u.Path != "" && u.Path != "/" {
		return nil, errors.New("auditlog: ES_URL 不得含路径（索引由本包固定为 logs-audit-*）")
	}
	return &esHTTPClient{
		base:   strings.TrimSuffix(raw, "/"),
		apiKey: apiKey,
		client: &http.Client{Transport: &http.Transport{
			MaxIdleConns:        20,
			MaxIdleConnsPerHost: 10,
			IdleConnTimeout:     90 * time.Second,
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
		// 不回传 URL 或 key：错误文本只保留分类信息（GC46）。
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("auditlog: ES query deadline exceeded: %w", err)
		}
		return nil, fmt.Errorf("auditlog: ES query failed: %w", err)
	}
	return resp, nil
}