package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

// 附件下载不引对象存储 SDK、不持对象存储凭据，只以标准库带超时 GET 取预签名 URL。
const (
	attachmentTimeout  = 30 * time.Second
	maxAttachmentBytes = 32 << 20 // 提单 PDF 远小于此；设界防外部响应撑爆内存
)

var (
	attachmentLookupIPAddr = net.DefaultResolver.LookupIPAddr
	attachmentDialAddress  = (&net.Dialer{}).DialContext
	attachmentTransport    = func() *http.Transport {
		t := http.DefaultTransport.(*http.Transport).Clone()
		// 必须直连目标：经代理拨号时本机无法校验代理实际连接的解析结果。
		t.Proxy = nil
		t.DialContext = dialAttachmentContext
		return t
	}()
	attachmentClient = &http.Client{
		Transport:     attachmentTransport,
		Timeout:       attachmentTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

// validAttachmentIP 拒绝链路本地、未指定与组播地址；回环和私网地址保留给本地开发与集群内对象存储。
func validAttachmentIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && !ip.IsUnspecified() && !ip.IsLinkLocalUnicast() &&
		!ip.IsLinkLocalMulticast() && !ip.IsMulticast()
}

// dialAttachmentContext 在每次实际拨号前解析并复核全部地址，再直接连接已校验 IP，
// 避免「URL 字面量检查通过，但域名解析到云元数据地址」以及检查后的 DNS 重绑定。
func dialAttachmentContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.New("attachment: invalid dial address")
	}
	ips, err := attachmentLookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("attachment: resolve: %w", err)
	}
	if len(ips) == 0 {
		return nil, errors.New("attachment: empty address resolution")
	}
	for _, candidate := range ips {
		ip, err := netip.ParseAddr(candidate.String())
		if err != nil || !validAttachmentIP(ip) {
			return nil, errors.New("attachment: resolved address is not allowed")
		}
	}
	var lastErr error
	for _, candidate := range ips {
		conn, err := attachmentDialAddress(ctx, network, net.JoinHostPort(candidate.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("attachment: dial failed")
	}
	return nil, lastErr
}

// validAttachmentURL 是 bl_download_url 的入站校验。合法 URL 由 order-svc 以 S3_PUBLIC_ENDPOINT 签发：
// scheme 为 http/https、主机为域名（公网端点或集群内 rustfs.<ns>.svc；本地裸跑为 localhost）、不带 userinfo。
// 字面量 IP 在此初筛；域名对应的全部解析结果由 dialAttachmentContext 在实际拨号前复核。
func validAttachmentURL(u *url.URL) bool {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return validAttachmentIP(ip)
	}
	return true
}

// FetchAttachment 以标准库带超时 GET 取附件字节（N19）。
//
// **返回的 error 一律不含 URL**：*url.Error 的文本带完整预签名 URL（含签名查询串），
// 须剥离后只留 HTTP 状态码 / 错误类别。是否过期由 service 按 payload url_expires_at
// 判定（比较用注入的 Deps.Now），本函数不比较时间。
func FetchAttachment(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !validAttachmentURL(u) {
		// url.Parse 的 *url.Error 同样含 URL，只留类别。
		return nil, errors.New("attachment: invalid url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("attachment: invalid url")
	}
	resp, err := attachmentClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("attachment: request failed (%s)", transportCategory(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode > 299 {
		return nil, fmt.Errorf("attachment: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil {
		return nil, fmt.Errorf("attachment: read body (%s)", transportCategory(err))
	}
	if len(data) > maxAttachmentBytes {
		return nil, errors.New("attachment: too large")
	}
	return data, nil
}

// transportCategory 把传输层错误归为固定类别词——不回显原始错误文本，
// 因其中可能带主机、路径与预签名查询串（N19 / GC46）。
func transportCategory(err error) string {
	var ne net.Error
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &dnsErr):
		return "dns_error"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "truncated_response"
	default:
		return "transport_error"
	}
}
