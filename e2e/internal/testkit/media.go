package testkit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// ValidateLocalRustFSURL 校验预签名 URL 指向本地 RustFS（S3_PUBLIC_ENDPOINT=http://localhost:9000）。
// 拒绝远程主机与非 9000 端口（防误打生产/远程对象存储）；须为 http/https 绝对地址
// （协议相对 //host:9000/x、ftp:// 等同样拒绝，不留到发请求时才由 net/http 报错）。
// 错误信息不含原始 URL（query 带签名值，GC46）。
func ValidateLocalRustFSURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("非法预签名 URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("预签名 URL 须为 http/https 绝对地址")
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

// mediaHTTP 预签名专用客户端。不跟随重定向：ValidateLocalRustFSURL 只校验第一跳，跟随 3xx 会把上传体
// （307/308 重发）或带签名的请求带到任意主机；3xx 原样返回，由调用方判定。
var mediaHTTP = &http.Client{
	Timeout: 30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func safePresignError(op, rawurl string, err error) error {
	cause := err
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		cause = urlErr.Err
	}
	u, parseErr := url.Parse(rawurl)
	if parseErr != nil {
		return fmt.Errorf("预签名 %s: %w", op, cause)
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return fmt.Errorf("预签名 %s %s: %w", op, u.String(), cause)
}

// presignURLValidator 预签名 URL 校验入口：生产路径恒为 ValidateLocalRustFSURL，
// 单测可替换以指向 httptest（避免与本地 RustFS 抢 9000 端口）。
var presignURLValidator = ValidateLocalRustFSURL

// PutPresigned 向预签名 URL 发真实 PUT（仅标准库 net/http，不引入 S3 SDK），严格用预签名 Content-Type。
// 发出前先校验 URL 指向本地 RustFS，防止误打远程/生产对象存储。
func PutPresigned(ctx context.Context, rawurl, contentType string, data []byte) (int, error) {
	if err := presignURLValidator(rawurl); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, rawurl, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", contentType)
	req.ContentLength = int64(len(data))
	resp, err := mediaHTTP.Do(req)
	if err != nil {
		return 0, safePresignError("PUT", rawurl, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// GetPresigned 向预签名 URL 发真实 GET，返回状态与 body；发出前同样校验本地 RustFS。
func GetPresigned(ctx context.Context, rawurl string) (int, []byte, error) {
	if err := presignURLValidator(rawurl); err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := mediaHTTP.Do(req)
	if err != nil {
		return 0, nil, safePresignError("GET", rawurl, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

// OversizeJPEG 从合法 JPEG 基图运行时派生 11MiB 负向资产，不入库。
func OversizeJPEG(base []byte) ([]byte, error) {
	if len(base) < 3 || !bytes.Equal(base[:3], []byte{0xff, 0xd8, 0xff}) {
		return nil, fmt.Errorf("oversize 基图须为 JPEG")
	}
	const size = 11 * 1024 * 1024
	if len(base) > size {
		return nil, fmt.Errorf("基图已超过 11MiB")
	}
	out := make([]byte, size)
	copy(out, base)
	return out, nil
}

// AcquirePresign 校验并登记一次预签名签发（GC29a：按账号日 50 / 在飞 5）；
// 超限返回 ErrBlocked，不继续签发。签发身份用本轮创建的 admin 员工，不用引导管理员。
func AcquirePresign(b *Budget, userID string) error {
	return b.acquirePresign(userID)
}

// ReleasePresign 释放一个在飞额度（上传完成或失败后）。
func ReleasePresign(b *Budget, userID string) error {
	return b.ReleasePresign(userID)
}
