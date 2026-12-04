// Package urlx 收敛 gateway 内 http/https 基址解析的公共内核（scheme 白名单 + host 非空），
// 供 cmd 的 env 校验与 proxy / auditlog 的构造期校验共用，避免同一规则在各处手写。
// 本包零依赖；其他服务也需要时再上提到 pkg。
// 调用方的错误文案，以及路径 / query / userinfo / fragment 的取舍，留在调用方。
package urlx

import (
	"errors"
	"net/url"
)

// 公共内核的两个失败原因；解析失败不经本包定义，原样返回 url.Parse 的 *url.Error。
var (
	// ErrScheme 表示 scheme 不是 http / https。
	ErrScheme = errors.New("urlx: scheme must be http or https")
	// ErrNoHost 表示缺少 host。
	ErrNoHost = errors.New("urlx: missing host")
)

// ParseHTTPURL 解析 raw 并执行公共内核：url.Parse → scheme ∈ {http, https} → host 非空。
//
// scheme 或 host 不合格时，返回已解析的 URL（供调用方回显 scheme）与 ErrScheme / ErrNoHost；
// 解析失败时 URL 为 nil、err 为 url.Parse 的原始错误。调用方用 errors.Is 区分三者，
// 以保留各自的错误文案。
func ParseHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return u, ErrScheme
	}
	if u.Host == "" {
		return u, ErrNoHost
	}
	return u, nil
}
