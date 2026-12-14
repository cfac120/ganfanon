package testkit

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// ValidateLocalRustFSURL 校验预签名 URL 指向本地 RustFS（S3_PUBLIC_ENDPOINT=http://localhost:9000）。
// 拒绝远程主机与非 9000 端口（防误打生产/远程对象存储）。
func ValidateLocalRustFSURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("非法预签名 URL: %w", err)
	}
	host := u.Hostname()
	if host != "localhost" && host != "127.0.0.1" {
		return fmt.Errorf("预签名 URL 主机 %q 须本地 localhost/127.0.0.1", host)
	}
	if u.Port() != "9000" {
		return fmt.Errorf("预签名 URL 端口 %q 须 9000（S3_PUBLIC_ENDPOINT）", u.Port())
	}
	return nil
}

var mediaHTTP = &http.Client{Timeout: 30 * time.Second}

// PutPresigned 向预签名 URL 发真实 PUT（仅标准库 net/http，不引入 S3 SDK），严格用预签名 Content-Type。
func PutPresigned(ctx context.Context, rawurl, contentType string, data []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, rawurl, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", contentType)
	req.ContentLength = int64(len(data))
	resp, err := mediaHTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("预签名 PUT: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// GetPresigned 向预签名 URL 发真实 GET，返回状态与 body。
func GetPresigned(ctx context.Context, rawurl string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := mediaHTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("预签名 GET: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}
