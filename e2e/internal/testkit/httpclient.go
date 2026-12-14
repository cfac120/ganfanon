package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// RequestSpec 描述一次入站请求。阶段 1 最小集；阶段 4 扩展 traceparent/tracestate 等。
type RequestSpec struct {
	Method string
	Path   string // 可含 query；证据中剥离 query
	Body   []byte
	Header http.Header
}

// RawResponse 保留状态、头、体与 trace_id，供断言。非 2xx 不当 transport error。
type RawResponse struct {
	Status   int
	Header   http.Header
	Body     []byte
	TraceID  string
	Duration time.Duration
}

// Client 是最小 HTTP 客户端：不自动重试，每请求落脱敏证据。
type Client struct {
	baseURL *url.URL
	hc      *http.Client
	ev      *EvidenceWriter
}

// NewClient 以 base URL 与证据写入器构造客户端。
func NewClient(baseURL string, ev *EvidenceWriter) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("解析 base URL %q: %w", baseURL, err)
	}
	return &Client{
		baseURL: u,
		hc:      &http.Client{Timeout: 30 * time.Second},
		ev:      ev,
	}, nil
}

// Do 执行请求并记录脱敏证据（method/path/status/duration/trace_id）。
func (c *Client) Do(ctx context.Context, spec RequestSpec) (*RawResponse, error) {
	ref, err := url.Parse(spec.Path)
	if err != nil {
		return nil, fmt.Errorf("解析请求 path %q: %w", spec.Path, err)
	}
	full := c.baseURL.ResolveReference(ref)

	var bodyReader io.Reader
	if len(spec.Body) > 0 {
		bodyReader = bytes.NewReader(spec.Body)
	}
	req, err := http.NewRequestWithContext(ctx, spec.Method, full.String(), bodyReader)
	if err != nil {
		return nil, fmt.Errorf("构造请求: %w", err)
	}
	for k, vs := range spec.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}

	start := time.Now()
	resp, err := c.hc.Do(req)
	if err != nil {
		// *url.Error.Error() 含完整 URL（可能带 query token）；只取底层 cause + 无 query 的 path，
		// 避免 GC46 禁入的 token 经 t.Fatalf 泄漏到测试输出/CI 日志。
		cause := err
		var ue *url.Error
		if errors.As(err, &ue) {
			cause = ue.Err
		}
		transportErr := fmt.Errorf("%s %s: %w", spec.Method, ref.Path, cause)
		if c.ev != nil {
			// transport 失败也留痕（status=0），保留请求轨迹。
			if recErr := c.ev.Record(RequestEvidence{
				Method: spec.Method, Path: ref.Path, Status: 0,
				DurationMS: time.Since(start).Milliseconds(),
			}); recErr != nil {
				return nil, errors.Join(transportErr, fmt.Errorf("记录请求证据失败: %w", recErr))
			}
		}
		return nil, transportErr
	}
	defer func() { _ = resp.Body.Close() }()
	dur := time.Since(start)

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读响应体: %w", err)
	}

	traceID := extractTraceID(body)
	rr := &RawResponse{
		Status:   resp.StatusCode,
		Header:   resp.Header,
		Body:     body,
		TraceID:  traceID,
		Duration: dur,
	}

	if c.ev != nil {
		if recErr := c.ev.Record(RequestEvidence{
			Method:     spec.Method,
			Path:       ref.Path, // 剥离 query，避免 token 入证据
			Status:     resp.StatusCode,
			DurationMS: dur.Milliseconds(),
			TraceID:    traceID,
		}); recErr != nil {
			return rr, fmt.Errorf("记录请求证据失败: %w", recErr)
		}
	}
	return rr, nil
}

// extractTraceID 从响应体 JSON 提取 trace_id（best-effort；成功响应可能无 trace_id）。
func extractTraceID(body []byte) string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return ""
	}
	if s, ok := m["trace_id"].(string); ok {
		return s
	}
	return ""
}
